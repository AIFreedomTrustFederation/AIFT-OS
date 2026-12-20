package monolithic0de

// ULP-002 authenticated native lease interface (REST + MCP Streamable HTTP).
// It is transport only: every decision is made by the Store methods above.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nativerepo"
)

const maxBodyBytes = 64 << 10

// HTTPOptions configures the lease interface.
type HTTPOptions struct {
	Version string
	// Repos is the operator-registered repository allowlist used by the
	// native repository MCP tools. Nil disables those tools.
	Repos *nativerepo.Registry
	// OAuthAuthorizationServers, when set, are advertised through RFC 9728
	// protected-resource metadata so OAuth-capable MCP clients can discover
	// where to obtain a credential. Access tokens are still verified only
	// against enrolled credential digests; no token is minted here.
	OAuthAuthorizationServers []string
	PublicBaseURL             string
	// EnableOAuth turns on this node's native OAuth 2.1 authorization server
	// (oauth.go), issuing tokens only for enrolled ULP-002 principals.
	EnableOAuth bool
	// AllowLoopbackCIMD permits http://127.0.0.1 client metadata documents and
	// redirect URIs. For local emulation/acceptance only.
	AllowLoopbackCIMD bool
}

type apiError struct {
	status int
	code   string
	msg    string
}

func mapError(err error) apiError {
	switch {
	case errors.Is(err, ErrUnauthenticated):
		return apiError{401, "unauthenticated", "authentication required"}
	case errors.Is(err, ErrReplay):
		return apiError{401, "replay", err.Error()}
	case errors.Is(err, ErrRevoked):
		return apiError{403, "revoked", err.Error()}
	case errors.Is(err, ErrNotDelegated):
		return apiError{403, "not_delegated", err.Error()}
	case errors.Is(err, ErrOperationDenied):
		return apiError{403, "operation_denied", err.Error()}
	case errors.Is(err, ErrSelfAcceptance):
		return apiError{403, "self_acceptance", err.Error()}
	case errors.Is(err, ErrHolderMismatch):
		return apiError{403, "holder_mismatch", err.Error()}
	case errors.Is(err, ErrPrivateData):
		return apiError{422, "private_data", err.Error()}
	case errors.Is(err, ErrScopeBusy):
		return apiError{409, "conflict", err.Error()}
	case errors.Is(err, ErrConflict):
		return apiError{409, "replay_conflict", err.Error()}
	case errors.Is(err, ErrRenewTooEarly):
		return apiError{409, "renew_too_early", err.Error()}
	case errors.Is(err, ErrNotExecuting):
		return apiError{409, "not_executing", err.Error()}
	case errors.Is(err, ErrStaleFencing):
		return apiError{409, "stale_fencing", err.Error()}
	case errors.Is(err, ErrRevisionMismatch):
		return apiError{409, "revision_mismatch", err.Error()}
	case errors.Is(err, ErrRenewalsExceeded), errors.Is(err, ErrLifetimeExceeded):
		return apiError{409, "bound_exceeded", err.Error()}
	case errors.Is(err, ErrExpired):
		return apiError{410, "expired", err.Error()}
	case errors.Is(err, ErrLeaseNotActive):
		return apiError{410, "not_active", err.Error()}
	case errors.Is(err, ErrLeaseNotFound), errors.Is(err, ErrNotFound):
		return apiError{404, "not_found", "not found"}
	case errors.Is(err, ErrInvalidRequest):
		return apiError{400, "invalid_request", err.Error()}
	case errors.Is(err, ErrIssuerUnavailable), errors.Is(err, ErrStoreBusy), errors.Is(err, ErrCorrupt):
		return apiError{503, "issuer_unavailable", "issuer unavailable; failing closed"}
	default:
		return apiError{500, "internal", "internal error"}
	}
}

type server struct {
	s     *Store
	opt   HTTPOptions
	repos *nativerepo.Registry
}

