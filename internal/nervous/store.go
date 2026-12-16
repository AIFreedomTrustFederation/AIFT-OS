package nervous

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

type nodeFile struct {
	Schema string `json:"schema"`
	Nodes  []Node `json:"nodes"`
}

type subscriptionFile struct {
	Schema        string         `json:"schema"`
	Subscriptions []Subscription `json:"subscriptions"`
}

type checkpointFile struct {
	Schema      string       `json:"schema"`
	Checkpoints []Checkpoint `json:"checkpoints"`
}

type attestationFile struct {
	Schema       string        `json:"schema"`
	Attestations []Attestation `json:"attestations"`
}

// Store is an in-memory view over append-only JSONL logs plus small atomic
// JSON sidecars. Reopening rebuilds the view from the logs, so a process stop
// never loses acknowledged delivery state. Exclusive advisory locking is held
// for the store lifetime; a second opener fails with ErrStoreLocked.
type Store struct {
	dir string

	mu sync.Mutex

	lockFile *os.File
	lockPath string
	closed   bool

	nodes               map[string]*Node
	subscriptions       map[string]*Subscription
	events              map[string]*Envelope
	order               []string
	deliveries          map[deliveryKey]*Delivery
	seq                 map[string]uint64
	checkpoints         map[string]*Checkpoint
	pending             map[string]int
	blocked             map[string]int
	signalPolicy        SignalPolicy
	trustPolicy         TrustPolicy
	attestations        map[string]*Attestation
	attestationsByEvent map[string][]string

	maxPendingDefault  int
	maxAttemptsDefault int

	// Test hooks: nil in production. They make persistence failures observable
	// without weakening production write paths.
	appendHook func(name string) error
	writeHook  func(path string) error

	// attestationSignHook is a test-only seam that fills a missing key pair
	// and signature. Production leaves it nil, which forces proof fields.
	attestationSignHook func(AttestationInput) (AttestationInput, error)
}

// Open loads or creates the nervous store at dir. The store takes an exclusive
// advisory lock; opening the same directory from a second process returns
// ErrStoreLocked instead of interleaving writes.
func Open(dir string) (*Store, error) {
	if dir == "" {
		return nil, fmt.Errorf("nervous: empty store directory")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	lock, err := acquireLock(dir)
	if err != nil {
		return nil, err
	}
	s := &Store{
		dir:                 dir,
		lockFile:            lock,
		lockPath:            filepath.Join(dir, "store.lock"),
		nodes:               map[string]*Node{},
		subscriptions:       map[string]*Subscription{},
		events:              map[string]*Envelope{},
		deliveries:          map[deliveryKey]*Delivery{},
		seq:                 map[string]uint64{},
		checkpoints:         map[string]*Checkpoint{},
		pending:             map[string]int{},
		blocked:             map[string]int{},
		signalPolicy:        DefaultSignalPolicy(),
		attestations:        map[string]*Attestation{},
		attestationsByEvent: map[string][]string{},
		maxPendingDefault:   DefaultMaxPending,
		maxAttemptsDefault:  DefaultMaxAttempts,
	}
	if err := s.load(); err != nil {
		_ = s.Close()
		return nil, err
	}
	if err := s.loadSignalPolicy(); err != nil {
		_ = s.Close()
		return nil, err
	}
	if err := s.loadTrustPolicy(); err != nil {
		_ = s.Close()
		return nil, err
	}
	if err := s.loadEvidence(); err != nil {
		_ = s.Close()
		return nil, err
	}
	s.reconcileUnverifiedHighRisk()
	return s, nil
}

// Close releases the exclusive store lock. It is idempotent.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.lockFile != nil {
		return unlockStoreFile(s.lockFile, s.lockPath)
	}
	return nil
}

func (s *Store) path(name string) string {
	return filepath.Join(s.dir, name)
}

