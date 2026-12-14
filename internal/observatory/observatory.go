// Package observatory exposes a versioned read-only API over the nervous
// store. Operator endpoints include private/org visibility and identifiers;
// public endpoints use the allowlisted projection with token IDs and no
// subjects, correlation IDs, sources or payload.
package observatory

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
)

const (
	apiSchema       = "aift.federation.nervous.observation.api.v1"
	publicAPISchema = "aift.federation.nervous.public.observation.api.v1"
	defaultLimit    = 50
	maxLimit        = 200
)

// Config configures an Observatory server.
type Config struct {
	StoreDir       string
	Policy         time.Duration
	PublicOnly     bool
	Store          *nervous.Store
	OperatorToken  string
	PublicToken    string
	WorkspaceToken string
}

// Server is a read-only HTTP API over one nervous store.
type Server struct {
	store          *nervous.Store
	ownsStore      bool
	operatorToken  string
	publicToken    string
	workspaceToken string
	policy         time.Duration
	publicOnly     bool
	storeDir       string
	mux            *http.ServeMux
	started        time.Time
}

// New opens the store (exclusive ownership) and builds the routes.
func New(cfg Config) (*Server, error) {
	if cfg.Policy <= 0 {
		cfg.Policy = nervous.DefaultFreshness
	}
	ownsStore := cfg.Store == nil
	var store *nervous.Store
	var err error
	if ownsStore {
		store, err = nervous.Open(cfg.StoreDir)
		if err != nil {
			return nil, err
		}
	} else {
		store = cfg.Store
	}
	s := &Server{
		store:          store,
		ownsStore:      ownsStore,
		operatorToken:  cfg.OperatorToken,
		publicToken:    cfg.PublicToken,
		workspaceToken: cfg.WorkspaceToken,
		policy:         cfg.Policy,
		publicOnly:     cfg.PublicOnly,
		storeDir:       cfg.StoreDir,
		started:        time.Now().UTC(),
	}
	s.routes()
	return s, nil
}

// Handler returns the HTTP handler with per-caller token enforcement.
func (s *Server) Handler() http.Handler {
	return s.authMiddleware(s.mux)
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == "/v1/healthz":
			next.ServeHTTP(w, r)
		case strings.HasPrefix(path, "/v1/public/"):
			if s.publicToken != "" && !s.validToken(r, s.publicToken) {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "public token required"})
				return
			}
			next.ServeHTTP(w, r)
		case path == "/v1/workspace/observations" || path == "/v1/workspace/summary":
			if s.workspaceToken == "" || !s.validToken(r, s.workspaceToken) {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "workspace token required"})
				return
			}
			next.ServeHTTP(w, r)
		default:
			// Operator endpoints require a token; an empty token is a
			// misconfiguration, not an implicit bypass.
			if s.operatorToken == "" || !s.validToken(r, s.operatorToken) {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "operator token required"})
				return
			}
			next.ServeHTTP(w, r)
		}
	})
}

func (s *Server) validToken(r *http.Request, expected string) bool {
	authorization := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(authorization, prefix) {
		return false
	}
	got := strings.TrimSpace(strings.TrimPrefix(authorization, prefix))
	if got == "" || expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

// Store returns the backing store for inspection.
func (s *Server) Store() *nervous.Store { return s.store }

// Close closes the store when this server owns it.
func (s *Server) Close() error {
	if !s.ownsStore {
		return nil
	}
	return s.store.Close()
}

func (s *Server) routes() {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/healthz", s.handle(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return map[string]string{"status": "ok"}, nil
	}))
	if !s.publicOnly {
		mux.HandleFunc("/v1/summary", s.handle(func(w http.ResponseWriter, r *http.Request) (any, error) {
			summary, err := s.store.Summary(time.Now().UTC())
			if err != nil {
				return nil, err
			}
			return map[string]any{"schema": "aift.federation.nervous.summary.api.v1", "summary": summary}, nil
		}))
		mux.HandleFunc("/v1/status", s.handle(func(w http.ResponseWriter, r *http.Request) (any, error) {
			summary, err := s.store.Summary(time.Now().UTC())
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"schema":         "aift.federation.nervous.status.api.v1",
				"store":          s.storeDir,
				"policy_seconds": int64(s.policy.Seconds()),
				"public_only":    s.publicOnly,
				"uptime_seconds": int64(time.Since(s.started).Seconds()),
				"verify":         s.store.Verify(),
				"summary":        summary,
			}, nil
		}))
		mux.HandleFunc("/v1/observations", s.handle(func(w http.ResponseWriter, r *http.Request) (any, error) {
			return s.observationPage(r, false)
		}))
	}
	mux.HandleFunc("/v1/workspace/observations", s.handle(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return s.observationPage(r, false)
	}))
	mux.HandleFunc("/v1/workspace/summary", s.handle(func(w http.ResponseWriter, r *http.Request) (any, error) {
		summary, err := s.store.Summary(time.Now().UTC())
		if err != nil {
			return nil, err
		}
		return map[string]any{"schema": "aift.federation.nervous.summary.api.v1", "summary": summary}, nil
	}))
	mux.HandleFunc("/v1/public/observations", s.handle(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return s.observationPage(r, true)
	}))
	mux.HandleFunc("/v1/public/summary", s.handle(func(w http.ResponseWriter, r *http.Request) (any, error) {
		public, err := s.store.ObservePublic(time.Now().UTC(), s.policy)
		if err != nil {
			return nil, err
		}
		return map[string]any{"schema": publicAPISchema, "summary": public.Summary}, nil
	}))
	s.mux = mux
}