// NewHTTPHandler returns the ULP-002 lease interface.
func NewHTTPHandler(s *Store, opt HTTPOptions) http.Handler {
	if opt.Version == "" {
		opt.Version = "0.2.0"
	}
	sv := &server{s: s, opt: opt, repos: opt.Repos}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]any{"ok": true}) })
	mux.HandleFunc("GET /.well-known/aift-ulp", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, sv.discovery()) })
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", sv.protectedResource)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", sv.protectedResource)
	mux.HandleFunc("POST /ulp/v2/enrollment/requests", sv.enrollRequest)
	mux.HandleFunc("POST /ulp/v2/receipts/verify", sv.anon("ulp_receipt_verify"))
	mux.HandleFunc("GET /ulp/v2/index", sv.optional("ulp_index"))
	mux.HandleFunc("GET /ulp/v2/evidence/{id}", sv.optional("ulp_evidence_read"))
	mux.HandleFunc("GET /ulp/v2/whoami", sv.authed("ulp_whoami"))
	mux.HandleFunc("GET /ulp/v2/delegations", sv.authed("ulp_delegations"))
	mux.HandleFunc("GET /ulp/v2/principals", sv.authed("ulp_principals"))
	mux.HandleFunc("GET /ulp/v2/conflicts", sv.authed("ulp_conflicts"))
	mux.HandleFunc("GET /ulp/v2/audit/verify", sv.authed("ulp_audit_verify"))
	mux.HandleFunc("POST /ulp/v2/leases", sv.authed("ulp_lease_acquire"))
	mux.HandleFunc("GET /ulp/v2/leases/{id}", sv.authed("ulp_lease_inspect"))
	mux.HandleFunc("POST /ulp/v2/leases/{id}/renew", sv.authed("ulp_lease_renew"))
	mux.HandleFunc("POST /ulp/v2/leases/{id}/release", sv.authed("ulp_lease_release"))
	mux.HandleFunc("POST /ulp/v2/leases/{id}/revoke", sv.authed("ulp_lease_revoke"))
	mux.HandleFunc("POST /ulp/v2/transactions/validate", sv.authed("ulp_transaction_validate"))
	mux.HandleFunc("POST /ulp/v2/transactions/execute", sv.authed("ulp_transaction_execute"))
	mux.HandleFunc("POST /ulp/v2/evidence", sv.authed("ulp_evidence_publish"))
	mux.HandleFunc("POST /ulp/v2/acceptances", sv.authed("ulp_acceptance_record"))
	if opt.EnableOAuth {
		sv.registerOAuth(mux)
	}
	mux.HandleFunc("POST /mcp", sv.mcp)
	mux.HandleFunc("GET /mcp", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", "POST")
		writeJSON(w, 405, map[string]any{"error": "method_not_allowed", "message": "this MCP endpoint does not offer an SSE stream; use POST"})
	})
	return securityHeaders(mux)
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (sv *server) writeErr(w http.ResponseWriter, err error) {
	e := mapError(err)
	if e.status == 401 {
		w.Header().Set("WWW-Authenticate", sv.challenge())
	}
	writeJSON(w, e.status, map[string]any{"error": e.code, "message": e.msg})
}

func (sv *server) challenge() string {
	c := `Bearer realm="aift-ulp"`
	if (sv.opt.EnableOAuth || len(sv.opt.OAuthAuthorizationServers) > 0) && sv.opt.PublicBaseURL != "" {
		c += `, resource_metadata="` + strings.TrimRight(sv.opt.PublicBaseURL, "/") + `/.well-known/oauth-protected-resource/mcp"`
	}
	return c
}

func (sv *server) protectedResource(w http.ResponseWriter, r *http.Request) {
	resource := strings.TrimRight(sv.opt.PublicBaseURL, "/")
	if strings.HasSuffix(r.URL.Path, "/mcp") {
		resource += "/mcp"
	}
	servers := append([]string(nil), sv.opt.OAuthAuthorizationServers...)
	if sv.opt.EnableOAuth {
		servers = append([]string{sv.issuerURL()}, servers...)
	}
	if len(servers) == 0 || sv.opt.PublicBaseURL == "" {
		writeJSON(w, 404, map[string]any{"error": "not_found", "message": "no OAuth authorization server is configured for this node"})
		return
	}
	writeJSON(w, 200, map[string]any{
		"resource":                 resource,
		"authorization_servers":    servers,
		"scopes_supported":         []string{OAuthScope},
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "AIFT Monolithic0de ULP-002 lease interface",
	})
}

