package monolithic0de

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func gitIntentFixture(t *testing.T) (
	*Store, *v2Clock, TransactionRequest,
	GitPublicationIntent,
) {
	t.Helper()

	s, clk := v2Store(t)

	intent := GitPublicationIntent{
		Repository: "fixture/repo",
		Branch:     "main",
		Base:       strings.Repeat("a", 40),
		Candidate:  strings.Repeat("b", 40),
		TreeDigest: strings.Repeat("c", 64),
	}

	// Enroll without an implicit delegation.
	enroll(t, s, "agent:tx")

	scope := "repo:" + intent.Repository

	// Issue the exact native delegation.
	if _, _, err := s.GrantDelegation(
		"agent:tx",
		[]string{scope},
		[]string{OpRepoExecute},
		0, 0,
		"founder:test",
		"native Git intent acceptance",
	); err != nil {
		t.Fatal(err)
	}

	// Acquire the final lease without state mutation.
	l, _, _, err := s.AcquireAuthenticated(
		"agent:tx", AcquireV2Request{
			Scope:      scope,
			Revision:   intent.Base,
			Operations: []string{OpRepoExecute},
			Executing:  true,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	auth := TransactionRequest{
		LeaseID:   l.ID,
		Fencing:   l.Fencing,
		Scope:     "repo:" + intent.Repository,
		Revision:  intent.Base,
		Operation: OpRepoExecute,
	}

	// Every fixture must first prove valid authorization.
	if _, err := s.ValidateLease(
		"agent:tx",
		auth.LeaseID,
		auth.Fencing,
		auth.Scope,
		auth.Revision,
		auth.Operation,
	); err != nil {
		t.Fatalf("positive authorization failed: %v", err)
	}

	return s, clk, auth, intent
}

func TestGitIntentDurability(t *testing.T) {
	s, _, auth, intent := gitIntentFixture(t)

	first, err := s.prepareGitIntent(
		"agent:tx", auth, "durability", intent,
	)
	if err != nil {
		t.Fatal(err)
	}

	if first.State != "prepared" ||
		first.Driver != gitIntentDriver {
		t.Fatalf("unexpected transaction: %+v", first)
	}

	reopened, err := Open(s.dir, s.now)
	if err != nil {
		t.Fatal(err)
	}

	stored, err := reopened.GetTransaction(
		"git:durability",
	)
	if err != nil {
		t.Fatal(err)
	}

	if stored.ID != first.ID ||
		!transactionParamsEqual(stored.Params, first.Params) {
		t.Fatal("durable intent changed after reopen")
	}

	var decoded GitPublicationIntent

	if err := json.Unmarshal(
		stored.Params, &decoded,
	); err != nil {
		t.Fatal(err)
	}

	if decoded != intent {
		t.Fatal("stored candidate binding changed")
	}

	replay, err := reopened.prepareGitIntent(
		"agent:tx", auth, "durability", intent,
	)
	if err != nil || replay.ID != first.ID {
		t.Fatalf("idempotent replay failed: %v", err)
	}

	reconciled, err := reopened.ReconcileTransaction(
		"git:durability",
	)
	if err != nil ||
		reconciled.State != "prepared" {
		t.Fatal("generic recovery altered Git intent")
	}

	if err := reopened.VerifyAudit(); err != nil {
		t.Fatal(err)
	}
}

func TestGitIntentSubstitution(t *testing.T) {
	s, _, auth, intent := gitIntentFixture(t)

	original, err := s.prepareGitIntent(
		"agent:tx", auth, "substitution", intent,
	)
	if err != nil {
		t.Fatal(err)
	}

	cases := map[string]GitPublicationIntent{}

	changed := intent
	changed.Candidate = strings.Repeat("d", 40)
	cases["candidate"] = changed

	changed = intent
	changed.Branch = "unauthorized"
	cases["branch"] = changed

	changed = intent
	changed.TreeDigest = strings.Repeat("e", 64)
	cases["digest"] = changed

	for name, replacement := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := s.prepareGitIntent(
				"agent:tx", auth,
				"substitution", replacement,
			)

			if !errors.Is(err, ErrConflict) {
				t.Fatalf("expected conflict: %v", err)
			}
		})
	}

	stored, err := s.GetTransaction(
		"git:substitution",
	)
	if err != nil ||
		!transactionParamsEqual(stored.Params, original.Params) {
		t.Fatal("replay altered original intent")
	}
}

func TestGitIntentAuthorization(t *testing.T) {
	s, _, auth, intent := gitIntentFixture(t)

	t.Run("wrong_principal", func(t *testing.T) {
		if _, err := s.prepareGitIntent(
			"agent:other", auth, "wrong-principal", intent,
		); !errors.Is(err, ErrHolderMismatch) {
			t.Fatalf("expected ErrHolderMismatch: %v", err)
		}
	})

	t.Run("stale_fencing", func(t *testing.T) {
		bad := auth
		bad.Fencing++

		if _, err := s.prepareGitIntent(
			"agent:tx", bad, "stale-fencing", intent,
		); !errors.Is(err, ErrStaleFencing) {
			t.Fatalf("expected ErrStaleFencing: %v", err)
		}
	})

	t.Run("wrong_scope", func(t *testing.T) {
		bad := auth
		bad.Scope = "repo:other/repo"

		if _, err := s.prepareGitIntent(
			"agent:tx", bad, "wrong-scope", intent,
		); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest: %v", err)
		}
	})

	t.Run("wrong_operation", func(t *testing.T) {
		bad := auth
		bad.Operation = OpRepoReadback

		if _, err := s.prepareGitIntent(
			"agent:tx", bad, "wrong-operation", intent,
		); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest: %v", err)
		}
	})

	if _, err := s.RevokeLease(
		auth.LeaseID, "founder:test", "test",
	); err != nil {
		t.Fatal(err)
	}

	if _, err := s.prepareGitIntent(
		"agent:tx", auth, "revoked", intent,
	); !errors.Is(err, ErrLeaseNotActive) {
		t.Fatalf("expected ErrLeaseNotActive: %v", err)
	}
}

func TestGitIntentExpiry(t *testing.T) {
	s, clk, auth, intent := gitIntentFixture(t)

	clk.add(601 * time.Second)

	if _, err := s.prepareGitIntent(
		"agent:tx", auth, "expired", intent,
	); !errors.Is(err, ErrExpired) {
		t.Fatalf("expected ErrExpired: %v", err)
	}
}

func TestGitIntentSerialization(t *testing.T) {
	cases := []struct {
		name  string
		a     string
		b     string
		equal bool
	}{
		{"identical", `{"a":1}`, `{"a":1}`, true},
		{"whitespace", `{"a":1}`, `{ "a": 1 }`, true},
		{"changed_value", `{"a":1}`, `{"a":2}`, false},
		{"changed_type", `{"a":1}`, `{"a":"1"}`, false},
		{"changed_field", `{"a":1}`, `{"b":1}`, false},
		{"string_whitespace", `{"a":"x y"}`, `{"a":"xy"}`, false},
		{"malformed", `{"a":1}`, `{"a":`, false},
		{"identical_malformed", `{`, `{`, false},
		{"empty", ``, ``, true},
		{"empty_vs_null", ``, `null`, false},
		{"duplicate_field", `{"a":1}`, `{"a":1,"a":1}`, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := transactionParamsEqual(
				json.RawMessage(tc.a),
				json.RawMessage(tc.b),
			)

			if got != tc.equal {
				t.Fatalf(
					"comparison=%v expected=%v",
					got, tc.equal,
				)
			}
		})
	}
}
