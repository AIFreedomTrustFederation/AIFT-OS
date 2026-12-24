package monolithic0de

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func witnessPath(s *Store) string {
	return filepath.Join(s.dir, "temporal-witness.json")
}

func backupFiles(t *testing.T, paths ...string) map[string][]byte {
	t.Helper()
	out := make(map[string][]byte, len(paths))
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("backup %s: %v", p, err)
		}
		out[p] = b
	}
	return out
}

func restoreFiles(t *testing.T, backups map[string][]byte) {
	t.Helper()
	for p, b := range backups {
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatalf("restore %s: %v", p, err)
		}
	}
}

func readStateFile(t *testing.T, path string) *State {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatalf("unmarshal state: %v", err)
	}
	return &st
}

func TestTemporalWitnessAdvancesAndRestarts(t *testing.T) {
	s, clock := newStore(t)
	acquire(t, s, "validator:alice", "repo:astra", "rev-1", "req-1")
	w, err := readWitness(witnessPath(s))
	if err != nil {
		t.Fatalf("read witness: %v", err)
	}
	if w.MaxSeenAt.IsZero() || w.Seq == 0 || w.StateHash == "" {
		t.Fatalf("witness not populated: %+v", w)
	}
	// Restart and use the new handle.
	s2, err := Open(s.dir, clock.Now)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	acquire(t, s2, "validator:bob", "repo:beta", "rev-1", "req-2")
	w2, err := readWitness(witnessPath(s2))
	if err != nil {
		t.Fatalf("read witness after restart: %v", err)
	}
	if w2.StateHash != stateHash(readStateFile(t, s2.statePath)) {
		t.Fatalf("witness state hash does not match committed state")
	}
	if w2.Epoch < w.Epoch || w2.MaxSeenAt.Before(w.MaxSeenAt) {
		t.Fatalf("witness did not advance: %+v -> %+v", w, w2)
	}
}

func TestTemporalWitnessDetectsStateAnchorRollback(t *testing.T) {
	s, clock := newStore(t)
	acquire(t, s, "validator:alice", "repo:astra", "rev-1", "req-1")
	backups := backupFiles(t, s.statePath, s.anchorPath)

	clock.Advance(time.Minute)
	acquire(t, s, "validator:bob", "repo:beta", "rev-1", "req-2")

	// Simulate an attacker restoring state+anchor while leaving the witness.
	restoreFiles(t, backups)
	s2, err := Open(s.dir, clock.Now)
	if err != nil {
		t.Fatalf("reopen after rollback: %v", err)
	}
	if _, _, err := s2.Acquire(AcquireRequest{RequestID: "req-3", Holder: "validator:carol", Scope: "repo:gamma", Revision: "rev-1"}); err == nil {
		t.Fatal("acquire succeeded after state/anchor rollback")
	} else if !errors.Is(err, ErrTemporalWitnessAhead) && !errors.Is(err, ErrRestricted) {
		t.Fatalf("acquire error = %v, want witness-ahead restriction", err)
	}
	st := readStateFile(t, s2.statePath)
	if !st.Restricted || st.RestrictedReason != "temporal_witness_ahead" {
		t.Fatalf("state not restricted after rollback: restricted=%v reason=%q", st.Restricted, st.RestrictedReason)
	}
	// The rollback must not be silently re-anchored by a later retry.
	if _, _, err := s2.Acquire(AcquireRequest{RequestID: "req-4", Holder: "validator:dave", Scope: "repo:delta", Revision: "rev-1"}); err == nil {
		t.Fatal("retry succeeded without explicit recovery")
	}
}

func TestTemporalWitnessFailClosedWhenMissing(t *testing.T) {
	s, clock := newStore(t)
	acquire(t, s, "validator:alice", "repo:astra", "rev-1", "req-1")
	if err := os.Remove(witnessPath(s)); err != nil {
		t.Fatalf("remove witness: %v", err)
	}
	if _, err := Open(s.dir, clock.Now); !errors.Is(err, ErrWitnessUnavailable) {
		t.Fatalf("Open with missing witness = %v, want ErrWitnessUnavailable", err)
	}
}

func TestTemporalWitnessRepairsStateAheadCrash(t *testing.T) {
	s, clock := newStore(t)
	acquire(t, s, "validator:alice", "repo:astra", "rev-1", "req-1")

	// Simulate a crash after state/anchor commit but before the witness update:
	// advance the local high-water mark directly and leave the witness behind.
	clock.Advance(time.Minute)
	st := readStateFile(t, s.statePath)
	// A real crash at that point leaves the state one mutation ahead of the
	// witness, so the fixture advances MutationSeq too.
	st.MutationSeq++
	st.MaxSeenAt = clock.Now().UTC().Truncate(time.Second)
	st.Epoch++
	if err := os.WriteFile(s.statePath, mustJSON(t, st), 0600); err != nil {
		t.Fatalf("write advanced state: %v", err)
	}
	anchor := temporalAnchor{MaxSeenAt: st.MaxSeenAt, Epoch: st.Epoch, UpdatedAt: clock.Now()}
	if err := os.WriteFile(s.anchorPath, mustJSON(t, anchor), 0600); err != nil {
		t.Fatalf("write advanced anchor: %v", err)
	}

	s2, err := Open(s.dir, clock.Now)
	if err != nil {
		t.Fatalf("reopen with state ahead of witness: %v", err)
	}
	acquire(t, s2, "validator:bob", "repo:beta", "rev-1", "req-2")
	w, err := readWitness(witnessPath(s2))
	if err != nil {
		t.Fatalf("read repaired witness: %v", err)
	}
	if w.StateHash != stateHash(readStateFile(t, s2.statePath)) {
		t.Fatalf("witness was not re-anchored after state-ahead recovery")
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}
