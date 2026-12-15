// Package modulectl implements the native AIFT module lifecycle controller.
//
// The controller is single-owner: an exclusive flock guards every state
// transition. Read-only inspection uses a shared lock and never writes state.
// Mutations require an explicit ULP-001/authorization adapter; a nil adapter
// denies all mutations. State is versioned, validated and written atomically.
package modulectl

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
)

const Schema = "aift.module.lifecycle.v1"

// Spec is a validated module definition. Module manifests are converted to
// this form by the integration adapters; the controller itself does not
// guess release authenticity or grant execution authority.
type Spec struct {
	Schema   string            `json:"schema"`
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Version  string            `json:"version"`
	Manifest string            `json:"manifest,omitempty"`
	Binary   string            `json:"binary,omitempty"`
	Start    string            `json:"start,omitempty"`
	Stop     string            `json:"stop,omitempty"`
	Health   string            `json:"health,omitempty"`
	StateDir string            `json:"state_dir,omitempty"`
	Config   map[string]string `json:"config,omitempty"`
	Requires map[string]string `json:"requires,omitempty"`
	Digest   string            `json:"digest,omitempty"`
}

type State struct {
	Schema                string    `json:"schema"`
	ModuleID              string    `json:"module_id"`
	Version               string    `json:"version"`
	Revision              int64     `json:"revision"`
	Phase                 string    `json:"phase"`
	Digest                string    `json:"digest,omitempty"`
	Binary                string    `json:"binary,omitempty"`
	StateDir              string    `json:"state_dir"`
	ConfigPath            string    `json:"config_path"`
	PID                   int       `json:"pid,omitempty"`
	PreviousVersion       string    `json:"previous_version,omitempty"`
	Backup                string    `json:"backup,omitempty"`
	LastOperation         string    `json:"last_operation,omitempty"`
	LastOperationRevision int64     `json:"last_operation_revision,omitempty"`
	UpdatedAt             time.Time `json:"updated_at"`
	LastError             string    `json:"last_error,omitempty"`
	TransactionID         string    `json:"transaction_id,omitempty"`
	GrantID               string    `json:"grant_id,omitempty"`
}

type Mutation struct {
	ModuleID       string
	Operation      string
	Revision       string
	TargetRevision string
	Fencing        int64
}

// Authorizer is the mandatory ULP-001/authorization boundary. A nil adapter
// denies every mutation; a lifecycle flock alone is not authorization.
type Authorizer interface {
	Authorize(Mutation) error
}

type StaticAuthorizer func(Mutation) error

func (f StaticAuthorizer) Authorize(m Mutation) error {
	if f == nil {
		return ErrUnauthorized
	}
	return f(m)
}

var (
	ErrUnauthorized          = errors.New("modulectl: unauthorized mutation")
	ErrInvalidTransition     = errors.New("modulectl: invalid lifecycle transition")
	ErrCorruptState          = errors.New("modulectl: corrupt lifecycle state")
	ErrUnsupportedSchema     = errors.New("modulectl: unsupported lifecycle schema")
	ErrNotInstalled          = errors.New("modulectl: module is not installed")
	ErrRemoved               = errors.New("modulectl: module is removed")
	ErrTransactionInProgress = errors.New("modulectl: transaction already in progress")
)

