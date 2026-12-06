package uxihttp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/automationstatus"
	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/uxi"
)

type Server struct {
	Engine      *uxi.Engine
	mux         *http.ServeMux
	messageJobs *messageJobs
}

func New(engine *uxi.Engine) (*Server, error) {
	if engine == nil {
		return nil, errors.New("engine is required")
	}
	store, err := newMessageJobStore(engine.Store.Root())
	if err != nil {
		return nil, err
	}
	persisted, err := store.list()
	if err != nil {
		return nil, err
	}
	jobs := newMessageJobs()
	jobs.store = store
	for _, job := range persisted {
		if job.Status == "running" || job.Status == "interrupted" {
			committed, found, err := engine.Store.FindJobExchange(job.SessionID, job.ID)
			if err != nil {
				return nil, fmt.Errorf("reconcile job %s: %w", job.ID, err)
			}
			if found {
				job.Status = "completed"
				job.Error = ""
				job.Result = &committed
				job.FinishedAt = time.Now().UTC()
				if err := store.save(job); err != nil {
					return nil, err
				}
			}
		}
		if job.Status == "running" {
			job.Status = "interrupted"
			job.Error = "inference interrupted; outcome requires reconciliation"
			job.FinishedAt = time.Now().UTC()
			if err := store.save(job); err != nil {
				return nil, err
			}
		}
		copy := job
		jobs.jobs[job.ID] = &copy
		if job.Status == "interrupted" {
			jobs.active[job.SessionID] = job.ID
		}
	}
	s := &Server{Engine: engine, mux: http.NewServeMux(), messageJobs: jobs}
	s.routes()
	return s, nil
}

func (s *Server) Handler() http.Handler {
	return securityHeaders(s.mux)
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /health", s.handleHealth)
	s.mux.HandleFunc("GET /tree", s.handleTreeGame)
	s.mux.HandleFunc("GET /world", s.handleWorldGame)
	s.mux.HandleFunc("GET /expedition", func(w http.ResponseWriter, r *http.Request) { writeHTML(w, expeditionHTML) })
	s.mux.HandleFunc("GET /v1/system", s.handleSystem)
	s.mux.HandleFunc("GET /v1/automation/status", s.handleAutomationStatus)
	s.mux.HandleFunc("GET /v1/repositories", s.handleRepositories)
	s.mux.HandleFunc("GET /v1/adapters", s.handleAdapters)
	s.mux.HandleFunc("GET /v1/sources", s.handleSources)
	s.mux.HandleFunc("GET /v1/artifacts/{id}", s.handleArtifact)
	s.mux.HandleFunc("GET /v1/federation/tree", s.handleFederationTree)
	s.mux.HandleFunc("GET /v1/federation/world", s.handleFederationWorld)
	s.mux.HandleFunc("GET /v1/federation/geometry", s.handleFederationGeometry)
	s.mux.HandleFunc("GET /v1/federation/world-snapshot", s.handleWorldSnapshot)
	s.mux.HandleFunc("GET /v1/adapters/forge/mission", s.handleForgeMission)
	s.mux.HandleFunc("GET /v1/sessions", s.handleListSessions)
	s.mux.HandleFunc("POST /v1/sessions", s.handleCreateSession)
	s.mux.HandleFunc("GET /v1/sessions/{id}", s.handleGetSession)
	s.mux.HandleFunc("POST /v1/sessions/{id}/messages", s.handleMessage)
	s.mux.HandleFunc("POST /v1/sessions/{id}/messages/async", s.handleAsyncMessage)
	s.mux.HandleFunc("GET /v1/sessions/{id}/message-jobs/{jobID}", s.handleMessageJob)
	s.mux.HandleFunc("POST /v1/sessions/{id}/plans", s.handlePlan)
	s.mux.HandleFunc("POST /v1/sessions/{id}/actions", s.handleAction)
	s.mux.HandleFunc("POST /v1/sessions/{id}/actions/{actionID}/decision", s.handleActionDecision)
	s.mux.HandleFunc("POST /v1/sessions/{id}/actions/{actionID}/invoke", s.handleActionInvoke)
	s.mux.HandleFunc("GET /v1/events", s.handleEvents)
	s.mux.HandleFunc("GET /", s.handleIndex)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "pass",
		"service": "aiftd",
		"time":    time.Now().UTC(),
	})
}

func (s *Server) handleTreeGame(w http.ResponseWriter, r *http.Request) {
	writeHTML(w, treeGameHTML)
}

func (s *Server) handleWorldGame(w http.ResponseWriter, r *http.Request) {
	writeHTML(w, worldGameHTML)
}

// The desktop gateway consumes only this versioned aggregate, never the full system view.
func (s *Server) handleAutomationStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"protocol":   "aift-os-automation/1",
		"automation": automationstatus.Observe(r.Context(), os.Getenv("AIFT_AUTOMATION_URL")),
	})
}

func (s *Server) handleSystem(w http.ResponseWriter, r *http.Request) {
	repos, err := s.Engine.Repositories()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "active",
		"mode":             "governed-read-only-execution",
		"aift_root":        s.Engine.AIFTRoot,
		"data_root":        s.Engine.Store.Root(),
		"repository_count": len(repos),
		"truth_contract":   "observed evidence outranks generated claims",
		"automation":       automationstatus.Observe(r.Context(), os.Getenv("AIFT_AUTOMATION_URL")),
	})
}

func (s *Server) handleRepositories(w http.ResponseWriter, r *http.Request) {
	repos, err := s.Engine.Repositories()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"repositories": repos})
}

