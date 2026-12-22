// Package aloha provides reusable ALOHA-001.1 Transcendent Intelligence reasoning
// contracts for AIFT-OS without duplicating canonical Monolithic0de authority.
//
// Authority Separation Invariant:
//   - Reasoning holds zero executable authority and cannot self-authorize mutations.
//   - Protected operations MUST delegate through AuthorityAdapter to canonical
//     AIFT-OS V14 Monolithic0de (<=600s human-steward leases, monotonic fencing,
//     temporal integrity, exact delegate/resource/revision binding, atomic
//     execution, and signed receipts).
//   - ALOHA-001 remains in "proposed" status until every commissioning gate passes.
package aloha

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

const (
	ProtocolID             = "ALOHA-001"
	ProtocolVersion        = "0.1.0"
	CharterStatus          = "proposed"
	CommissioningStatus    = "proposed_prototype_not_commissioned"
	StandardLeaseDuration  = 600 * time.Second
	RecommendedRenewal     = 300 * time.Second
	TemporalSkewTolerance  = 2 * time.Minute
	MaxPeerFreshnessWindow = 120 * time.Second
)

// Mode enumerates the Seven Universal Intelligence Modes of ALOHA-001.
type Mode string

const (
	ModeObserve     Mode = "observe"
	ModeContemplate Mode = "contemplate"
	ModeDream       Mode = "dream"
	ModeDiscern     Mode = "discern"
	ModeCreate      Mode = "create"
	ModeManifest    Mode = "manifest"
	ModeTranscend   Mode = "transcend"
)

// ValidModes returns all seven canonical ALOHA-001 reasoning modes.
func ValidModes() []Mode {
	return []Mode{
		ModeObserve,
		ModeContemplate,
		ModeDream,
		ModeDiscern,
		ModeCreate,
		ModeManifest,
		ModeTranscend,
	}
}

// IsValidMode checks whether m is one of the seven canonical modes.
func IsValidMode(m Mode) bool {
	for _, candidate := range ValidModes() {
		if candidate == m {
			return true
		}
	}
	return false
}

// EpistemicClass separates scientific evidence from philosophical, symbolic, and speculative statements.
type EpistemicClass string

const (
	EpistemicScientificEvidence          EpistemicClass = "scientific_evidence"
	EpistemicPhilosophicalInterpretation EpistemicClass = "philosophical_interpretation"
	EpistemicSymbolicExpression          EpistemicClass = "symbolic_expression"
	EpistemicSpeculativeHypothesis       EpistemicClass = "speculative_hypothesis"
)

// InferenceProvenance explicitly distinguishes real model reasoning from fallbacks and simulations.
type InferenceProvenance string

const (
	ProvenanceActualNativeLLM       InferenceProvenance = "actual_native_llm"
	ProvenanceDeterministicFallback InferenceProvenance = "deterministic_fallback"
	ProvenanceSimulatedInference    InferenceProvenance = "simulated_inference"
	ProvenanceUnavailableInference  InferenceProvenance = "unavailable_inference"
)

// EvidenceStatus classifies whether an evidence artifact has verified cryptographic provenance.
type EvidenceStatus string

const (
	EvidenceVerifiedProvenance  EvidenceStatus = "verified_provenance"
	EvidenceUnverifiedReference EvidenceStatus = "unverified_reference"
)

// DimensionSpec describes one of the Ten Contemplative Reasoning Dimensions.
type DimensionSpec struct {
	Index          int            `json:"index"`
	ID             string         `json:"id"`
	Title          string         `json:"title"`
	TreeRegion     string         `json:"treeRegion"`
	Intelligence   string         `json:"intelligence"`
	EpistemicClass EpistemicClass `json:"epistemicClass"`
}

