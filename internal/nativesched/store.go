package nativesched

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	StateVersion = 1
	// MaxActiveOccurrences bounds non-terminal work across all schedules. A
	// materialization that would exceed it fails closed instead of growing an
	// unbounded backlog.
	MaxActiveOccurrences = 256
)

var (
	ErrCorrupt     = errors.New("nativesched: corrupt store")
	ErrStoreBusy   = errors.New("nativesched: store busy")
	ErrNotFound    = errors.New("nativesched: not found")
	ErrConflict    = errors.New("nativesched: identity replay with different content")
	ErrDenied      = errors.New("nativesched: denied")
	ErrBacklogFull = errors.New("nativesched: active occurrence limit reached")
)

// Occurrence states. "accepted" is reached only through independent
// acceptance by a different principal, never by a handler's own exit status.
const (
	StateWaiting         = "waiting"
	StateQueued          = "queued"
	StateClaimed         = "claimed"
	StateExecuting       = "executing"
	StateEvidencePending = "evidence_pending"
	StateRetryWait       = "retry_wait"
	StateAccepted        = "accepted"
	StateFailed          = "failed"
	StateBlocked         = "blocked"
	StateCancelled       = "cancelled"
	StateDeadLetter      = "dead_letter"
	StateQuarantined     = "quarantined"
)

func terminal(state string) bool {
	switch state {
	case StateAccepted, StateFailed, StateBlocked, StateCancelled, StateDeadLetter, StateQuarantined:
		return true
	}
	return false
}

type Revision struct {
	Manifest     Manifest  `json:"manifest"`
	Digest       string    `json:"digest"`
	RegisteredAt time.Time `json:"registeredAt"`
	RegisteredBy string    `json:"registeredBy"`
}

// Schedule holds immutable revisions and the separately recorded activation.
// Registering a revision never enables it; enabling is its own authorized,
// journaled transition.
type Schedule struct {
	ID             string               `json:"id"`
	Revisions      map[string]*Revision `json:"revisions"`
	ActiveRevision int64                `json:"activeRevision"`
	Enabled        bool                 `json:"enabled"`
	ActivatedBy    string               `json:"activatedBy,omitempty"`
	ActivatedAt    time.Time            `json:"activatedAt,omitempty"`
	Anchor         time.Time            `json:"anchor,omitempty"`
	Cursor         time.Time            `json:"cursor,omitempty"`
	SkippedTotal   int                  `json:"skippedTotal"`
}

type MutationRecord struct {
	Operation  string    `json:"operation"`
	Target     string    `json:"target"`
	IntentAt   time.Time `json:"intentAt"`
	Allowed    bool      `json:"allowed"`
	Reason     string    `json:"reason,omitempty"`
	OutcomeAt  time.Time `json:"outcomeAt,omitempty"`
	Outcome    string    `json:"outcome,omitempty"` // committed|failed|"" (unknown)
	EffectHash string    `json:"effectHash,omitempty"`
}

type Attempt struct {
	N            int              `json:"n"`
	Holder       string           `json:"holder"`
	Node         string           `json:"node"`
	LeaseID      string           `json:"leaseId,omitempty"`
	LeaseScope   string           `json:"leaseScope"`
	Fencing      int64            `json:"fencing,omitempty"`
	LeaseExpires time.Time        `json:"leaseExpires,omitempty"`
	ClaimedAt    time.Time        `json:"claimedAt"`
	StartedAt    time.Time        `json:"startedAt,omitempty"`
	EndedAt      time.Time        `json:"endedAt,omitempty"`
	Status       string           `json:"status"`
	Error        string           `json:"error,omitempty"`
	Mutations    []MutationRecord `json:"mutations,omitempty"`
}

type Acceptance struct {
	Verifier     string    `json:"verifier"`
	Decision     string    `json:"decision"` // PASS|FAIL|BLOCKED
	ReceiptHash  string    `json:"receiptHash"`
	EvidenceHash string    `json:"evidenceHash,omitempty"`
	At           time.Time `json:"at"`
	Note         string    `json:"note,omitempty"`
}

type Occurrence struct {
	ID              string      `json:"id"`
	ScheduleID      string      `json:"scheduleId"`
	Revision        int64       `json:"revision"`
	Digest          string      `json:"digest"`
	TriggerKind     string      `json:"triggerKind"`
	TriggerIdentity string      `json:"triggerIdentity"`
	DueAt           time.Time   `json:"dueAt"`
	CreatedAt       time.Time   `json:"createdAt"`
	NotBefore       time.Time   `json:"notBefore,omitempty"`
	State           string      `json:"state"`
	Reason          string      `json:"reason,omitempty"`
	Attempts        []Attempt   `json:"attempts,omitempty"`
	Receipt         *Receipt    `json:"receipt,omitempty"`
	ReceiptHash     string      `json:"receiptHash,omitempty"`
	Acceptance      *Acceptance `json:"acceptance,omitempty"`
	UpdatedAt       time.Time   `json:"updatedAt"`
}

// JournalEntry is an append-only, hash-chained record of every transition.
type JournalEntry struct {
	Seq        int64     `json:"seq"`
	TS         time.Time `json:"ts"`
	Action     string    `json:"action"`
	ScheduleID string    `json:"scheduleId,omitempty"`
	Occurrence string    `json:"occurrence,omitempty"`
	Attempt    int       `json:"attempt,omitempty"`
	Fencing    int64     `json:"fencing,omitempty"`
	Result     string    `json:"result"`
	Detail     string    `json:"detail,omitempty"`
	PrevHash   string    `json:"prevHash"`
	Hash       string    `json:"hash"`
}

