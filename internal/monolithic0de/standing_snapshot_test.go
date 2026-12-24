package monolithic0de

import (
	"bytes"
	"errors"
	"os"
	"testing"
	"time"
)

func TestStandingSnapshotNoWrites(t *testing.T) {
	s, _ := v2Store(t)

	principal := "agent:snapshot"
	scope := "repo:fixture/repo"

	enroll(t, s, principal)

	if _, _, err := s.GrantDelegation(
		principal,
		[]string{scope},
		[]string{OpRepoReadback},
		0, 0,
		"founder:test",
		"snapshot-acceptance",
	); err != nil {
		t.Fatal(err)
	}

	paths := []string{
		s.statePath,
		s.anchorPath,
		s.witnessPath,
	}

	before := make(map[string][]byte)

	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		before[path] = data
	}

	for i := 0; i < 20; i++ {
		if _, err := s.AuthorizeStandingRead(
			principal, scope, OpRepoReadback,
		); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := s.AuthorizeStandingRead(
		principal,
		"repo:fixture/other",
		OpRepoReadback,
	); !errors.Is(err, ErrNotDelegated) {
		t.Fatalf("incorrect denial: %v", err)
	}

	for _, path := range paths {
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		if !bytes.Equal(before[path], after) {
			t.Fatalf(
				"ordinary authority rewrote %s", path,
			)
		}
	}
}

func TestStandingSnapshotRevocation(t *testing.T) {
	s, clk := v2Store(t)

	principal := "agent:snapshot-revoke"
	scope := "repo:fixture/repo"

	enroll(t, s, principal)

	d, _, err := s.GrantDelegation(
		principal,
		[]string{scope},
		[]string{OpRepoReadback},
		0, 0,
		"founder:test",
		"snapshot-revocation",
	)
	if err != nil {
		t.Fatal(err)
	}

	other, err := Open(s.dir, clk.now)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := other.AuthorizeStandingRead(
		principal, scope, OpRepoReadback,
	); err != nil {
		t.Fatal(err)
	}

	if _, err := s.RevokeDelegation(
		d.ID, "founder:test", "acceptance",
	); err != nil {
		t.Fatal(err)
	}

	if _, err := other.AuthorizeStandingRead(
		principal, scope, OpRepoReadback,
	); !errors.Is(err, ErrNotDelegated) {
		t.Fatalf("stale authority accepted: %v", err)
	}
}

func TestStandingSnapshotClockRollback(t *testing.T) {
	s, clk := v2Store(t)

	principal := "agent:snapshot-clock"
	scope := "repo:fixture/repo"

	enroll(t, s, principal)

	if _, _, err := s.GrantDelegation(
		principal,
		[]string{scope},
		[]string{OpRepoReadback},
		0, 0,
		"founder:test",
		"snapshot-temporal",
	); err != nil {
		t.Fatal(err)
	}

	if _, err := s.AuthorizeStandingRead(
		principal, scope, OpRepoReadback,
	); err != nil {
		t.Fatal(err)
	}

	clk.t = clk.t.Add(-10 * time.Minute)

	if _, err := s.AuthorizeStandingRead(
		principal, scope, OpRepoReadback,
	); !errors.Is(err, ErrClockRollback) {
		t.Fatalf("rollback not detected: %v", err)
	}

	st, err := s.readState()
	if err != nil {
		t.Fatal(err)
	}

	if !st.Restricted {
		t.Fatal("security restriction was not persisted")
	}
}