// TenDimensions returns the canonical Ten Dimensions of ALOHA-001.
func TenDimensions() []DimensionSpec {
	return []DimensionSpec{
		{Index: 1, ID: "empirical-grounding", Title: "Empirical Grounding & Evidence", TreeRegion: "roots", Intelligence: "ALIA", EpistemicClass: EpistemicScientificEvidence},
		{Index: 2, ID: "relational-ecology", Title: "Relational & Systemic Ecology", TreeRegion: "roots", Intelligence: "CircleUnchain", EpistemicClass: EpistemicPhilosophicalInterpretation},
		{Index: 3, ID: "contemplative-coherence", Title: "Contemplative Meaning & Coherence", TreeRegion: "trunk", Intelligence: "ALO'ha", EpistemicClass: EpistemicPhilosophicalInterpretation},
		{Index: 4, ID: "ethical-discernment", Title: "Ethical Discernment & Compassion", TreeRegion: "heartwood", Intelligence: "Genesis", EpistemicClass: EpistemicPhilosophicalInterpretation},
		{Index: 5, ID: "epistemic-humility", Title: "Epistemic Humility & Uncertainty", TreeRegion: "trunk", Intelligence: "Hermes", EpistemicClass: EpistemicScientificEvidence},
		{Index: 6, ID: "creative-emergence", Title: "Creative Imagination & Emergence", TreeRegion: "branches", Intelligence: "Aetherion", EpistemicClass: EpistemicSpeculativeHypothesis},
		{Index: 7, ID: "sovereign-pluralism", Title: "Sovereign Freedom & Pluralism", TreeRegion: "branches", Intelligence: "CircleUnchain", EpistemicClass: EpistemicPhilosophicalInterpretation},
		{Index: 8, ID: "consent-governance", Title: "Governance, Consent & Authority Separation", TreeRegion: "heartwood", Intelligence: "Monolithic0de", EpistemicClass: EpistemicScientificEvidence},
		{Index: 9, ID: "continuity-resilience", Title: "Continuity, Resilience & Rollback", TreeRegion: "leaves", Intelligence: "BookSmith", EpistemicClass: EpistemicScientificEvidence},
		{Index: 10, ID: "transcendent-synthesis", Title: "Transcendent Synthesis & Assumption Renewal", TreeRegion: "fruits", Intelligence: "Dreamweaver", EpistemicClass: EpistemicSymbolicExpression},
	}
}

// UntrustedDataEnvelope enforces structural separation between untrusted prompts
// and trusted system instructions / executable authority.
type UntrustedDataEnvelope struct {
	TrustLevel             string `json:"trustLevel"`
	Payload                string `json:"payload"`
	SHA256                 string `json:"sha256"`
	HasExecutableAuthority bool   `json:"hasExecutableAuthority"`
}

// WrapUntrustedPrompt wraps raw caller text inside a strictly non-executable data envelope.
func WrapUntrustedPrompt(raw string) UntrustedDataEnvelope {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) > 4000 {
		trimmed = trimmed[:4000]
	}
	sum := sha256.Sum256([]byte(trimmed))
	return UntrustedDataEnvelope{
		TrustLevel:             "UNTRUSTED_DATA",
		Payload:                trimmed,
		SHA256:                 hex.EncodeToString(sum[:]),
		HasExecutableAuthority: false,
	}
}

// EvidencePayload is the canonical signed payload for provenance-verified evidence.
type EvidencePayload struct {
	ID            string `json:"id"`
	Repo          string `json:"repo"`
	CommitSHA     string `json:"commitSha"`
	ContentSHA256 string `json:"contentSha256"`
	VerifiedBy    string `json:"verifiedBy"`
}

// SignedEvidenceRecord binds an EvidencePayload to a pinned verifier's Ed25519 signature.
type SignedEvidenceRecord struct {
	VerifierID      string          `json:"verifierId"`
	Payload         EvidencePayload `json:"payload"`
	SignatureBase64 string          `json:"signatureBase64"`
}

// EvidenceAuditEntry records verification status for one evidence item.
type EvidenceAuditEntry struct {
	Reference          string         `json:"reference"`
	VerificationStatus EvidenceStatus `json:"verificationStatus"`
	Reason             string         `json:"reason,omitempty"`
	VerifiedBy         string         `json:"verifiedBy,omitempty"`
}

// EvidenceAuditResult summarizes verified vs unverified evidence inputs.
type EvidenceAuditResult struct {
	Verified        []EvidenceAuditEntry `json:"verified"`
	Unverified      []EvidenceAuditEntry `json:"unverified"`
	VerifiedCount   int                  `json:"verifiedCount"`
	UnverifiedCount int                  `json:"unverifiedCount"`
}