var (
	idPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	keyPattern    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

type Manager struct {
	Root           string
	ID             string
	Spec           Spec
	SpecPath       string
	StatePath      string
	ModuleDir      string
	Authorizer     Authorizer
	EventOutbox    *nervous.Outbox
	EventPublisher func(nervous.Envelope) error
	process        *exec.Cmd
}

func New(spec Spec, root string, authorizer Authorizer) (*Manager, error) {
	if spec.Schema == "" {
		spec.Schema = Schema
	}
	if err := validateSpec(spec); err != nil {
		return nil, err
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve module root: %w", err)
	}
	absRoot = filepath.Clean(absRoot)
	if absRoot == "." || absRoot == string(filepath.Separator) {
		return nil, fmt.Errorf("module root must be a dedicated directory")
	}
	if ta, ok := authorizer.(*TransactionAuthorizer); ok {
		if ta == nil {
			return nil, fmt.Errorf("%w: nil transaction authorizer", ErrUnauthorized)
		}
		bound := *ta
		bound.Root = absRoot
		authorizer = &bound
	}
	m := &Manager{
		Root:       absRoot,
		ID:         spec.ID,
		Spec:       spec,
		ModuleDir:  filepath.Join(absRoot, spec.ID),
		SpecPath:   filepath.Join(absRoot, spec.ID, "spec.json"),
		StatePath:  filepath.Join(absRoot, spec.ID, "state.json"),
		Authorizer: authorizer,
	}
	if err := rejectSymlink(m.ModuleDir); err != nil {
		return nil, err
	}
	return m, nil
}

func validateSpec(spec Spec) error {
	if spec.Schema != Schema {
		return fmt.Errorf("%w: got %q want %q", ErrUnsupportedSchema, spec.Schema, Schema)
	}
	if !idPattern.MatchString(spec.ID) || spec.ID == "." || spec.ID == ".." {
		return fmt.Errorf("invalid module id %q", spec.ID)
	}
	if strings.TrimSpace(spec.Version) == "" || len(spec.Version) > 128 {
		return fmt.Errorf("invalid module version %q", spec.Version)
	}
	if strings.ContainsAny(spec.Version, " \t\r\n\x00") {
		return fmt.Errorf("module version contains whitespace or NUL")
	}
	if spec.Digest != "" && !digestPattern.MatchString(spec.Digest) {
		return fmt.Errorf("invalid artifact digest %q", spec.Digest)
	}
	for id, version := range spec.Requires {
		if !idPattern.MatchString(id) || id == spec.ID {
			return fmt.Errorf("invalid dependency id %q", id)
		}
		if strings.TrimSpace(version) == "" || strings.ContainsAny(version, " \t\r\n\x00") {
			return fmt.Errorf("invalid dependency version for %s", id)
		}
	}
	for key, value := range spec.Config {
		if !keyPattern.MatchString(key) || len(value) > 4096 || strings.ContainsRune(value, 0) {
			return fmt.Errorf("invalid configuration entry %q", key)
		}
	}
	for name, command := range map[string]string{"start": spec.Start, "stop": spec.Stop, "health": spec.Health} {
		if len(command) > 8192 || strings.ContainsRune(command, 0) {
			return fmt.Errorf("invalid %s command", name)
		}
	}
	if spec.StateDir != "" && !filepath.IsAbs(spec.StateDir) {
		return fmt.Errorf("state_dir must be absolute")
	}
	return nil
}

func rejectSymlink(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlinked module path: %s", path)
	}
	return nil
}

func (m *Manager) lockPath() string {
	return filepath.Join(m.Root, ".lifecycle.lock")
}

