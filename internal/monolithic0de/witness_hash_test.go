package monolithic0de

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

// An edit of the live state that keeps MutationSeq used to pass: the witness
// was compared only after the increment, when it always looked "behind".
func TestSameSequenceStateEditIsRestricted(t *testing.T) {
	s, clock := newStore(t)
	acquire(t, s, "holder-a", "repo/main", "rev-1", "req-1")
	raw, err := os.ReadFile(s.statePath)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.ReplaceAll(string(raw), `"holder-a"`, `"attacker"`)
	if edited == string(raw) {
		t.Fatal("fixture: holder not found")
	}
	if err := os.WriteFile(s.statePath, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(s.dir, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = s2.Acquire(AcquireRequest{RequestID: "req-2", Holder: "holder-b", Scope: "repo/dev", Revision: "rev-2"})
	if !errors.Is(err, ErrTemporalWitnessMatch) {
		t.Fatalf("same-sequence edit must be refused with ErrTemporalWitnessMatch, got %v", err)
	}
	st := readStateFile(t, s2.statePath)
	if !st.Restricted || st.RestrictedReason != "temporal_witness_mismatch" {
		t.Fatalf("store must be restricted, got restricted=%v reason=%q", st.Restricted, st.RestrictedReason)
	}
}

// Normal operation never trips the comparison: many mutations, reopens and a
// denied request in between all keep the witness in step with the state.
func TestWitnessHashMatchesAcrossMutationsAndReopen(t *testing.T) {
	s, clock := newStore(t)
	l := acquire(t, s, "holder-a", "repo/main", "rev-1", "req-1")
	// A conflicting acquire is denied; the denial is still a recorded mutation.
	_, _, _ = s.Acquire(AcquireRequest{RequestID: "req-x", Holder: "holder-z", Scope: "repo/main", Revision: "rev-1"})
	if _, err := s.Release(ReleaseRequest{RequestID: "rel-1", LeaseID: l.ID, Holder: "holder-a", Fencing: l.Fencing}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		r, err := Open(s.dir, clock.Now)
		if err != nil {
			t.Fatal(err)
		}
		acquire(t, r, "holder-b", "repo/dev"+string(rune('a'+i)), "rev-2", "req-r"+string(rune('a'+i)))
	}
	w, err := readWitness(witnessPath(s))
	if err != nil {
		t.Fatal(err)
	}
	if w.HashFormat != witnessHashFormat {
		t.Fatalf("witness hash format = %d, want %d", w.HashFormat, witnessHashFormat)
	}
}

// A witness written by an older build (no hashFormat) is not hash-compared,
// so an encoding difference cannot restrict an upgraded store; the next
// mutation re-anchors it in the current format.
func TestLegacyWitnessIsReanchoredNotCompared(t *testing.T) {
	s, clock := newStore(t)
	acquire(t, s, "holder-a", "repo/main", "rev-1", "req-1")
	w, err := readWitness(witnessPath(s))
	if err != nil {
		t.Fatal(err)
	}
	legacy := map[string]any{
		"version": 1, "maxSeenAt": w.MaxSeenAt, "epoch": w.Epoch, "seq": w.Seq,
		"stateHash": "legacy-encoding-hash", "updatedAt": w.UpdatedAt,
	}
	data, _ := json.Marshal(legacy)
	if err := os.WriteFile(witnessPath(s), data, 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := Open(s.dir, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	acquire(t, r, "holder-b", "repo/dev", "rev-2", "req-2")
	w2, err := readWitness(witnessPath(r))
	if err != nil {
		t.Fatal(err)
	}
	if w2.HashFormat != witnessHashFormat || w2.StateHash != stateHash(readStateFile(t, r.statePath)) {
		t.Fatalf("legacy witness was not re-anchored: %+v", w2)
	}
}