// VerifyEvidenceProvenance verifies signed evidence against pinned Ed25519 verifier keys
// and classifies arbitrary raw strings strictly as unverified_reference.
func VerifyEvidenceProvenance(
	rawReferences []string,
	signedRecords []SignedEvidenceRecord,
	pinnedVerifiers map[string]ed25519.PublicKey,
) EvidenceAuditResult {
	res := EvidenceAuditResult{
		Verified:   []EvidenceAuditEntry{},
		Unverified: []EvidenceAuditEntry{},
	}

	for _, ref := range rawReferences {
		trimmed := strings.TrimSpace(ref)
		if trimmed == "" {
			continue
		}
		res.Unverified = append(res.Unverified, EvidenceAuditEntry{
			Reference:          trimmed,
			VerificationStatus: EvidenceUnverifiedReference,
			Reason:             "RAW_STRING_WITHOUT_SIGNED_PROVENANCE",
		})
	}

	for _, rec := range signedRecords {
		vid := rec.VerifierID
		if vid == "" {
			vid = rec.Payload.VerifiedBy
		}
		pub, ok := pinnedVerifiers[vid]
		if !ok || len(pub) != ed25519.PublicKeySize {
			res.Unverified = append(res.Unverified, EvidenceAuditEntry{
				Reference:          rec.Payload.ID,
				VerificationStatus: EvidenceUnverifiedReference,
				Reason:             "UNPINNED_OR_MISSING_VERIFIER",
			})
			continue
		}
		if !isHexLength(rec.Payload.CommitSHA, 40) || !isHexLength(rec.Payload.ContentSHA256, 64) {
			res.Unverified = append(res.Unverified, EvidenceAuditEntry{
				Reference:          rec.Payload.ID,
				VerificationStatus: EvidenceUnverifiedReference,
				Reason:             "INVALID_COMMIT_OR_CONTENT_DIGEST",
			})
			continue
		}
		sig, err := base64.StdEncoding.DecodeString(rec.SignatureBase64)
		if err != nil || len(sig) != ed25519.SignatureSize {
			res.Unverified = append(res.Unverified, EvidenceAuditEntry{
				Reference:          rec.Payload.ID,
				VerificationStatus: EvidenceUnverifiedReference,
				Reason:             "INVALID_SIGNATURE_ENCODING",
			})
			continue
		}
		canonicalBytes, err := json.Marshal(rec.Payload)
		if err != nil || !ed25519.Verify(pub, canonicalBytes, sig) {
			res.Unverified = append(res.Unverified, EvidenceAuditEntry{
				Reference:          rec.Payload.ID,
				VerificationStatus: EvidenceUnverifiedReference,
				Reason:             "INVALID_PROVENANCE_SIGNATURE",
			})
			continue
		}
		res.Verified = append(res.Verified, EvidenceAuditEntry{
			Reference:          fmt.Sprintf("%s@%s", rec.Payload.Repo, rec.Payload.CommitSHA),
			VerificationStatus: EvidenceVerifiedProvenance,
			VerifiedBy:         vid,
		})
	}

	res.VerifiedCount = len(res.Verified)
	res.UnverifiedCount = len(res.Unverified)
	return res
}