func (m *Manager) lock(exclusive bool) (*os.File, error) {
	if err := os.MkdirAll(m.Root, 0750); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(m.lockPath(), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func unlock(f *os.File) {
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}

func (m *Manager) readState() (State, error) {
	data, err := os.ReadFile(m.StatePath)
	if err != nil {
		if os.IsNotExist(err) {
			return State{Schema: Schema, ModuleID: m.ID}, nil
		}
		return State{}, err
	}
	if len(data) > 1<<20 {
		return State{}, fmt.Errorf("%w: state too large", ErrCorruptState)
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return State{}, fmt.Errorf("%w: %v", ErrCorruptState, err)
	}
	if st.Schema != "" && st.Schema != Schema {
		return State{}, fmt.Errorf("%w: %q", ErrUnsupportedSchema, st.Schema)
	}
	if st.ModuleID != m.ID {
		return State{}, fmt.Errorf("%w: module identity mismatch", ErrCorruptState)
	}
	if st.Revision < 0 {
		return State{}, fmt.Errorf("%w: negative revision", ErrCorruptState)
	}
	return st, nil
}

func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func writeState(path string, st State) error {
	st.Schema = Schema
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".state-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	return syncDir(dir)
}

// Inspect is read-only: it takes a shared lock and never writes state.
func (m *Manager) Inspect() (*State, error) {
	if _, err := os.Stat(m.Root); err != nil {
		if os.IsNotExist(err) {
			return &State{Schema: Schema, ModuleID: m.ID}, nil
		}
		return nil, err
	}
	f, err := m.lock(false)
	if err != nil {
		return nil, err
	}
	defer unlock(f)
	st, err := m.readState()
	if err != nil {
		return nil, err
	}
	return &st, nil
}

func (m *Manager) authorize(operation string, st *State) error {
	return m.authorizeTarget(operation, "", st)
}

func (m *Manager) authorizeTarget(operation, target string, st *State) error {
	if m.Authorizer == nil {
		return fmt.Errorf("%w: no lifecycle authorizer configured", ErrUnauthorized)
	}
	revision := st.Digest
	if revision == "" {
		if st.Revision == 0 {
			revision = m.Spec.Digest
			if revision == "" {
				revision = m.Spec.Version
			}
		} else {
			revision = strconv.FormatInt(st.Revision, 10)
		}
	}
	if err := m.Authorizer.Authorize(Mutation{
		ModuleID:       m.ID,
		Operation:      operation,
		Revision:       revision,
		TargetRevision: target,
	}); err != nil {
		if eerr := m.emitDeny(operation, target, st, err); eerr != nil {
			return fmt.Errorf("%w; denial event failed: %w", err, eerr)
		}
		return err
	}
	return nil
}

func (m *Manager) withStateTarget(operation, target string, idempotent bool, fn func(*State) error) (*State, error) {
	if strings.TrimSpace(operation) == "" {
		return nil, fmt.Errorf("operation is required")
	}
	f, err := m.lock(true)
	if err != nil {
		return nil, err
	}
	defer unlock(f)
	st, err := m.readState()
	if err != nil {
		return nil, err
	}
	if err := m.authorizeTarget(operation, target, &st); err != nil {
		return nil, err
	}
	if idempotent && st.LastOperation == operation && st.LastOperationRevision == st.Revision {
		return &st, nil
	}
	before := st
	if err := fn(&st); err != nil {
		_ = writeState(m.StatePath, st)
		return nil, err
	}
	if err := m.emitCommit(operation, &before, &st); err != nil {
		return nil, err
	}
	st.LastOperation = operation
	st.LastOperationRevision = st.Revision
	st.UpdatedAt = time.Now().UTC().Truncate(time.Second)
	if err := writeState(m.StatePath, st); err != nil {
		return nil, err
	}
	return &st, nil
}

func (m *Manager) withState(operation string, idempotent bool, fn func(*State) error) (*State, error) {
	if strings.TrimSpace(operation) == "" {
		return nil, fmt.Errorf("operation is required")
	}
	f, err := m.lock(true)
	if err != nil {
		return nil, err
	}
	defer unlock(f)
	st, err := m.readState()
	if err != nil {
		return nil, err
	}
	if err := m.authorizeTarget(operation, "", &st); err != nil {
		return nil, err
	}
	if idempotent && st.LastOperation == operation && st.LastOperationRevision == st.Revision {
		return &st, nil
	}
	before := st
	if err := fn(&st); err != nil {
		// Persist intentional failure states (for example a failed health
		// check) while leaving the revision unchanged. Invalid transitions
		// do not mutate the phase before returning, so this cannot create a
		// false healthy state.
		_ = writeState(m.StatePath, st)
		return nil, err
	}
	if err := m.emitCommit(operation, &before, &st); err != nil {
		return nil, err
	}
	st.LastOperation = operation
	st.LastOperationRevision = st.Revision
	st.UpdatedAt = time.Now().UTC().Truncate(time.Second)
	if err := writeState(m.StatePath, st); err != nil {
		return nil, err
	}
	return &st, nil
}

// Apply runs a state transition under the exclusive writer lock and an
// explicit authorization check. It does not infer authorization from the
// lifecycle lock.
func (m *Manager) Apply(operation string, fn func(*State) error) (*State, error) {
	return m.withState(operation, false, fn)
}

// ApplyOnce deduplicates by operation and the state revision it produced.
func (m *Manager) ApplyOnce(operation string, fn func(*State) error) (*State, error) {
	return m.withState(operation, true, fn)
}

// Transition enforces the explicit state graph. Staying in the current phase
// is idempotent; all other moves must be declared.
func (s *State) Transition(to, operation string) error {
	if s.Phase == to {
		return nil
	}
	allowed := transitions[s.Phase]
	if !allowed[to] {
		return fmt.Errorf("%w: %s -> %s (%s)", ErrInvalidTransition, s.Phase, to, operation)
	}
	s.Phase = to
	return nil
}

var transitions = map[string]map[string]bool{
	"":            {"installed": true},
	"installed":   {"configured": true, "failed": true, "recovering": true, "stopped": true},
	"configured":  {"initialized": true, "failed": true, "recovering": true, "stopped": true},
	"initialized": {"starting": true, "stopped": true, "failed": true, "recovering": true},
	"starting":    {"running": true, "failed": true, "stopping": true},
	"running":     {"stopping": true, "degraded": true, "failed": true, "recovering": true},
	"stopping":    {"stopped": true, "failed": true},
	"stopped":     {"starting": true, "failed": true, "recovering": true, "removed": true},
	"degraded":    {"running": true, "stopping": true, "failed": true},
	"recovering":  {"running": true, "stopped": true, "failed": true, "installed": true, "initialized": true},
	"failed":      {"recovering": true, "stopped": true},
	"removed":     {},
}
