package modulectl

import (
	"fmt"
	"strings"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
)

// ULPAuthorizer binds a lifecycle mutation to an active Monolithic0de lease:
// holder, scope, revision (exact source/artifact revision), fencing token and
// requested operation. It never creates or renews leases; the operator/wallet
// acquires them through Monolithic0de. A parent lease is checked with the
// worker child path when the leased revision has a parent.
type ULPAuthorizer struct {
	Store         *monolithic0de.Store
	Holder        string
	Scope         string
	LeaseID       string
	Fencing       int64
	Revision      string
	Operations    []string
	ParentLeaseID string
}

func (u *ULPAuthorizer) Authorize(m Mutation) error {
	if u.Store == nil || u.LeaseID == "" || u.Holder == "" || u.Scope == "" {
		return fmt.Errorf("%w: incomplete ULP lease binding", ErrUnauthorized)
	}
	// The checked lease scope grants authority; Operations can only narrow it.
	parts := strings.Split(u.Scope, "/")
	if len(parts) == 4 && parts[3] == "worker" {
		parts = parts[:3]
	}
	if len(parts) != 3 || parts[0] != "module" || !idPattern.MatchString(m.ModuleID) || parts[1] != m.ModuleID {
		return fmt.Errorf("%w: lease scope is not bound to module %s", ErrUnauthorized, m.ModuleID)
	}
	grant := parts[2]
	covered := grant == m.Operation ||
		(grant == "restart" && (m.Operation == "stop" || m.Operation == "start")) ||
		(grant == "remove" && m.Operation == "stop")
	if !covered || m.Operation == "" {
		return fmt.Errorf("%w: operation %s not covered by authoritative scope", ErrUnauthorized, m.Operation)
	}
	allowed := false
	for _, op := range u.Operations {
		if op == m.Operation {
			allowed = true
			break
		}
	}
	if !allowed || u.Revision == "" || u.Revision != m.Revision {
		return fmt.Errorf("%w: missing operation grant or revision mismatch", ErrUnauthorized)
	}
	req := monolithic0de.MutationRequest{
		LeaseID:  u.LeaseID,
		Holder:   u.Holder,
		Fencing:  u.Fencing,
		Scope:    u.Scope,
		Revision: m.Revision,
	}
	d, err := u.Store.CheckMutation(req)
	if err != nil {
		return fmt.Errorf("ULP lease check: %w", err)
	}
	if !d.Allowed {
		return fmt.Errorf("%w: ULP lease denied: %s", ErrUnauthorized, d.Reason)
	}
	if d.Lease == nil {
		return fmt.Errorf("%w: ULP lease decision missing lease", ErrUnauthorized)
	}
	if d.Lease.Holder != u.Holder || d.Lease.Scope != u.Scope || d.Lease.Fencing != u.Fencing {
		return fmt.Errorf("%w: ULP lease ownership/fencing mismatch", ErrUnauthorized)
	}
	if d.Lease.Revision != m.Revision {
		return fmt.Errorf("%w: ULP lease revision %s != mutation %s", ErrUnauthorized, d.Lease.Revision, m.Revision)
	}
	if strings.HasSuffix(u.Scope, "/worker") && d.Lease.ParentLeaseID == "" {
		return fmt.Errorf("%w: worker scope requires a parent lease", ErrUnauthorized)
	}
	if d.Lease.ParentLeaseID != "" {
		childReq := req
		childReq.LeaseID = d.Lease.ID
		d2, err := u.Store.CheckWorkerMutation(childReq)
		if err != nil {
			return fmt.Errorf("ULP worker check: %w", err)
		}
		if !d2.Allowed {
			return fmt.Errorf("%w: ULP worker lease denied: %s", ErrUnauthorized, d2.Reason)
		}
	}
	return nil
}