// ComputeDeliberationDigest binds session, prompt, mode, and dimensions into one canonical SHA-256 digest.
func ComputeDeliberationDigest(sessionID, prompt string, mode Mode, selectedDimensions []string) string {
	sortedDims := append([]string(nil), selectedDimensions...)
	sort.Strings(sortedDims)
	promptSum := sha256.Sum256([]byte(prompt))
	payload := struct {
		Protocol           string   `json:"protocol"`
		ProtocolVersion    string   `json:"protocolVersion"`
		SessionID          string   `json:"sessionId"`
		PromptSHA256       string   `json:"promptSha256"`
		Mode               Mode     `json:"mode"`
		SelectedDimensions []string `json:"selectedDimensions"`
	}{
		Protocol:           ProtocolID,
		ProtocolVersion:    ProtocolVersion,
		SessionID:          sessionID,
		PromptSHA256:       hex.EncodeToString(promptSum[:]),
		Mode:               mode,
		SelectedDimensions: sortedDims,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// PeerPerspectivePayload binds a sovereign peer contribution to session, digest, version, freshness, and nonce.
type PeerPerspectivePayload struct {
	Protocol           string         `json:"protocol"`
	ProtocolVersion    string         `json:"protocolVersion"`
	SessionID          string         `json:"sessionId"`
	DeliberationDigest string         `json:"deliberationDigest"`
	NodeID             string         `json:"nodeId"`
	KeyID              string         `json:"keyId"`
	CharterSHA256      string         `json:"charterSha256"`
	DimensionID        string         `json:"dimensionId"`
	EpistemicClass     EpistemicClass `json:"epistemicClass"`
	Stance             string         `json:"stance"`
	Statement          string         `json:"statement"`
	Nonce              string         `json:"nonce"`
	IssuedAtUnixMs     int64          `json:"issuedAtMs"`
	ExpiresAtUnixMs    int64          `json:"expiresAtMs"`
}

// ValidatePeerPerspective enforces exact session, digest, protocol version, charter, and freshness bounds.
// Callers MUST additionally check durable peer quarantine, key rotation/revocation, Ed25519 signature,
// and durable replay nonce consumption before accepting the contribution.
func ValidatePeerPerspective(
	p PeerPerspectivePayload,
	expectedSessionID string,
	expectedDigest string,
	expectedCharterSHA256 string,
	now time.Time,
) error {
	if p.Protocol != ProtocolID || p.ProtocolVersion != ProtocolVersion {
		return errors.New("PEER_PROTOCOL_VERSION_MISMATCH")
	}
	if p.SessionID == "" || p.SessionID != expectedSessionID {
		return errors.New("PEER_SESSION_MISMATCH")
	}
	if p.DeliberationDigest == "" || p.DeliberationDigest != expectedDigest {
		return errors.New("PEER_DIGEST_MISMATCH")
	}
	if p.CharterSHA256 != expectedCharterSHA256 {
		return errors.New("CHARTER_DIGEST_TAMPERED")
	}
	if strings.TrimSpace(p.Nonce) == "" {
		return errors.New("PEER_MISSING_NONCE")
	}
	nowMs := now.UnixMilli()
	// Timestamps are Unix milliseconds and must be positive. Rejecting
	// non-positive values also keeps the freshness arithmetic below free of
	// int64 overflow for crafted inputs such as math.MinInt64.
	if p.IssuedAtUnixMs <= 0 || p.ExpiresAtUnixMs <= 0 {
		return errors.New("PEER_CONTRIBUTION_INVALID_TIME")
	}
	if p.ExpiresAtUnixMs <= p.IssuedAtUnixMs {
		return errors.New("PEER_CONTRIBUTION_INVALID_TIME")
	}
	if p.IssuedAtUnixMs > nowMs {
		return errors.New("PEER_CONTRIBUTION_FUTURE")
	}
	if nowMs >= p.ExpiresAtUnixMs {
		return errors.New("PEER_CONTRIBUTION_STALE")
	}
	// Freshness: stale when nowMs - issuedAtMs > window. Compare against
	// issuedAtMs directly so no subtraction of untrusted input can overflow.
	// The window subtraction is guarded against underflow for clocks before
	// the Unix epoch plus the window.
	windowMs := MaxPeerFreshnessWindow.Milliseconds()
	if nowMs < math.MinInt64+windowMs || p.IssuedAtUnixMs < nowMs-windowMs {
		return errors.New("PEER_CONTRIBUTION_STALE")
	}
	return nil
}

// AuthorityTransactionRequest matches AIFT-OS V14 Monolithic0de ExecuteTransaction semantics.
// Package aloha intentionally defines ONLY this adapter contract and NEVER implements
// a parallel or duplicate authority engine.
type AuthorityTransactionRequest struct {
	LeaseID                       string `json:"leaseId"`
	Fencing                       uint64 `json:"fencing"`
	Holder                        string `json:"holder"`
	Scope                         string `json:"scope"`
	ResourceID                    string `json:"resourceId"`
	Revision                      string `json:"revision"`
	ExpectedResourceRevision      uint64 `json:"expectedResourceRevision"`
	Operation                     string `json:"operation"`
	IdempotencyKey                string `json:"idempotencyKey"`
	AuthorID                      string `json:"authorId"`
	IndependentVerifierID         string `json:"independentVerifierId"`
	TouchesFoundationalSafeguards bool   `json:"touchesFoundationalSafeguards"`
}

// ValidateAuthorityRequestPreconditions performs fail-closed structural checks before forwarding
// to canonical AIFT-OS Monolithic0de authority.
func ValidateAuthorityRequestPreconditions(req AuthorityTransactionRequest) error {
	if req.TouchesFoundationalSafeguards {
		return errors.New("FOUNDATIONAL_SAFEGUARD_MODIFICATION_FORBIDDEN")
	}
	if strings.TrimSpace(req.LeaseID) == "" {
		return errors.New("MISSING_MONOLITHIC0DE_LEASE")
	}
	if strings.TrimSpace(req.Holder) == "" || strings.TrimSpace(req.Scope) == "" || strings.TrimSpace(req.ResourceID) == "" || strings.TrimSpace(req.Revision) == "" {
		return errors.New("INVALID_AUTHORITY_BINDING")
	}
	if strings.TrimSpace(req.IdempotencyKey) == "" {
		return errors.New("MISSING_IDEMPOTENCY_KEY")
	}
	if strings.TrimSpace(req.IndependentVerifierID) == "" || req.IndependentVerifierID == req.AuthorID {
		return errors.New("INDEPENDENT_VERIFICATION_REQUIRED")
	}
	return nil
}

// ExecutionReceipt represents a signed receipt emitted by canonical AIFT-OS Monolithic0de.
type ExecutionReceipt struct {
	TxID                string `json:"txId"`
	LeaseID             string `json:"leaseId"`
	Fencing             uint64 `json:"fencing"`
	Scope               string `json:"scope"`
	ResourceID          string `json:"resourceId"`
	NewResourceRevision uint64 `json:"newResourceRevision"`
	ReadbackVerified    bool   `json:"readbackVerified"`
	SignatureBase64     string `json:"signatureBase64"`
}

// AuthorityAdapter is the sole execution boundary connecting ALOHA-001 reasoning
// to canonical native AIFT-OS V14 Monolithic0de authority. Implementations MUST fail closed
// when canonical authority is unavailable.
type AuthorityAdapter interface {
	ExecuteTransaction(ctx context.Context, req AuthorityTransactionRequest) (ExecutionReceipt, error)
}

func isHexLength(s string, expectedLen int) bool {
	if len(s) != expectedLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}
