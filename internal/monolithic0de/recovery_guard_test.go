package monolithic0de

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

// Review of #277: ResolveRecovery on a store that was not restricted went
// through mutateRaw, skipped the witness check and rewrote the witness to
// match whatever the state held, so an edited holder survived.
func TestResolveRecoveryRefusesHealthyStoreWithoutWriting(t *testing.T) {
	s, clock := newStore(t)
	acquire(t, s, "holder-a", "repo/main", "rev-1", "req-1")
	raw, err := os.ReadFile(s.statePath)
	if err != nil {
		t.Fatal(err)
	}
	edited := []byte(strings.ReplaceAll(string(raw), `"holder-a"`, `"attacker"`))
	if err := os.WriteFile(s.statePath, edited, 0o600); err != nil {
		t.Fatal(err)
	}
	witnessBefore, _ := os.ReadFile(witnessPath(s))
	anchorBefore, _ := os.ReadFile(s.anchorPath)

	r, err := Open(s.dir, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.ResolveRecovery(true); !errors.Is(err, ErrNotRestricted) {
		t.Fatalf("recovery on a healthy store must be refused, got %v", err)
	}
	for name, want := range map[string][]byte{r.statePath: edited, witnessPath(r): witnessBefore, r.anchorPath: anchorBefore} {
		got, _ := os.ReadFile(name)
		if !bytes.Equal(got, want) {
			t.Fatalf("%s was rewritten by a refused recovery", name)
		}
	}
	// The edit is still caught by the next mutation.
	if _, _, err := r.Acquire(AcquireRequest{RequestID: "req-2", Holder: "holder-b", Scope: "repo/dev", Revision: "rev-2"}); !errors.Is(err, ErrTemporalWitnessMatch) {
		t.Fatalf("edit must still be detected after a refused recovery, got %v", err)
	}
}

// A restriction recorded only in the anchor (for example after a crash
// between the state and anchor writes) still counts, so recovery resolves it
// rather than silently writing an unrestricted anchor.
func TestResolveRecoveryHonoursAnchorOnlyRestriction(t *testing.T) {
	s, clock := newStore(t)
	acquire(t, s, "holder-a", "repo/main", "rev-1", "req-1")
	a, err := readAnchor(s.anchorPath)
	if err != nil {
		t.Fatal(err)
	}
	a.Restricted = true
	a.RestrictedReason = "clock_rollback"
	if err := os.WriteFile(s.anchorPath, mustJSON(t, a), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := Open(s.dir, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.ResolveRecovery(false); !errors.Is(err, ErrRestricted) {
		t.Fatalf("anchor-only restriction must still need acknowledgement, got %v", err)
	}
	if err := r.ResolveRecovery(true); err != nil {
		t.Fatalf("acknowledged recovery: %v", err)
	}
	acquire(t, r, "holder-b", "repo/dev", "rev-2", "req-2")
}