func (sv *server) discovery() map[string]any {
	kid, pub, err := sv.s.IssuerPublicKey()
	issuer := map[string]any{"available": err == nil}
	if err == nil {
		issuer["keyId"], issuer["publicKey"], issuer["algorithm"] = kid, pub, "Ed25519"
	}
	return map[string]any{
		"protocol":  ULP002Protocol,
		"extends":   "ULP-001 (Monolithic0de internal/monolithic0de)",
		"version":   sv.opt.Version,
		"issuer":    issuer,
		"testClock": TestClockBuild,
		"oauth": map[string]any{
			"enabled": sv.opt.EnableOAuth,
			"metadata": func() string {
				if sv.opt.EnableOAuth {
					return sv.issuerURL() + "/.well-known/oauth-authorization-server"
				}
				return ""
			}(),
		},
		"policy": map[string]any{
			"leaseSeconds":             int(ULP002LeaseTTL / time.Second),
			"renewAfterSeconds":        int(ULP002RenewAfter / time.Second),
			"renewRequires":            "authenticated holder, executing=true, current fencing, active principal and delegation",
			"clockSkewSeconds":         int(ULP002ClockSkew / time.Second),
			"failClosed":               []string{"issuer unavailable", "expired lease", "stale fence", "changed revision", "revoked principal/delegation/lease"},
			"delegationGrantsMutation": false,
		},
		"authentication": map[string]any{
			"methods": []string{"ed25519-signature", "bearer"},
			"ed25519": map[string]any{
				"headers": []string{"X-ULP-Principal", "X-ULP-Timestamp", "X-ULP-Nonce", "X-ULP-Signature"},
				"message": "ULP-002/1\nMETHOD\nREQUEST_URI\nRFC3339_TIMESTAMP\nNONCE\nHEX_SHA256_BODY",
			},
			"bearer": "Authorization: Bearer <credential>; only the SHA-256 digest is enrolled",
		},
		"operations": map[string]string{
			"enrollment":          "POST /ulp/v2/enrollment/requests (pending; owner approval required)",
			"identity":            "GET /ulp/v2/whoami",
			"delegations":         "GET /ulp/v2/delegations",
			"acquire":             "POST /ulp/v2/leases",
			"inspect":             "GET /ulp/v2/leases/{id}",
			"renew":               "POST /ulp/v2/leases/{id}/renew",
			"release":             "POST /ulp/v2/leases/{id}/release",
			"revoke":              "POST /ulp/v2/leases/{id}/revoke",
			"conflicts":           "GET /ulp/v2/conflicts?scope=",
			"transactionValidate": "POST /ulp/v2/transactions/validate",
			"evidencePublish":     "POST /ulp/v2/evidence",
			"evidenceRead":        "GET /ulp/v2/evidence/{id}",
			"acceptance":          "POST /ulp/v2/acceptances",
			"receiptVerify":       "POST /ulp/v2/receipts/verify",
			"livingIndex":         "GET /ulp/v2/index",
			"auditVerify":         "GET /ulp/v2/audit/verify",
			"mcp":                 "POST /mcp (MCP Streamable HTTP, JSON responses)",
		},
	}
}

func readBody(r *http.Request) ([]byte, string, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil || len(body) > maxBodyBytes {
		return nil, "", ErrInvalidRequest
	}
	sum := sha256.Sum256(body)
	return body, hex.EncodeToString(sum[:]), nil
}

func hasAuth(r *http.Request) bool {
	return r.Header.Get("Authorization") != "" || r.Header.Get("X-ULP-Signature") != ""
}

