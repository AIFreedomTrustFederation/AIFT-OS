package modulectl

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
)

const TransactionSchema = "aift.module.transaction.grant.v1"

// TransactionGrant is a durable, lease-bound authorization for a compound
// source-to-target transaction. It is issued only after the underlying lease
// is checked active, and it names both the exact source and target revisions.
type TransactionGrant struct {
	Schema         string    `json:"schema"`
	GrantID        string    `json:"grant_id"`
	Holder         string    `json:"holder"`
	Scope          string    `json:"scope"`
	ModuleID       string    `json:"module_id"`
	SourceRevision string    `json:"source_revision"`
	TargetRevision string    `json:"target_revision"`
	Operations     []string  `json:"operations"`
	Fencing        int64     `json:"fencing"`
	LeaseID        string    `json:"lease_id"`
	ParentLeaseID  string    `json:"parent_lease_id,omitempty"`
	IssuedAt       time.Time `json:"issued_at"`
	ExpiresAt      time.Time `json:"expires_at"`
}

// IssueTransactionGrant validates an active Monolithic0de lease and writes a
// grant bound to its holder, scope, fencing and exact source revision. The
// target and operation list are explicit; no grant covers an unlisted change.
func IssueTransactionGrant(root string, store *monolithic0de.Store, lease *monolithic0de.Lease, source, target string, operations []string, ttl time.Duration) (*TransactionGrant, error) {
	if store == nil || lease == nil || source == "" || target == "" || len(operations) == 0 {
		return nil, fmt.Errorf("%w: incomplete transaction grant request", ErrUnauthorized)
	}
	if ttl <= 0 {
		return nil, fmt.Errorf("transaction grant TTL must be positive")
	}
	req := monolithic0de.MutationRequest{LeaseID: lease.ID, Holder: lease.Holder, Fencing: lease.Fencing, Scope: lease.Scope, Revision: source}
	d, err := store.CheckMutation(req)
	if err != nil {
		return nil, fmt.Errorf("grant lease check: %w", err)
	}
	if !d.Allowed || d.Lease == nil {
		return nil, fmt.Errorf("%w: lease is not active for source revision %s", ErrUnauthorized, source)
	}
	if d.Lease.Revision != source {
		return nil, fmt.Errorf("%w: lease revision %s != source %s", ErrUnauthorized, d.Lease.Revision, source)
	}
	// Use authoritative lease fields, not the caller's mutable lease object.
	lease = d.Lease
	if err := validateTransactionScope(lease.Scope, operations); err != nil {
		return nil, err
	}
	if lease.ParentLeaseID != "" {
		child, err := store.CheckWorkerMutation(req)
		if err != nil || !child.Allowed {
			return nil, fmt.Errorf("%w: worker grant issuance denied", ErrUnauthorized)
		}
	}
	now := time.Now().UTC()
	expires := now.Add(ttl)
	if lease.ExpiresAt.Before(expires) {
		expires = lease.ExpiresAt
	}
	if !now.Before(expires) {
		return nil, fmt.Errorf("%w: lease has no remaining validity", ErrUnauthorized)
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%s|%s|%d|%s", lease.Holder, lease.Scope, source, target, lease.ID, lease.Fencing, now.Format(time.RFC3339Nano))))
	grant := &TransactionGrant{
		Schema: TransactionSchema, GrantID: hex.EncodeToString(sum[:])[:32],
		Holder: lease.Holder, Scope: lease.Scope, ModuleID: moduleFromScope(lease.Scope),
		SourceRevision: source, TargetRevision: target, Operations: append([]string(nil), operations...),
		Fencing: lease.Fencing, LeaseID: lease.ID, ParentLeaseID: lease.ParentLeaseID,
		IssuedAt: now, ExpiresAt: expires,
	}
	if err := os.MkdirAll(filepath.Join(root, "grants"), 0700); err != nil {
		return nil, err
	}
	data, _ := json.MarshalIndent(grant, "", "  ")
	data = append(data, '\n')
	if err := writeTransactionRecord(filepath.Join(root, "grants", grant.GrantID+".json"), data); err != nil {
		return nil, err
	}
	return grant, nil
}

// A compound grant may contain only operations within its explicit lifecycle
// family. Auxiliary start/stop are needed by the current lifecycle manager.
func validateTransactionScope(scope string, operations []string) error {
	parts := strings.Split(scope, "/")
	if len(parts) != 3 || parts[0] != "module" || !idPattern.MatchString(parts[1]) || parts[1] == "." || parts[1] == ".." || len(operations) == 0 {
		return fmt.Errorf("%w: invalid transaction scope", ErrUnauthorized)
	}
	var allowed []string
	switch parts[2] {
	case "upgrade":
		allowed = []string{"upgrade", "rollback", "stop", "start"}
	case "restore", "recover":
		allowed = []string{"restore", "recover", "stop", "start"}
	case "remove":
		allowed = []string{"remove", "remove-data", "stop", "start"}
	default:
		return fmt.Errorf("%w: unsupported compound scope", ErrUnauthorized)
	}
	for _, op := range operations {
		if !containsString(allowed, op) {
			return fmt.Errorf("%w: operation outside transaction scope", ErrUnauthorized)
		}
	}
	return nil
}

// VerifyIssuedTransactionGrant compares a presented grant with its durable
// local issuance record. The lifecycle root must be controlled by the trusted
// operator; this is not a remote authentication or signature mechanism.
func VerifyIssuedTransactionGrant(root string, grant TransactionGrant) error {
	if grant.Schema != TransactionSchema || len(grant.GrantID) != 32 {
		return fmt.Errorf("%w: invalid transaction grant identity", ErrUnauthorized)
	}
	if _, err := hex.DecodeString(grant.GrantID); err != nil {
		return fmt.Errorf("%w: invalid transaction grant identifier", ErrUnauthorized)
	}
	if err := validateTransactionScope(grant.Scope, grant.Operations); err != nil {
		return err
	}
	path := filepath.Join(root, "grants", grant.GrantID+".json")
	if err := rejectSymlink(path); err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("%w: grant issuance record unavailable: %v", ErrUnauthorized, err)
	}
	var issued TransactionGrant
	if err := json.Unmarshal(data, &issued); err != nil {
		return fmt.Errorf("%w: invalid issuance record", ErrUnauthorized)
	}
	a, err := json.Marshal(issued)
	if err != nil {
		return err
	}
	b, err := json.Marshal(grant)
	if err != nil {
		return err
	}
	if !bytes.Equal(a, b) {
		return fmt.Errorf("%w: presented grant differs from issuance record", ErrUnauthorized)
	}
	return nil
}

