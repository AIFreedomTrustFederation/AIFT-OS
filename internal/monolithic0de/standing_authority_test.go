package monolithic0de

import (
	"errors"
	"testing"
	"time"
)

func TestStandingAuthorityContinuous(t *testing.T) {
	s, clk := v2Store(t)

	principal := "agent:continuous"
	scope := "repo:fixture/repo"

	enroll(t, s, principal)

	d, _, err := s.GrantDelegation(
		principal,
		[]string{scope},
		[]string{OpRepoReadback},
		0, 0,
		"founder:test",
		"standing-authority",
	)
	if err != nil {
		t.Fatal(err)
	}

	first, err := s.AuthorizeStandingRead(
		principal, scope, OpRepoReadback,
	)
	if err != nil {
		t.Fatal(err)
	}

	if first.DelegationID != d.ID {
		t.Fatal("incorrect delegation")
	}

	// Advance beyond the legacy execution lease lifetime.
	// Standing delegation must remain valid.
	clk.t = clk.t.Add(24 * time.Hour)

	next, err := s.AuthorizeStandingRead(
		principal, scope, OpRepoReadback,
	)
	if err != nil {
		t.Fatal(err)
	}

	if first != next {
		t.Fatal("standing authority changed with elapsed time")
	}

	st, err := s.readState()
	if err != nil {
		t.Fatal(err)
	}

	if len(st.Leases) != 0 {
		t.Fatal("standing authority created an execution lease")
	}

	reopened, err := Open(s.dir, clk.now)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := reopened.AuthorizeStandingRead(
		principal, scope, OpRepoReadback,
	); err != nil {
		t.Fatal("authority lost after restart:", err)
	}

	if _, err := s.RevokeDelegation(
		d.ID, "founder:test", "acceptance",
	); err != nil {
		t.Fatal(err)
	}

	if _, err := reopened.AuthorizeStandingRead(
		principal, scope, OpRepoReadback,
	); !errors.Is(err, ErrNotDelegated) {
		t.Fatalf("revocation not enforced: %v", err)
	}
}

func TestStandingAuthorityBoundaries(t *testing.T) {
	s, _ := v2Store(t)

	principal := "agent:reader"
	scope := "repo:fixture/repo"

	enroll(t, s, principal)

	if _, _, err := s.GrantDelegation(
		principal,
		[]string{scope},
		[]string{OpRepoReadback, OpRepoExecute},
		0, 0,
		"founder:test",
		"boundary-acceptance",
	); err != nil {
		t.Fatal(err)
	}

	if _, err := s.AuthorizeStandingRead(
		principal, scope, OpRepoReadback,
	); err != nil {
		t.Fatal("positive control failed:", err)
	}

	cases := []struct {
		name      string
		principal string
		scope     string
		operation string
		expected  error
	}{
		{
			"unknown principal",
			"agent:unknown", scope,
			OpRepoReadback, ErrUnauthenticated,
		},
		{
			"wrong repository",
			principal, "repo:fixture/other",
			OpRepoReadback, ErrNotDelegated,
		},
		{
			"protected mutation",
			principal, scope,
			OpRepoExecute, ErrOperationDenied,
		},
		{
			"protected preparation",
			principal, scope,
			OpRepoPrepare, ErrOperationDenied,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.AuthorizeStandingRead(
				tc.principal,
				tc.scope,
				tc.operation,
			)

			if !errors.Is(err, tc.expected) {
				t.Fatalf(
					"expected %v, received %v",
					tc.expected, err,
				)
			}
		})
	}

	if _, err := s.RevokePrincipal(
		principal, "founder:test", "acceptance",
	); err != nil {
		t.Fatal(err)
	}

	if _, err := s.AuthorizeStandingRead(
		principal, scope, OpRepoReadback,
	); !errors.Is(err, ErrRevoked) {
		t.Fatalf("principal revocation failed: %v", err)
	}
}

func TestStandingAuthorityReadbackRequest(t *testing.T) {
	req := RepositoryReadbackRequest{
		Repo:           "fixture/repo",
		Scope:          "repo:fixture/repo",
		TargetBranch:   "main",
		ExpectedCommit: "abcdef",
	}

	if err := req.validate(); err != nil {
		t.Fatal("readback incorrectly requires lease:", err)
	}

	req.Scope = "repo:fixture/other"

	if err := req.validate(); err == nil {
		t.Fatal("repository scope substitution accepted")
	}
}