func (sv *server) authenticate(r *http.Request, digest string) (string, error) {
	c := Credentials{Principal: r.Header.Get("X-ULP-Principal"), Timestamp: r.Header.Get("X-ULP-Timestamp"), Nonce: r.Header.Get("X-ULP-Nonce"),
		Signature: r.Header.Get("X-ULP-Signature"), Method: r.Method, Path: r.URL.RequestURI(), BodyDigest: digest, Resources: sv.resources()}
	if a := r.Header.Get("Authorization"); a != "" {
		if !strings.HasPrefix(a, "Bearer ") {
			return "", ErrUnauthenticated
		}
		c.Bearer = strings.TrimSpace(strings.TrimPrefix(a, "Bearer "))
		if c.Bearer == "" {
			return "", ErrUnauthenticated
		}
	}
	return sv.s.Authenticate(c)
}

// requestArgs merges the JSON body, path id and query into tool arguments.
func requestArgs(r *http.Request, body []byte) (map[string]any, error) {
	args := map[string]any{}
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &args); err != nil {
			return nil, ErrInvalidRequest
		}
	}
	if id := r.PathValue("id"); id != "" {
		args["leaseId"] = id
		args["evidenceId"] = id
	}
	for k, v := range r.URL.Query() {
		if len(v) > 0 {
			args[k] = v[0]
		}
	}
	return args, nil
}

func (sv *server) authed(tool string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, digest, err := readBody(r)
		if err != nil {
			sv.writeErr(w, err)
			return
		}
		p, err := sv.authenticate(r, digest)
		if err != nil {
			sv.writeErr(w, err)
			return
		}
		sv.run(w, r, body, p, tool)
	}
}

func (sv *server) optional(tool string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, digest, err := readBody(r)
		if err != nil {
			sv.writeErr(w, err)
			return
		}
		p := ""
		if hasAuth(r) {
			if p, err = sv.authenticate(r, digest); err != nil {
				sv.writeErr(w, err)
				return
			}
		}
		sv.run(w, r, body, p, tool)
	}
}

func (sv *server) anon(tool string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _, err := readBody(r)
		if err != nil {
			sv.writeErr(w, err)
			return
		}
		sv.run(w, r, body, "", tool)
	}
}

