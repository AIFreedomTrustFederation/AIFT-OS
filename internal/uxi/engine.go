package uxi

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Engine coordinates truthful conversation, repository inspection, and local inference.
type Engine struct {
	Store     *Store
	AIFTRoot  string
	Completer Completer
	Adapters  *AdapterRegistry
	// ContextTokens is the model's usable per-request context (0 = F3 default, 1024).
	ContextTokens int
	// Tokens counts tokens for budgeting (nil = conservative estimate, disclosed as such).
	Tokens TokenCounter

	locksMu      sync.Mutex
	sessionLocks map[string]*sync.Mutex
}

// NewEngine constructs a UXI engine over one local AIFT workspace.
func NewEngine(store *Store, root string, completer Completer) (*Engine, error) {
	if store == nil {
		return nil, errors.New("store is required")
	}
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("AIFT root is required")
	}
	adapters, err := NewDefaultAdapterRegistry(root)
	if err != nil {
		return nil, err
	}
	return &Engine{Store: store, AIFTRoot: root, Completer: completer, Adapters: adapters, sessionLocks: map[string]*sync.Mutex{}}, nil
}

// Repositories discovers current repositories from local filesystem evidence.
func (e *Engine) Repositories() ([]Repository, error) {
	return DiscoverRepositories(e.AIFTRoot)
}

// HandleMessage serializes one full exchange per session and persists both turns atomically.
func (e *Engine) HandleMessage(ctx context.Context, sessionID, content string) (Session, error) {
	return e.HandleMessageForJob(ctx, sessionID, content, "")
}