func moduleFromScope(scope string) string {
	parts := splitScope(scope)
	if len(parts) >= 2 {
		return parts[1]
	}
	return ""
}

func splitScope(scope string) []string {
	out := make([]string, 0)
	cur := ""
	for _, r := range scope {
		if r == '/' {
			if cur != "" {
				out = append(out, cur)
				cur = ""
			}
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func specRevision(s Spec) string {
	if s.Digest != "" {
		return s.Digest
	}
	return s.Version
}

func stateRevision(st *State) string {
	if st.Digest != "" {
		return st.Digest
	}
	if st.Version != "" {
		return st.Version
	}
	return fmt.Sprintf("rev:%d", st.Revision)
}

// TransactionAuthorizer enforces a durable grant and re-checks the underlying
// lease at the mutation boundary. It is separate from a single-revision ULP
// lease so compound transactions can name source and target explicitly.
type TransactionAuthorizer struct {
	Grant TransactionGrant
	Store *monolithic0de.Store
	Root  string
}

func (t *TransactionAuthorizer) Authorize(m Mutation) error {
	if t.Store == nil || t.Grant.LeaseID == "" {
		return fmt.Errorf("%w: incomplete transaction grant", ErrUnauthorized)
	}
	if !time.Now().UTC().Before(t.Grant.ExpiresAt) {
		return fmt.Errorf("%w: transaction grant expired", ErrUnauthorized)
	}
	if t.Grant.Holder == "" || t.Grant.ModuleID != m.ModuleID || t.Grant.Scope == "" {
		return fmt.Errorf("%w: grant identity/module mismatch", ErrUnauthorized)
	}
	if !containsString(t.Grant.Operations, m.Operation) {
		return fmt.Errorf("%w: operation %s not covered by grant", ErrUnauthorized, m.Operation)
	}
	if t.Grant.SourceRevision != m.Revision {
		return fmt.Errorf("%w: grant source %s != mutation %s", ErrUnauthorized, t.Grant.SourceRevision, m.Revision)
	}
	if m.TargetRevision != "" && m.TargetRevision != t.Grant.TargetRevision {
		return fmt.Errorf("%w: grant target %s != mutation target %s", ErrUnauthorized, t.Grant.TargetRevision, m.TargetRevision)
	}
	return t.checkLease(m.Revision, m.Operation)
}

func (t *TransactionAuthorizer) AuthorizeUpgrade(st *State, target Spec) error {
	if t.Store == nil {
		return fmt.Errorf("%w: transaction store nil", ErrUnauthorized)
	}
	if !time.Now().UTC().Before(t.Grant.ExpiresAt) {
		return fmt.Errorf("%w: transaction grant expired", ErrUnauthorized)
	}
	if t.Grant.ModuleID != st.ModuleID || t.Grant.SourceRevision != stateRevision(st) || t.Grant.TargetRevision != specRevision(target) {
		return fmt.Errorf("%w: grant source/target mismatch", ErrUnauthorized)
	}
	if !containsString(t.Grant.Operations, "upgrade") {
		return fmt.Errorf("%w: grant does not cover upgrade/rollback", ErrUnauthorized)
	}
	return t.checkLease(stateRevision(st), "upgrade")
}

func (t *TransactionAuthorizer) AuthorizeRestore(st *State, info *BackupInfo, backupSpec Spec) error {
	if t.Store == nil {
		return fmt.Errorf("%w: transaction store nil", ErrUnauthorized)
	}
	if !time.Now().UTC().Before(t.Grant.ExpiresAt) {
		return fmt.Errorf("%w: transaction grant expired", ErrUnauthorized)
	}
	if info == nil || info.ModuleID != st.ModuleID || t.Grant.ModuleID != st.ModuleID {
		return fmt.Errorf("%w: restore module mismatch", ErrUnauthorized)
	}
	if t.Grant.SourceRevision != stateRevision(st) || t.Grant.TargetRevision != specRevision(backupSpec) {
		return fmt.Errorf("%w: grant source/target mismatch", ErrUnauthorized)
	}
	if !containsString(t.Grant.Operations, "restore") && !containsString(t.Grant.Operations, "recover") {
		return fmt.Errorf("%w: grant does not cover restore/recover", ErrUnauthorized)
	}
	return t.checkLease(stateRevision(st), "restore")
}

func (t *TransactionAuthorizer) AuthorizeRollback(st *State, old *State, backupPath string) error {
	if t.Store == nil {
		return fmt.Errorf("%w: transaction store nil", ErrUnauthorized)
	}
	if !time.Now().UTC().Before(t.Grant.ExpiresAt) {
		return fmt.Errorf("%w: transaction grant expired", ErrUnauthorized)
	}
	if t.Grant.ModuleID != st.ModuleID || t.Grant.ModuleID != old.ModuleID {
		return fmt.Errorf("%w: rollback module mismatch", ErrUnauthorized)
	}
	if t.Grant.TargetRevision != stateRevision(st) || t.Grant.SourceRevision != stateRevision(old) {
		return fmt.Errorf("%w: grant rollback source/target mismatch", ErrUnauthorized)
	}
	if backupPath == "" {
		return fmt.Errorf("%w: rollback backup missing", ErrUnauthorized)
	}
	if !containsString(t.Grant.Operations, "rollback") {
		return fmt.Errorf("%w: grant does not cover rollback", ErrUnauthorized)
	}
	return t.checkLease(stateRevision(old), "rollback")
}

func (t *TransactionAuthorizer) checkLease(revision, operation string) error {
	if t.Root == "" {
		return fmt.Errorf("%w: trusted lifecycle root required", ErrUnauthorized)
	}
	if err := VerifyIssuedTransactionGrant(t.Root, t.Grant); err != nil {
		return err
	}
	if err := validateTransactionScope(t.Grant.Scope, t.Grant.Operations); err != nil {
		return err
	}
	if !containsString(t.Grant.Operations, operation) && !(operation == "restore" && containsString(t.Grant.Operations, "recover")) {
		return fmt.Errorf("%w: operation outside grant", ErrUnauthorized)
	}
	req := monolithic0de.MutationRequest{LeaseID: t.Grant.LeaseID, Holder: t.Grant.Holder, Fencing: t.Grant.Fencing, Scope: t.Grant.Scope, Revision: revision}
	d, err := t.Store.CheckMutation(req)
	if err != nil {
		return fmt.Errorf("transaction lease check: %w", err)
	}
	if !d.Allowed || d.Lease == nil {
		return fmt.Errorf("%w: transaction lease denied: %s", ErrUnauthorized, d.Reason)
	}
	if d.Lease.Holder != t.Grant.Holder || d.Lease.Scope != t.Grant.Scope || d.Lease.Fencing != t.Grant.Fencing || d.Lease.Revision != revision || d.Lease.ParentLeaseID != t.Grant.ParentLeaseID || t.Grant.ExpiresAt.After(d.Lease.ExpiresAt) {
		return fmt.Errorf("%w: transaction lease ownership/fencing/revision mismatch", ErrUnauthorized)
	}
	if d.Lease.ParentLeaseID != "" {
		childReq := req
		d2, err := t.Store.CheckWorkerMutation(childReq)
		if err != nil {
			return fmt.Errorf("transaction worker check: %w", err)
		}
		if !d2.Allowed {
			return fmt.Errorf("%w: transaction worker lease denied: %s", ErrUnauthorized, d2.Reason)
		}
	}
	return nil
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}