type apiFunc func(http.ResponseWriter, *http.Request) (any, error)

func (s *Server) handle(fn apiFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		value, err := fn(w, r)
		if err != nil {
			status := http.StatusInternalServerError
			var apiErr *apiError
			if errors.As(err, &apiErr) {
				status = http.StatusBadRequest
			}
			writeJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
		if value == nil {
			writeJSON(w, http.StatusOK, map[string]any{})
			return
		}
		writeJSON(w, http.StatusOK, value)
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

type query struct {
	limit          int
	cursor         string
	topic          string
	source         string
	classification string
	staleOnly      bool
}

func parseQuery(r *http.Request) (query, error) {
	q := query{limit: defaultLimit}
	values := r.URL.Query()
	if raw := values.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 0 || limit > maxLimit {
			return q, errBadLimit
		}
		if limit == 0 {
			limit = defaultLimit
		}
		q.limit = limit
	}
	q.cursor = values.Get("cursor")
	q.topic = values.Get("topic")
	q.source = values.Get("source")
	q.classification = values.Get("classification")
	if raw := values.Get("stale_only"); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			return q, errBadQuery
		}
		q.staleOnly = parsed
	}
	return q, nil
}

var (
	errBadLimit  = &apiError{"limit must be between 0 and 200"}
	errBadQuery  = &apiError{"invalid boolean query parameter"}
	errBadCursor = &apiError{"invalid cursor"}
	errBadFilter = &apiError{"invalid filter"}
)

type apiError struct{ message string }

func (e *apiError) Error() string { return e.message }

func (s *Server) observationPage(r *http.Request, public bool) (any, error) {
	q, err := parseQuery(r)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if public {
		all, err := s.store.ObservePublic(now, s.policy)
		if err != nil {
			return nil, err
		}
		filtered := filterPublicObservations(all.Observations, q)
		start, err := cursorIndex(filtered, q.cursor)
		if err != nil {
			return nil, err
		}
		end := start + q.limit
		if end > len(filtered) {
			end = len(filtered)
		}
		page := filtered[start:end]
		next := ""
		if end < len(filtered) && len(page) > 0 {
			next = cursorFor(page[len(page)-1].ID)
		}
		return map[string]any{
			"schema":                   publicAPISchema,
			"generated_at":             now,
			"freshness_policy_seconds": int64(s.policy.Seconds()),
			"observations":             page,
			"next_cursor":              next,
			"summary":                  all.Summary,
		}, nil
	}

	all, summary, err := s.store.Observe(now, s.policy)
	if err != nil {
		return nil, err
	}
	filtered := filterObservations(all, q)
	start, err := cursorIndexObservations(filtered, q.cursor)
	if err != nil {
		return nil, err
	}
	end := start + q.limit
	if end > len(filtered) {
		end = len(filtered)
	}
	page := filtered[start:end]
	next := ""
	if end < len(filtered) && len(page) > 0 {
		next = cursorFor(page[len(page)-1].ID)
	}
	return map[string]any{
		"schema":                   apiSchema,
		"generated_at":             now,
		"freshness_policy_seconds": int64(s.policy.Seconds()),
		"observations":             page,
		"next_cursor":              next,
		"summary":                  summary,
	}, nil
}

func cursorFor(id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(id))
}

func filterObservations(observations []nervous.Observation, q query) []nervous.Observation {
	out := make([]nervous.Observation, 0, len(observations))
	for _, observation := range observations {
		if q.topic != "" && !matchPattern(observation.Topic, q.topic) {
			continue
		}
		if q.source != "" && observation.Source != q.source {
			continue
		}
		if q.classification != "" && observation.Classification != q.classification {
			continue
		}
		if q.staleOnly && !observation.Stale {
			continue
		}
		out = append(out, observation)
	}
	return out
}

func filterPublicObservations(observations []nervous.PublicObservation, q query) []nervous.PublicObservation {
	out := make([]nervous.PublicObservation, 0, len(observations))
	for _, observation := range observations {
		if q.topic != "" && !matchPattern(observation.Topic, q.topic) {
			continue
		}
		if q.classification != "" && observation.Classification != q.classification {
			continue
		}
		if q.staleOnly && !observation.Stale {
			continue
		}
		out = append(out, observation)
	}
	return out
}

func matchPattern(value, pattern string) bool {
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(value, strings.TrimSuffix(pattern, "*"))
	}
	return value == pattern
}

func cursorIndex(observations []nervous.PublicObservation, cursor string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, errBadCursor
	}
	for i, observation := range observations {
		if observation.ID == string(decoded) {
			return i + 1, nil
		}
	}
	return 0, errBadCursor
}

func cursorIndexObservations(observations []nervous.Observation, cursor string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, errBadCursor
	}
	for i, observation := range observations {
		if observation.ID == string(decoded) {
			return i + 1, nil
		}
	}
	return 0, errBadCursor
}