func (s *Server) handleAdapters(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"adapters": s.Engine.Adapters.List()})
}

func (s *Server) handleSources(w http.ResponseWriter, r *http.Request) {
	sources, evidence, err := uxi.DiscoverIntegrationSources(s.Engine.AIFTRoot)
	if err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sources": sources, "evidence": evidence})
}

func (s *Server) handleArtifact(w http.ResponseWriter, r *http.Request) {
	artifact, err := s.Engine.Store.ReadArtifact(r.PathValue("id"))
	if errors.Is(err, uxi.ErrNotFound) {
		writeError(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(artifact)
}

func (s *Server) handleFederationTree(w http.ResponseWriter, r *http.Request) {
	repos, err := s.Engine.Repositories()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, uxi.BuildFederationTree(repos))
}

func (s *Server) handleFederationWorld(w http.ResponseWriter, r *http.Request) {
	repos, err := s.Engine.Repositories()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, uxi.BuildFederationWorld(repos))
}

func (s *Server) handleFederationGeometry(w http.ResponseWriter, r *http.Request) {
	repos, err := s.Engine.Repositories()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, uxi.BuildFederationGeometry(repos))
}

func (s *Server) handleWorldSnapshot(w http.ResponseWriter, r *http.Request) {
	repos, err := s.Engine.Repositories()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, uxi.BuildWorldSnapshot(repos))
}

func (s *Server) handleForgeMission(w http.ResponseWriter, r *http.Request) {
	mission, evidence, err := uxi.InspectForgeMission(s.Engine.AIFTRoot)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mission": mission, "evidence": evidence})
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	sessions, err := s.Engine.Store.ListSessions()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

func (s *Server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Title string `json:"title"`
	}
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	session, err := s.Engine.Store.CreateSession(input.Title)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, publicSession(session))
}

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	session, err := s.Engine.Store.GetSession(r.PathValue("id"))
	if errors.Is(err, uxi.ErrNotFound) {
		writeError(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, publicSession(session))
}

func (s *Server) handleMessage(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Content string `json:"content"`
	}
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	session, err := s.Engine.HandleMessage(r.Context(), r.PathValue("id"), input.Content)
	if errors.Is(err, uxi.ErrNotFound) {
		writeError(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, publicSession(session))
}

func (s *Server) handlePlan(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Objective string         `json:"objective"`
		Steps     []uxi.PlanStep `json:"steps"`
	}
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	session, err := s.Engine.Store.AddPlan(r.PathValue("id"), uxi.Plan{Objective: input.Objective, Steps: input.Steps})
	if errors.Is(err, uxi.ErrNotFound) {
		writeError(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, publicSession(session))
}

func (s *Server) handleAction(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Kind             string         `json:"kind"`
		Target           string         `json:"target"`
		Risk             string         `json:"risk"`
		ApprovalRequired bool           `json:"approval_required"`
		Parameters       map[string]any `json:"parameters"`
	}
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	session, err := s.Engine.Store.ProposeAction(r.PathValue("id"), uxi.Action{
		Kind: input.Kind, Target: input.Target, Risk: input.Risk,
		ApprovalRequired: input.ApprovalRequired, Parameters: input.Parameters,
	})
	if errors.Is(err, uxi.ErrNotFound) {
		writeError(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, publicSession(session))
}

func (s *Server) handleActionDecision(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Decision string `json:"decision"`
		Actor    string `json:"actor"`
	}
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	session, err := s.Engine.Store.DecideAction(r.PathValue("id"), r.PathValue("actionID"), input.Decision, input.Actor)
	if errors.Is(err, uxi.ErrNotFound) {
		writeError(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, publicSession(session))
}

func (s *Server) handleActionInvoke(w http.ResponseWriter, r *http.Request) {
	session, err := s.Engine.InvokeAction(r.Context(), r.PathValue("id"), r.PathValue("actionID"))
	if errors.Is(err, uxi.ErrNotFound) {
		writeError(w, http.StatusNotFound, err)
		return
	}
	if errors.Is(err, uxi.ErrMutationDisabled) {
		writeError(w, http.StatusForbidden, err)
		return
	}
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"status": "fail", "error": err.Error(), "session": publicSession(session)})
		return
	}
	writeJSON(w, http.StatusOK, publicSession(session))
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	events, err := s.Engine.Store.ListEvents(200)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	writeHTML(w, indexHTML)
}

func decodeJSON(r *http.Request, target any) error {
	if !strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		return errors.New("Content-Type must be application/json")
	}
	decoder := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("invalid JSON: request must contain exactly one object")
	}
	return nil
}

func writeHTML(w http.ResponseWriter, content string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(content))
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		http.Error(w, "response encoding failed", http.StatusInternalServerError)
	}
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]any{"status": "fail", "error": err.Error()})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); allowedLoopbackOrigin(origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Idempotency-Key")
			w.Header().Add("Vary", "Origin")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; connect-src 'self'")
		next.ServeHTTP(w, r)
	})
}

func allowedLoopbackOrigin(origin string) bool {
	if origin == "" {
		return false
	}
	parsed, err := url.Parse(origin)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil {
		return false
	}
	switch parsed.Hostname() {
	case "127.0.0.1", "::1", "localhost":
		return true
	default:
		return false
	}
}

// publicSession reuses the detached, redacted job projection for every HTTP
// session response. The underlying durable session is never modified.
func publicSession(session uxi.Session) uxi.Session {
	projected := publicMessageJob(messageJob{Result: &session})
	return *projected.Result
}