// HandleMessageForJob attaches a durable job identity to the committed exchange.
func (e *Engine) HandleMessageForJob(ctx context.Context, sessionID, content, jobID string) (Session, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return Session{}, errors.New("message content is required")
	}
	lock := e.sessionLock(sessionID)
	lock.Lock()
	defer lock.Unlock()

	session, err := e.Store.GetSession(sessionID)
	if err != nil {
		return Session{}, err
	}
	repos, err := e.Repositories()
	if err != nil {
		return Session{}, err
	}

	var answer string
	var evidence []Evidence
	metadata := map[string]any{"mode": "local-inference"}

	if query, ok := recallCommand(content); ok {
		result := recallSession(session.Turns, query)
		answer = result.answer()
		metadata["mode"] = "deterministic-memory-recall"
		metadata["memory_contract"] = "aift.memory.fibonacci.v1"
		metadata["memory_scanned_turns"] = result.scanned
		metadata["memory_omitted_turns"] = result.omitted
		metadata["memory_limited_turns"] = result.limited
		metadata["memory_source_turn_ids"] = result.sourceIDs()
	} else if target, ok := inspectCommand(content); ok {
		answer, evidence = inspectAnswer(target, repos)
		metadata["mode"] = "deterministic-inspection"
	} else if forgeCommand(content) {
		mission, forgeEvidence, forgeErr := InspectForgeMission(e.AIFTRoot)
		if forgeErr != nil {
			return Session{}, forgeErr
		}
		answer = forgeMissionAnswer(mission)
		evidence = forgeEvidence
		metadata["mode"] = "forge-inspection"
	} else {
		system := systemPrompt(repos)
		plan, planErr := AssembleContext(ctx, session.Turns, content, system, e.contextTokens(), e.Tokens)
		var contextErr *ContextError
		if errors.As(planErr, &contextErr) {
			// Impossible budget: say so plainly; the message is still stored in full.
			answer = "Aetherion did not send this to the model: " + contextErr.Message + ". Nothing was truncated; your message is saved in this session."
			metadata["mode"] = "degraded"
			metadata["inference_failure_kind"] = contextErr.Kind
			metadata["context_contract"] = contextContract
			metadata["context_tokens"] = e.contextTokens()
		} else if planErr != nil {
			return Session{}, planErr
		} else {
			for k, v := range plan.metadata() {
				metadata[k] = v
			}
			if e.Completer != nil {
				if budgeted, ok := e.Completer.(BudgetedCompleter); ok {
					answer, err = budgeted.CompleteBudgeted(ctx, plan.System, plan.Messages, plan.MaxTokens)
				} else {
					answer, err = e.Completer.Complete(ctx, plan.System, plan.Messages)
				}
			}
		}
		if planErr == nil && (e.Completer == nil || err != nil) {
			answer = degradedAnswer(repos, e.Completer == nil, err)
			metadata["mode"] = "degraded"
			if e.Completer == nil {
				metadata["inference_state"] = "not_configured"
			}
			if err != nil {
				metadata["inference_error"] = err.Error()
				metadata["inference_failure_kind"] = inferenceFailureKind(err)
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	if jobID != "" {
		metadata["async_job_id"] = jobID
	}
	now := time.Now().UTC()
	return e.Store.AppendExchange(sessionID,
		Turn{Role: "user", Content: content, CreatedAt: now},
		Turn{Role: "assistant", Content: answer, Evidence: evidence, Metadata: metadata, CreatedAt: now},
	)
}

func (e *Engine) contextTokens() int {
	if e.ContextTokens > 0 {
		return e.ContextTokens
	}
	return defaultContextTokens
}

func (e *Engine) sessionLock(sessionID string) *sync.Mutex {
	e.locksMu.Lock()
	defer e.locksMu.Unlock()
	lock := e.sessionLocks[sessionID]
	if lock == nil {
		lock = &sync.Mutex{}
		e.sessionLocks[sessionID] = lock
	}
	return lock
}

func forgeCommand(content string) bool {
	value := strings.ToLower(strings.TrimSpace(content))
	return value == "/forge" || value == "/forge mission" || value == "forge mission"
}

func forgeMissionAnswer(mission ForgeMission) string {
	switch mission.ObservationStatus {
	case "missing":
		return "No persisted Forge mission was observed. Forge may generate a default mission in memory, but MoBox UXI will not report that default as repository state."
	case "blocked":
		return "The persisted Forge mission is malformed and cannot be trusted until it is repaired."
	default:
		return fmt.Sprintf("Forge mission `%s` targets `%s`, is `%s`, carries `%s` risk, and has %d%% task-evidenced progress. Authority level: %d.", mission.Title, mission.TargetRepository, mission.State, mission.Risk, mission.ComputedProgress, mission.AuthorityLevel)
	}
}

func conversationMessages(turns []Turn, current string, limit int) []ChatMessage {
	start := 0
	if limit > 1 && len(turns) > limit-1 {
		start = len(turns) - (limit - 1)
	}
	messages := make([]ChatMessage, 0, len(turns)-start+1)
	for _, turn := range turns[start:] {
		if turn.Role != "user" && turn.Role != "assistant" {
			continue
		}
		if strings.TrimSpace(turn.Content) == "" {
			continue
		}
		messages = append(messages, ChatMessage{Role: turn.Role, Content: turn.Content})
	}
	return append(messages, ChatMessage{Role: "user", Content: current})
}

func inspectCommand(content string) (string, bool) {
	fields := strings.Fields(content)
	if len(fields) >= 1 && (fields[0] == "/inspect" || strings.EqualFold(fields[0], "inspect")) {
		if len(fields) == 1 {
			return "", true
		}
		return strings.Join(fields[1:], " "), true
	}
	return "", false
}

func inspectAnswer(target string, repos []Repository) (string, []Evidence) {
	if strings.TrimSpace(target) == "" {
		names := make([]string, 0, len(repos))
		for _, repo := range repos {
			names = append(names, repo.Name)
		}
		return fmt.Sprintf("I discovered %d Git repositories: %s. Use `/inspect <repository>` for an evidence-backed view.", len(repos), strings.Join(names, ", ")), nil
	}
	for _, repo := range repos {
		if strings.EqualFold(repo.Name, target) || strings.EqualFold(repo.ID, target) {
			capStatuses := map[string]int{}
			for _, capability := range repo.Capabilities {
				capStatuses[capability.Status]++
			}
			var statusParts []string
			for status, count := range capStatuses {
				statusParts = append(statusParts, fmt.Sprintf("%s=%d", status, count))
			}
			sort.Strings(statusParts)
			capSummary := "no capability manifest"
			if len(statusParts) > 0 {
				capSummary = strings.Join(statusParts, ", ")
			}
			return fmt.Sprintf("%s is classified as `%s` and currently reports `%s`. Languages: %s. Capabilities: %s. Path: %s", repo.Name, repo.Role, repo.Status, valueOr(repo.Languages, "not detected"), capSummary, filepath.Clean(repo.Path)), repo.Evidence
		}
	}
	return fmt.Sprintf("I could not find `%s` under the configured AIFT root. The available repositories are: %s.", target, repositoryNames(repos)), nil
}

func systemPrompt(repos []Repository) string {
	return "You are Aetherion inside MoBox UXI. Be truthful, local-first, concise, and evidence-aware. " +
		"Do not claim that an action ran unless an execution result proves it. Distinguish observed, inferred, planned, and blocked states. " +
		"The currently discovered repositories are: " + repositoryNames(repos) + ". " +
		"This first release is read-only. Recommend plans, but do not imply that files, deployments, money, identity, or external systems were changed."
}

func degradedAnswer(repos []Repository, notConfigured bool, inferenceErr error) string {
	message := fmt.Sprintf("MoBox UXI is operating in truthful read-only mode. I discovered %d repositories: %s.", len(repos), repositoryNames(repos))
	switch {
	case notConfigured:
		message += " No local model endpoint is configured, so I did not fabricate an AI response. Use `/inspect <repository>` and `/forge` for evidence-backed answers."
	case inferenceErr != nil:
		message += " Local inference failed (" + inferenceFailureKind(inferenceErr) + "); this does not prove the model is offline. No AI response was fabricated. Use `/inspect <repository>` while investigating the recorded inference error."
	}
	return message
}

func repositoryNames(repos []Repository) string {
	names := make([]string, 0, len(repos))
	for _, repo := range repos {
		names = append(names, repo.Name)
	}
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

func valueOr(values []string, fallback string) string {
	if len(values) == 0 {
		return fallback
	}
	return strings.Join(values, ", ")
}