type State struct {
	Version     int                    `json:"version"`
	Schedules   map[string]*Schedule   `json:"schedules"`
	Occurrences map[string]*Occurrence `json:"occurrences"`
	Events      map[string]string      `json:"events"` // publisher|eventId -> content digest
	Manual      map[string]string      `json:"manual"` // principal|key -> occurrence id
	Journal     []JournalEntry         `json:"journal"`
	Seq         int64                  `json:"seq"`
	Chain       string                 `json:"chain"`
}

// Store is a durable single-node scheduling root: one JSON state file written
// with temp + fsync + rename + directory fsync under a cross-process lock, the
// same persistence discipline as Monolithic0de. It is not distributed
// consensus; multi-node authority stays with the resource's lease authority.
type Store struct {
	mu        sync.Mutex
	dir       string
	now       func() time.Time
	lockPath  string
	statePath string
}

func Open(dir string, now func() time.Time) (*Store, error) {
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("%w: state directory unavailable", ErrCorrupt)
	} else if info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0700); err != nil {
			return nil, fmt.Errorf("%w: cannot restrict directory permissions", ErrCorrupt)
		}
	}
	s := &Store{dir: dir, now: now, lockPath: filepath.Join(dir, "lock"), statePath: filepath.Join(dir, "state.json")}
	if _, err := os.Stat(s.statePath); errors.Is(err, os.ErrNotExist) {
		if err := s.mutate(func(*State) error { return nil }); err != nil {
			return nil, err
		}
	}
	if _, err := s.Read(); err != nil {
		return nil, err
	}
	return s, nil
}

func newState() *State {
	sum := sha256.Sum256([]byte("aift-native-scheduler-genesis"))
	return &State{
		Version:     StateVersion,
		Schedules:   map[string]*Schedule{},
		Occurrences: map[string]*Occurrence{},
		Events:      map[string]string{},
		Manual:      map[string]string{},
		Journal:     []JournalEntry{},
		Chain:       hex.EncodeToString(sum[:]),
	}
}

// Read returns a snapshot of the authoritative state. Corrupt state fails
// closed: the scheduler refuses to materialize or dispatch from it.
func (s *Store) Read() (*State, error) {
	data, err := os.ReadFile(s.statePath)
	if errors.Is(err, os.ErrNotExist) {
		return newState(), nil
	}
	if err != nil {
		return nil, err
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if st.Version != StateVersion || st.Schedules == nil || st.Occurrences == nil || st.Events == nil || st.Manual == nil {
		return nil, ErrCorrupt
	}
	if st.Journal == nil {
		st.Journal = []JournalEntry{}
	}
	return &st, nil
}

func (s *Store) write(st *State) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp-%d", s.statePath, time.Now().UnixNano())
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, s.statePath); err != nil {
		os.Remove(tmp)
		return err
	}
	if d, err := os.Open(s.dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func (s *Store) lock() error {
	deadline := time.Now().Add(2 * time.Second)
	for {
		f, err := os.OpenFile(s.lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d %d\n", os.Getpid(), time.Now().UnixNano())
			_ = f.Close()
			return nil
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		if info, err := os.Stat(s.lockPath); err == nil && time.Since(info.ModTime()) > 30*time.Second {
			_ = os.Remove(s.lockPath)
			continue
		}
		if time.Now().After(deadline) {
			return ErrStoreBusy
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// mutate reloads the authoritative state under the lock, applies fn and
// persists atomically. If fn returns an error nothing is written, so an
// occurrence and its cursor advance commit together or not at all.
func (s *Store) mutate(fn func(*State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.lock(); err != nil {
		return err
	}
	defer os.Remove(s.lockPath)
	st, err := s.Read()
	if err != nil {
		return err
	}
	if err := fn(st); err != nil {
		return err
	}
	st.Version = StateVersion
	return s.write(st)
}

func journalHash(e JournalEntry) string {
	e.Hash = ""
	raw, _ := json.Marshal(e)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (s *Store) journal(st *State, e JournalEntry) JournalEntry {
	st.Seq++
	e.Seq = st.Seq
	if e.TS.IsZero() {
		e.TS = s.now().UTC()
	}
	e.PrevHash = st.Chain
	e.Hash = journalHash(e)
	st.Chain = e.Hash
	st.Journal = append(st.Journal, e)
	return e
}

// VerifyJournal recomputes the hash chain end to end.
func (s *Store) VerifyJournal() error {
	st, err := s.Read()
	if err != nil {
		return err
	}
	prev := newState().Chain
	for i, e := range st.Journal {
		if e.PrevHash != prev || journalHash(e) != e.Hash || e.Seq != int64(i+1) {
			return fmt.Errorf("%w: journal chain broken at seq %d", ErrCorrupt, e.Seq)
		}
		prev = e.Hash
	}
	if prev != st.Chain {
		return fmt.Errorf("%w: journal head mismatch", ErrCorrupt)
	}
	return nil
}

func activeCount(st *State) int {
	n := 0
	for _, o := range st.Occurrences {
		if !terminal(o.State) {
			n++
		}
	}
	return n
}

func revKey(r int64) string { return fmt.Sprintf("%d", r) }