func rawArg(a map[string]any, key string) json.RawMessage {
	v, ok := a[key]
	if !ok {
		return nil
	}
	if s, ok := v.(string); ok {
		return json.RawMessage(s)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

func (sv *server) run(w http.ResponseWriter, r *http.Request, body []byte, principal, tool string) {
	args, err := requestArgs(r, body)
	if err != nil {
		sv.writeErr(w, err)
		return
	}
	out, err := sv.call(principal, tool, args)
	if err != nil {
		sv.writeErr(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (sv *server) enrollRequest(w http.ResponseWriter, r *http.Request) {
	body, _, err := readBody(r)
	if err != nil {
		sv.writeErr(w, err)
		return
	}
	var req struct {
		ID, Kind, DisplayName, PublicKey string
	}
	if err := json.Unmarshal(body, &req); err != nil {
		sv.writeErr(w, ErrInvalidRequest)
		return
	}
	p, err := sv.s.RequestEnrollment(req.ID, req.Kind, req.DisplayName, req.PublicKey)
	if err != nil {
		sv.writeErr(w, err)
		return
	}
	writeJSON(w, 202, map[string]any{"principal": p.Public(), "note": "pending: an owner must approve this enrollment locally before it can authenticate; it carries no authority"})
}

// ---------------------------------------------------------------------------
// Shared tool dispatch (REST and MCP)

func str(a map[string]any, k string) string {
	if v, ok := a[k].(string); ok {
		return v
	}
	return ""
}

func boolean(a map[string]any, k string) bool {
	switch v := a[k].(type) {
	case bool:
		return v
	case string:
		return v == "true"
	}
	return false
}

func integer(a map[string]any, k string) int64 {
	switch v := a[k].(type) {
	case float64:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	case string:
		var n int64
		for _, c := range v {
			if c < '0' || c > '9' {
				return -1
			}
			n = n*10 + int64(c-'0')
		}
		return n
	}
	return 0
}

func strs(a map[string]any, k string) []string {
	var out []string
	if arr, ok := a[k].([]any); ok {
		for _, v := range arr {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func (sv *server) call(principal, tool string, a map[string]any) (any, error) {
	needAuth := func() error {
		if principal == "" {
			return ErrUnauthenticated
		}
		return nil
	}
	switch tool {
	case "ulp_discover":
		return sv.discovery(), nil
	case "ulp_receipt_verify":
		raw, _ := json.Marshal(a["receipt"])
		if a["receipt"] == nil {
			raw, _ = json.Marshal(a)
		}
		var rc Receipt
		if err := json.Unmarshal(raw, &rc); err != nil {
			return nil, ErrInvalidRequest
		}
		_, pub, err := sv.s.IssuerPublicKey()
		if err != nil {
			return nil, err
		}
		if err := VerifyReceipt(rc, pub); err != nil {
			return map[string]any{"valid": false, "reason": err.Error()}, nil
		}
		return map[string]any{"valid": true, "issuer": rc.Issuer, "type": rc.Type, "subject": rc.Subject}, nil
	case "ulp_index":
		recs, err := sv.s.LivingIndex(principal)
		if err != nil {
			return nil, err
		}
		st, _ := sv.s.Status()
		return map[string]any{"protocol": ULP002Protocol, "auditHead": st.AuditHead, "records": recs}, nil
	case "ulp_evidence_read":
		e, err := sv.s.ReadEvidence(str(a, "evidenceId"), principal)
		if err != nil {
			return nil, err
		}
		return map[string]any{"evidence": e}, nil
	}
	if err := needAuth(); err != nil {
		return nil, err
	}
	switch tool {
	case "ulp_whoami":
		ps, err := sv.s.Principals()
		if err != nil {
			return nil, err
		}
		var me *PublicPrincipal
		for i := range ps {
			if ps[i].ID == principal {
				me = &ps[i]
			}
		}
		ds, err := sv.s.Delegations(principal)
		if err != nil {
			return nil, err
		}
		return map[string]any{"principal": me, "delegations": ds, "note": "a delegation bounds what may be requested; mutation requires an active lease"}, nil
	case "ulp_delegations":
		ds, err := sv.s.Delegations(principal)
		if err != nil {
			return nil, err
		}
		return map[string]any{"delegations": ds}, nil
	case "ulp_principals":
		ps, err := sv.s.Principals()
		if err != nil {
			return nil, err
		}
		return map[string]any{"principals": ps}, nil
	case "ulp_conflicts":
		ls, err := sv.s.Conflicts(str(a, "scope"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"scope": str(a, "scope"), "conflicts": ls}, nil
	case "ulp_audit_verify":
		err := sv.s.VerifyAudit()
		st, _ := sv.s.Status()
		return map[string]any{"verified": err == nil, "auditHead": st.AuditHead, "entries": st.AuditEntries}, nil
	case "ulp_lease_acquire":
		l, rc, result, err := sv.s.AcquireAuthenticated(principal, AcquireV2Request{RequestID: str(a, "requestId"), Scope: str(a, "scope"), Revision: str(a, "revision"),
			Operations: strs(a, "operations"), ParentLeaseID: str(a, "parentLeaseId"), Executing: boolean(a, "executing")})
		if err != nil {
			return nil, err
		}
		return map[string]any{"result": result, "lease": l, "receipt": rc}, nil
	case "ulp_lease_inspect":
		l, err := sv.s.Inspect(str(a, "leaseId"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"lease": l}, nil
	case "ulp_lease_renew":
		l, rc, err := sv.s.RenewAuthenticated(principal, str(a, "leaseId"), integer(a, "fencing"), boolean(a, "executing"), str(a, "requestId"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"lease": l, "receipt": rc}, nil
	case "ulp_lease_release":
		l, rc, err := sv.s.ReleaseAuthenticated(principal, str(a, "leaseId"), integer(a, "fencing"), str(a, "requestId"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"lease": l, "receipt": rc}, nil
	case "ulp_lease_revoke":
		l, rc, err := sv.s.RevokeLeaseAuthenticated(principal, str(a, "leaseId"), str(a, "reason"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"lease": l, "receipt": rc}, nil
	case "ulp_lease_session_begin":
		l, sess, rc, err := sv.s.BeginSession(principal, AcquireV2Request{RequestID: str(a, "requestId"),
			Scope: str(a, "scope"), Revision: str(a, "revision"), Operations: strs(a, "operations"),
			ParentLeaseID: str(a, "parentLeaseId"), Executing: boolean(a, "executing")})
		if err != nil {
			return nil, err
		}
		return map[string]any{"lease": l, "session": sv.s.sessionView(sess), "receipt": rc}, nil
	case "ulp_lease_session_end":
		l, rc, err := sv.s.EndSession(principal, str(a, "sessionId"), str(a, "reason"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"lease": l, "receipt": rc}, nil
	case "ulp_lease_session_status":
		st, err := sv.s.SessionStatus(str(a, "sessionId"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"session": st.Session, "lease": st.Lease}, nil
	case "ulp_transaction_validate", "ulp_transaction_authorize":
		d, _, err := sv.s.AuthorizeTransaction(principal, TransactionRequest{LeaseID: str(a, "leaseId"), Fencing: integer(a, "fencing"), Scope: str(a, "scope"),
			Revision: str(a, "revision"), Operation: str(a, "operation")})
		if err != nil {
			return nil, err
		}
		return map[string]any{"allowed": d.Allowed, "reason": d.Reason, "reusable": false, "note": "decision only; call /ulp/v2/transactions/execute to commit"}, nil
	case "ulp_transaction_execute":
		params := rawArg(a, "params")
		out, err := sv.s.ExecuteTransaction(principal, ExecuteRequest{
			LeaseID:          str(a, "leaseId"),
			Fencing:          integer(a, "fencing"),
			Scope:            str(a, "scope"),
			Revision:         str(a, "revision"),
			Operation:        str(a, "operation"),
			ResourceID:       str(a, "resourceId"),
			ExpectedRevision: integer(a, "expectedRevision"),
			IdempotencyKey:   str(a, "idempotencyKey"),
			Driver:           str(a, "driver"),
			Params:           params,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"allowed": out.Allowed, "atomic": out.Atomic, "reason": out.Reason,
			"transaction": out.Transaction, "receipt": out.Receipt,
		}, nil
	case "ulp_evidence_publish":
		e, rc, err := sv.s.PublishEvidence(principal, EvidenceRequest{LeaseID: str(a, "leaseId"), Fencing: integer(a, "fencing"), Kind: str(a, "kind"),
			Digest: str(a, "digest"), URI: str(a, "uri"), Summary: str(a, "summary"), Visibility: str(a, "visibility")})
		if err != nil {
			return nil, err
		}
		return map[string]any{"evidence": e, "receipt": rc}, nil
	case "ulp_acceptance_record":
		ac, rc, err := sv.s.AcceptEvidence(principal, str(a, "evidenceId"), str(a, "verdict"), str(a, "note"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"acceptance": ac, "receipt": rc}, nil
	case "ulp_repository_prepare_candidate":
		if sv.repos == nil {
			return nil, ErrNotFound
		}
		return sv.repositoryPrepare(principal, a)
	case "ulp_repository_execute":
		if sv.repos == nil {
			return nil, ErrNotFound
		}
		return sv.repositoryExecute(principal, a)
	case "ulp_repository_readback":
		if sv.repos == nil {
			return nil, ErrNotFound
		}
		return sv.repositoryReadback(principal, a)
	}
	return nil, ErrNotFound
}

// ---------------------------------------------------------------------------
// MCP (JSON-RPC 2.0 over Streamable HTTP, JSON responses only)

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

var mcpProtocols = map[string]bool{"2025-06-18": true, "2025-03-26": true, "2024-11-05": true}

func obj(props map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

var (
	pStr  = map[string]any{"type": "string"}
	pInt  = map[string]any{"type": "integer"}
	pBool = map[string]any{"type": "boolean"}
	pArr  = map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
)

func mcpTools() []map[string]any {
	t := func(name, desc string, schema map[string]any, readOnly bool) map[string]any {
		return map[string]any{"name": name, "description": desc, "inputSchema": schema, "annotations": map[string]any{"readOnlyHint": readOnly}}
	}
	return []map[string]any{
		t("ulp_discover", "Discover the ULP-002 protocol, policy and issuer key.", obj(map[string]any{}), true),
		t("ulp_whoami", "Verify the authenticated identity and list its standing delegations.", obj(map[string]any{}), true),
		t("ulp_conflicts", "List active leases that overlap a scope.", obj(map[string]any{"scope": pStr}, "scope"), true),
		t("ulp_lease_acquire", "Acquire an exclusive 600-second lease bound to scope, exact revision and operations.",
			obj(map[string]any{"scope": pStr, "revision": pStr, "operations": pArr, "parentLeaseId": pStr, "executing": pBool, "requestId": pStr}, "scope", "revision", "operations"), false),
		t("ulp_lease_inspect", "Inspect a lease.", obj(map[string]any{"leaseId": pStr}, "leaseId"), true),
		t("ulp_lease_renew", "Renew a held lease during active execution (allowed after 300 seconds).", obj(map[string]any{"leaseId": pStr, "fencing": pInt, "executing": pBool, "requestId": pStr}, "leaseId", "fencing", "executing"), false),
		t("ulp_lease_release", "Release a held lease.", obj(map[string]any{"leaseId": pStr, "fencing": pInt, "requestId": pStr}, "leaseId", "fencing"), false),
		t("ulp_lease_revoke", "Revoke a held lease (or one within a revoke-any delegation).", obj(map[string]any{"leaseId": pStr, "reason": pStr}, "leaseId"), false),
		t("ulp_lease_session_begin", "Acquire a 600s lease and start automatic renewal/release supervision (renew after 300s).",
			obj(map[string]any{"scope": pStr, "revision": pStr, "operations": pArr, "parentLeaseId": pStr, "executing": pBool, "requestId": pStr}, "scope", "revision", "operations"), false),
		t("ulp_lease_session_end", "End a lease session, stop renewal and release the lease and its children.",
			obj(map[string]any{"sessionId": pStr, "reason": pStr}, "sessionId"), false),
		t("ulp_lease_session_status", "Inspect a lease session and its current lease.",
			obj(map[string]any{"sessionId": pStr}, "sessionId"), true),
		t("ulp_transaction_authorize", "Validate a lease-bound operation (decision only; not reusable authorization).",
			obj(map[string]any{"leaseId": pStr, "fencing": pInt, "scope": pStr, "revision": pStr, "operation": pStr}, "leaseId", "fencing", "scope", "revision", "operation"), false),
		t("ulp_transaction_execute", "Commit a protected mutation under a lease with atomic native execution or a resource-enforced conditional external write.", obj(map[string]any{"leaseId": pStr, "fencing": pInt, "scope": pStr, "revision": pStr, "operation": pStr, "resourceId": pStr, "expectedRevision": pInt, "idempotencyKey": pStr, "driver": pStr}, "leaseId", "fencing", "scope", "revision", "operation", "resourceId", "expectedRevision", "idempotencyKey", "driver"), false),
		t("ulp_evidence_publish", "Publish content-addressed evidence (sha256) under an active lease. Never include credentials.",
			obj(map[string]any{"leaseId": pStr, "fencing": pInt, "kind": pStr, "digest": pStr, "uri": pStr, "summary": pStr, "visibility": map[string]any{"type": "string", "enum": []string{"public", "restricted"}}}, "leaseId", "fencing", "kind", "digest"), false),
		t("ulp_evidence_read", "Read back published evidence.", obj(map[string]any{"evidenceId": pStr}, "evidenceId"), true),
		t("ulp_acceptance_record", "Record an independent verdict on another principal's evidence.", obj(map[string]any{"evidenceId": pStr, "verdict": map[string]any{"type": "string", "enum": []string{"accept", "reject"}}, "note": pStr}, "evidenceId", "verdict"), false),
		t("ulp_receipt_verify", "Verify an issuer-signed ULP-002 receipt.", obj(map[string]any{"receipt": map[string]any{"type": "object"}}, "receipt"), true),
		t("ulp_index", "Read the Universal Living Index projection of delegations, leases, evidence and acceptances.", obj(map[string]any{}), true),
		t("ulp_repository_prepare_candidate", "Prepare a candidate commit at the exact base revision under an active lease. Writes only a detached worktree; the target ref is not touched.",
			obj(map[string]any{
				"repo": pStr, "baseRevision": pStr, "candidateBranch": pStr, "message": pStr,
				"files":   map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
				"leaseId": pStr, "fencing": pInt, "scope": pStr,
			}, "repo", "baseRevision", "candidateBranch", "files", "message", "leaseId", "fencing", "scope"), false),
		t("ulp_repository_execute", "Publish a prepared candidate with a compare-and-swap push. A moved target aborts; nothing is forced.",
			obj(map[string]any{
				"repo": pStr, "targetBranch": pStr, "baseRevision": pStr, "candidateCommit": pStr,
				"leaseId": pStr, "fencing": pInt, "scope": pStr,
			}, "repo", "targetBranch", "baseRevision", "candidateCommit", "leaseId", "fencing", "scope"), false),
		t("ulp_repository_readback", "Verify the remote target ref against the expected commit under the lease.",
			obj(map[string]any{
				"repo": pStr, "targetBranch": pStr, "expectedCommit": pStr, "baseRevision": pStr,
				"leaseId": pStr, "fencing": pInt, "scope": pStr,
			}, "repo", "targetBranch", "expectedCommit", "baseRevision", "leaseId", "fencing", "scope"), true),
	}
}

func (sv *server) mcp(w http.ResponseWriter, r *http.Request) {
	body, digest, err := readBody(r)
	if err != nil {
		sv.writeErr(w, err)
		return
	}
	principal, err := sv.authenticate(r, digest)
	if err != nil {
		sv.writeErr(w, err)
		return
	}
	var req rpcReq
	if err := json.Unmarshal(body, &req); err != nil || req.JSONRPC != "2.0" || req.Method == "" {
		writeJSON(w, 400, map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": -32600, "message": "invalid request"}})
		return
	}
	if len(req.ID) == 0 { // notification
		w.WriteHeader(http.StatusAccepted)
		return
	}
	reply := func(result any) { writeJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}) }
	rpcErr := func(code int, msg string) {
		writeJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": code, "message": msg}})
	}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		v := "2025-06-18"
		if mcpProtocols[p.ProtocolVersion] {
			v = p.ProtocolVersion
		}
		reply(map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "aift-monolithic0de-ulp002", "version": sv.opt.Version},
			"instructions":    "AIFT Federation native lease authority (ULP-002 over ULP-001). Acquire a lease before any mutation; renew only while executing after 300s; publish evidence; release when done. Never send credentials in evidence.",
		})
	case "ping":
		reply(map[string]any{})
	case "tools/list":
		reply(map[string]any{"tools": mcpTools()})
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || p.Name == "" {
			rpcErr(-32602, "invalid params")
			return
		}
		if p.Arguments == nil {
			p.Arguments = map[string]any{}
		}
		known := false
		for _, t := range mcpTools() {
			if t["name"] == p.Name {
				known = true
			}
		}
		if !known {
			rpcErr(-32602, "unknown tool")
			return
		}
		out, err := sv.call(principal, p.Name, p.Arguments)
		if err != nil {
			e := mapError(err)
			out = map[string]any{"error": e.code, "message": e.msg}
			text, _ := json.Marshal(out)
			reply(map[string]any{"content": []any{map[string]any{"type": "text", "text": string(text)}}, "structuredContent": out, "isError": true})
			return
		}
		text, _ := json.Marshal(out)
		reply(map[string]any{"content": []any{map[string]any{"type": "text", "text": string(text)}}, "structuredContent": out, "isError": false})
	default:
		rpcErr(-32601, "method not found")
	}
}
