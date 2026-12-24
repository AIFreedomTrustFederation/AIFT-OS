//go:build unix

package monolithic0de

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func TestStandingConcurrencySharedReaders(t *testing.T) {
	s, _ := v2Store(t)

	release, err := s.sharedReadLock()
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	result := make(chan error, 1)

	go func() {
		unlock, err := s.sharedReadLock()
		if err == nil {
			unlock()
		}
		result <- err
	}()

	// Test watchdog only. Not an operational deadline.
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("independent shared readers serialized")
	}
}

func TestStandingConcurrencyParallelAuthority(t *testing.T) {
	s, _ := v2Store(t)

	principal := "agent:parallel-authority"
	scope := "repo:fixture/repo"

	enroll(t, s, principal)

	if _, _, err := s.GrantDelegation(
		principal,
		[]string{scope},
		[]string{OpRepoReadback},
		0, 0,
		"founder:test",
		"parallel-authority",
	); err != nil {
		t.Fatal(err)
	}

	const readers = 16
	const evaluations = 10

	var wg sync.WaitGroup

	results := make(
		chan error, readers*evaluations,
	)

	start := make(chan struct{})

	for i := 0; i < readers; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()
			<-start

			for j := 0; j < evaluations; j++ {
				_, err := s.AuthorizeStandingRead(
					principal, scope, OpRepoReadback,
				)
				results <- err
			}
		}()
	}

	close(start)
	wg.Wait()
	close(results)

	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}

	st, err := s.readState()
	if err != nil {
		t.Fatal(err)
	}

	if len(st.Leases) != 0 {
		t.Fatal("concurrent reads created leases")
	}
}

func TestStandingConcurrencyRevocation(t *testing.T) {
	s, clk := v2Store(t)

	principal := "agent:parallel-revoke"
	scope := "repo:fixture/repo"

	enroll(t, s, principal)

	d, _, err := s.GrantDelegation(
		principal,
		[]string{scope},
		[]string{OpRepoReadback},
		0, 0,
		"founder:test",
		"parallel-revocation",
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

	const readers = 16

	var wg sync.WaitGroup
	results := make(chan error, readers)

	for i := 0; i < readers; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			_, err := other.AuthorizeStandingRead(
				principal, scope, OpRepoReadback,
			)
			results <- err
		}()
	}

	wg.Wait()
	close(results)

	for err := range results {
		if !errors.Is(err, ErrNotDelegated) {
			t.Fatalf("stale authority: %v", err)
		}
	}
}

func TestStandingConcurrencyWriterExclusion(t *testing.T) {
	s, clk := v2Store(t)

	other, err := Open(s.dir, clk.now)
	if err != nil {
		t.Fatal(err)
	}

	release, err := s.sharedReadLock()
	if err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	result := make(chan error, 1)

	go func() {
		close(started)
		err := other.lock()
		if err == nil {
			other.unlock()
		}
		result <- err
	}()

	<-started

	// Hold the shared lock beyond the previous
	// operational acquisition deadline.
	// This duration belongs only to the test.
	select {
	case err := <-result:
		release()
		t.Fatalf("writer returned prematurely: %v", err)
	case <-time.After(2200 * time.Millisecond):
	}

	release()

	// Test watchdog, not an operational deadline.
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("writer failed to resume")
	}
}

func BenchmarkStandingAuthorityParallel(b *testing.B) {
	s, _ := v2Store(b)

	principal := "agent:benchmark"
	scope := "repo:fixture/repo"

	enroll(b, s, principal)

	if _, _, err := s.GrantDelegation(
		principal,
		[]string{scope},
		[]string{OpRepoReadback},
		0, 0,
		"founder:test",
		"benchmark",
	); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := s.AuthorizeStandingRead(
				principal, scope, OpRepoReadback,
			); err != nil {
				b.Error(err)
				return
			}
		}
	})
}
