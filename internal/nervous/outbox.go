package nervous

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Outbox is a durable producer-side queue in front of the Nervous Store. It
// keeps an event ID stable across crashes, deduplicates retries and makes
// publish failures observable. The publisher must be idempotent by event ID;
// the Nervous Store is, and redriving after a crash that occurred between a
// successful publish and the outbox rewrite is safe.
type Outbox struct {
	dir         string
	path        string
	maxAttempts int
	mu          sync.Mutex
}

var (
	ErrOutboxDuplicate = fmt.Errorf("nervous: outbox event already enqueued")
	ErrOutboxConflict  = fmt.Errorf("nervous: outbox event ID conflicts with a different event")
)

type outboxRecord struct {
	Event         Envelope  `json:"event"`
	State         string    `json:"state"` // pending | published | dead
	Attempts      int       `json:"attempts"`
	NextAttemptAt time.Time `json:"next_attempt_at,omitempty"`
	LastError     string    `json:"last_error,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type OutboxStats struct {
	Pending   int `json:"pending"`
	Published int `json:"published"`
	Dead      int `json:"dead"`
}

type DrainResult struct {
	Published int    `json:"published"`
	Retries   int    `json:"retries"`
	Dead      int    `json:"dead"`
	Error     string `json:"error,omitempty"`
}

// OpenOutbox opens or creates a durable outbox. Records are JSONL; each state
// transition appends a new record and the latest record per event ID wins.
func OpenOutbox(dir string, maxAttempts int) (*Outbox, error) {
	if maxAttempts < 1 {
		maxAttempts = DefaultMaxAttempts
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return &Outbox{dir: dir, path: filepath.Join(dir, "outbox.jsonl"), maxAttempts: maxAttempts}, nil
}

func (o *Outbox) Enqueue(e Envelope, now time.Time) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	records, err := o.load()
	if err != nil {
		return err
	}
	if e.SourceSeq == 0 {
		e.SourceSeq = nextOutboxSequence(records, e.Source)
	}
	if err := validateEnvelope(e, now); err != nil {
		return err
	}
	for _, r := range records {
		if r.Event.ID != e.ID {
			continue
		}
		if sameEnvelopeContent(&r.Event, &e) {
			return nil // idempotent retry of the same enqueue
		}
		return ErrOutboxConflict
	}
	record := outboxRecord{Event: e, State: "pending", UpdatedAt: now.UTC()}
	return o.append(record)
}

func (o *Outbox) Drain(publish func(Envelope) error, now time.Time) (DrainResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	records, err := o.load()
	if err != nil {
		return DrainResult{}, err
	}
	var result DrainResult
	for i := range records {
		r := &records[i]
		if r.State != "pending" {
			continue
		}
		if !r.NextAttemptAt.IsZero() && r.NextAttemptAt.After(now) {
			// Preserve per-source order: do not publish later events past an
			// event that is not yet due.
			break
		}
		if err := publish(r.Event); err != nil {
			r.Attempts++
			r.LastError = err.Error()
			r.UpdatedAt = now.UTC()
			if r.Attempts >= o.maxAttempts {
				r.State = "dead"
				result.Dead++
			} else {
				r.NextAttemptAt = now.Add(backoff(r.Attempts))
				result.Retries++
			}
			if err := o.write(records); err != nil {
				return result, err
			}
			result.Error = err.Error()
			return result, nil // preserve per-source order; retry later
		}
		r.State = "published"
		r.Attempts = 0
		r.NextAttemptAt = time.Time{}
		r.LastError = ""
		r.UpdatedAt = now.UTC()
		result.Published++
	}
	if err := o.write(records); err != nil {
		return result, err
	}
	return result, nil
}

func nextOutboxSequence(records []outboxRecord, source string) uint64 {
	var max uint64
	for _, r := range records {
		if r.Event.Source == source && r.Event.SourceSeq > max {
			max = r.Event.SourceSeq
		}
	}
	return max + 1
}

func sameEnvelopeContent(a, b *Envelope) bool {
	aa := *a
	bb := *b
	aa.SourceSeq = 0
	bb.SourceSeq = 0
	return sameEnvelope(&aa, &bb)
}

func backoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	if attempts > 12 {
		attempts = 12
	}
	return time.Duration(1<<uint(attempts)) * time.Second
}

func (o *Outbox) append(record outboxRecord) error {
	f, err := os.OpenFile(o.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	line, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		return err
	}
	return f.Sync()
}

func (o *Outbox) write(records []outboxRecord) error {
	tmp, err := os.CreateTemp(o.dir, ".outbox-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	enc := json.NewEncoder(tmp)
	for _, r := range records {
		if err := enc.Encode(r); err != nil {
			tmp.Close()
			return err
		}
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, o.path); err != nil {
		return err
	}
	return syncDir(o.dir)
}

func (o *Outbox) load() ([]outboxRecord, error) {
	data, err := os.ReadFile(o.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	byID := make(map[string]int)
	records := make([]outboxRecord, 0, 16)
	for _, line := range splitJSONLines(string(data)) {
		var r outboxRecord
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return nil, fmt.Errorf("nervous: corrupt outbox record: %w", err)
		}
		if r.Event.ID == "" {
			return nil, fmt.Errorf("nervous: outbox record without event ID")
		}
		if idx, exists := byID[r.Event.ID]; exists {
			if !sameEnvelope(&records[idx].Event, &r.Event) {
				return nil, ErrOutboxConflict
			}
			records[idx] = r
			continue
		}
		byID[r.Event.ID] = len(records)
		records = append(records, r)
	}
	return records, nil
}

func (o *Outbox) Stats() (OutboxStats, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	records, err := o.load()
	if err != nil {
		return OutboxStats{}, err
	}
	var stats OutboxStats
	for _, r := range records {
		switch r.State {
		case "published":
			stats.Published++
		case "dead":
			stats.Dead++
		default:
			stats.Pending++
		}
	}
	return stats, nil
}

func splitJSONLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			if i > start {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