func (s *Store) load() error {
	var nf nodeFile
	if data, err := os.ReadFile(s.path("nodes.json")); err == nil {
		if err := json.Unmarshal(data, &nf); err != nil {
			return fmt.Errorf("nervous: parse nodes.json: %w", err)
		}
		for i := range nf.Nodes {
			n := nf.Nodes[i]
			s.nodes[n.ID] = &n
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	var sf subscriptionFile
	if data, err := os.ReadFile(s.path("subscriptions.json")); err == nil {
		if err := json.Unmarshal(data, &sf); err != nil {
			return fmt.Errorf("nervous: parse subscriptions.json: %w", err)
		}
		for i := range sf.Subscriptions {
			sub := sf.Subscriptions[i]
			s.subscriptions[sub.ID] = &sub
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	if err := s.replayLog("events.jsonl", func(raw []byte) error {
		var e Envelope
		if err := json.Unmarshal(raw, &e); err != nil {
			return fmt.Errorf("nervous: parse events.jsonl: %w", err)
		}
		if e.Visibility == "" {
			e.Visibility = VisibilityPrivate
		}
		if _, exists := s.events[e.ID]; exists {
			return fmt.Errorf("nervous: duplicate event id %q in log", e.ID)
		}
		s.events[e.ID] = &e
		s.order = append(s.order, e.ID)
		if e.SourceSeq > s.seq[e.Source] {
			s.seq[e.Source] = e.SourceSeq
		}
		return nil
	}); err != nil {
		return err
	}

	if err := s.replayLog("deliveries.jsonl", func(raw []byte) error {
		var d Delivery
		if err := json.Unmarshal(raw, &d); err != nil {
			return fmt.Errorf("nervous: parse deliveries.jsonl: %w", err)
		}
		key := deliveryKey{subscriber: d.Subscriber, eventID: d.EventID}
		s.deliveries[key] = &d
		return nil
	}); err != nil {
		return err
	}

	if err := s.replayLog("attestations.jsonl", func(raw []byte) error {
		var a Attestation
		if err := json.Unmarshal(raw, &a); err != nil {
			return fmt.Errorf("nervous: parse attestations.jsonl: %w", err)
		}
		if _, exists := s.attestations[a.ID]; exists {
			return fmt.Errorf("nervous: duplicate attestation id %q in log", a.ID)
		}
		s.attestations[a.ID] = &a
		return nil
	}); err != nil {
		return err
	}

	for _, a := range s.attestations {
		s.attestationsByEvent[a.EventID] = append(s.attestationsByEvent[a.EventID], a.ID)
	}
	// Checkpoints are derived from the authoritative delivery log so a lost or
	// stale checkpoint sidecar cannot resurrect acked work or hide progress.
	for subscriber := range s.subscriptions {
		ck := &Checkpoint{Subscriber: subscriber}
		for _, id := range s.order {
			d, exists := s.deliveries[deliveryKey{subscriber: subscriber, eventID: id}]
			if exists && d.State == stateAcked {
				ck.LastAckedEventID = id
				ck.AckedCount++
			}
		}
		if ck.AckedCount > 0 {
			s.checkpoints[subscriber] = ck
		}
	}
	// Ingest is a single append, so deliveries are synthesized from the
	// event's captured routing targets unless a transition log exists.
	for _, id := range s.order {
		e := s.events[id]
		for _, subscriber := range e.Subscribers {
			if _, exists := s.subscriptions[subscriber]; !exists {
				continue
			}
			key := deliveryKey{subscriber: subscriber, eventID: e.ID}
			if _, exists := s.deliveries[key]; exists {
				continue
			}
			s.deliveries[key] = &Delivery{
				Subscriber: subscriber,
				EventID:    e.ID,
				State:      statePending,
				UpdatedAt:  e.ReceivedAt,
			}
		}
	}
	s.rebuildPending()
	return nil
}

func (s *Store) rebuildPending() {
	for key, d := range s.deliveries {
		if d.State == statePending {
			s.pending[key.subscriber]++
		}
	}
}

func (s *Store) replayLog(name string, fn func([]byte) error) error {
	f, err := os.Open(s.path(name))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), MaxEnvelopeBytes*4)
	line := 0
	for scanner.Scan() {
		line++
		raw := scanner.Bytes()
		if len(raw) == 0 {
			continue
		}
		if err := fn(raw); err != nil {
			return fmt.Errorf("%s line %d: %w", name, line, err)
		}
	}
	return scanner.Err()
}

func (s *Store) appendLine(name string, value any) error {
	if s.appendHook != nil {
		if err := s.appendHook(name); err != nil {
			return err
		}
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.path(name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Chmod(0600); err != nil {
		return err
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		return err
	}
	return f.Sync()
}

func (s *Store) writeJSON(path string, value any) error {
	if s.writeHook != nil {
		if err := s.writeHook(path); err != nil {
			return err
		}
	}
	return writeJSONAtomic(path, value)
}

func writeJSONAtomic(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if dir, err := os.Open(filepath.Dir(path)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

// commitNodes mutates a cloned node map, writes it atomically, and only then
// swaps it into the live view. A failed write leaves memory and disk consistent
// (both unchanged) instead of applying a revocation or registration that did
// not persist.
func (s *Store) commitNodes(mutate func(map[string]*Node)) error {
	clone := make(map[string]*Node, len(s.nodes))
	for id, n := range s.nodes {
		c := *n
		clone[id] = &c
	}
	mutate(clone)
	nodes := make([]Node, 0, len(clone))
	for _, n := range clone {
		nodes = append(nodes, *n)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	if err := s.writeJSON(s.path("nodes.json"), nodeFile{Schema: Schema, Nodes: nodes}); err != nil {
		return err
	}
	s.nodes = clone
	return nil
}

// commitSubscriptions mirrors commitNodes for subscriptions, including scope
// allowlists.
func (s *Store) commitSubscriptions(mutate func(map[string]*Subscription)) error {
	clone := make(map[string]*Subscription, len(s.subscriptions))
	for id, sub := range s.subscriptions {
		c := *sub
		c.Topics = append([]string(nil), sub.Topics...)
		c.Visibilities = append([]Visibility(nil), sub.Visibilities...)
		clone[id] = &c
	}
	mutate(clone)
	subs := make([]Subscription, 0, len(clone))
	for _, sub := range clone {
		subs = append(subs, *sub)
	}
	sort.Slice(subs, func(i, j int) bool { return subs[i].ID < subs[j].ID })
	if err := s.writeJSON(s.path("subscriptions.json"), subscriptionFile{Schema: Schema, Subscriptions: subs}); err != nil {
		return err
	}
	s.subscriptions = clone
	return nil
}

func (s *Store) saveCheckpoints() error {
	cks := make([]Checkpoint, 0, len(s.checkpoints))
	for _, c := range s.checkpoints {
		cks = append(cks, *c)
	}
	sort.Slice(cks, func(i, j int) bool { return cks[i].Subscriber < cks[j].Subscriber })
	return s.writeJSON(s.path("checkpoints.json"), checkpointFile{Schema: Schema, Checkpoints: cks})
}

// Node returns one registered node by id.
func (s *Store) Node(id string) (Node, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, exists := s.nodes[id]
	if !exists {
		return Node{}, false
	}
	return *n, true
}
