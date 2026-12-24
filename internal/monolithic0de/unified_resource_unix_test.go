//go:build unix

package monolithic0de

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestV2611UnifiedNamespace(t *testing.T) {
	s := v269Store(t)

	release, err := s.matrix().tryAcquireSet(
		[]string{"resource:A"},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	_, err = s.compareAndSwap(
		"resource:A", 0, json.RawMessage(`1`),
	)

	if !errors.Is(err, ErrStoreBusy) {
		t.Fatal("namespace mismatch", err)
	}

	_, err = s.compareAndSwap(
		"resource:B", 0, json.RawMessage(`2`),
	)

	if err != nil {
		t.Fatal("independent resource blocked", err)
	}
}

func TestV2611NoRecursiveAcquisition(t *testing.T) {
	s := v269Store(t)

	result, err := s.commitResource(
		context.Background(),
		"resource:A", 0, json.RawMessage(`1`),
		[]string{"resource:A"},
		func() error { return nil },
		false,
	)

	if err != nil || result.Revision != 1 {
		t.Fatal("integrated commit failed", err)
	}
}

func TestV2611ValidationBoundary(t *testing.T) {
	s := v269Store(t)

	_, err := s.commitResource(
		context.Background(),
		"resource:A", 0, json.RawMessage(`1`),
		[]string{"authority:A"},
		func() error {
			for _, id := range []string{
				"resource:A", "authority:A",
			} {
				release, err := s.coordinator.tryAcquire(id)

				if release != nil {
					release()
				}

				if !errors.Is(err, ErrStoreBusy) {
					return fmt.Errorf(
						"dependency not held: %s", id,
					)
				}
			}
			return nil
		},
		false,
	)

	if err != nil {
		t.Fatal(err)
	}
}

func TestV2611DeniedCommit(t *testing.T) {
	s := v269Store(t)

	denied := errors.New("denied")

	_, err := s.commitResource(
		context.Background(),
		"resource:A", 0, json.RawMessage(`1`),
		nil,
		func() error { return denied },
		false,
	)

	if !errors.Is(err, denied) {
		t.Fatal("denial not propagated", err)
	}

	_, err = s.read("resource:A")

	if !errors.Is(err, ErrResourceNotFound) {
		t.Fatal("denied mutation persisted")
	}

	release, err := s.coordinator.tryAcquire(
		"resource:A",
	)

	if err != nil {
		t.Fatal("denial leaked lock", err)
	}

	release()
}

func TestV2611ImplicitDependency(t *testing.T) {
	s := v269Store(t)

	release, err := s.coordinator.tryAcquire(
		"resource:A",
	)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	_, err = s.commitResource(
		context.Background(),
		"resource:A", 0, json.RawMessage(`1`),
		nil,
		func() error {
			t.Fatal("validation ran without lock")
			return nil
		},
		false,
	)

	if !errors.Is(err, ErrStoreBusy) {
		t.Fatal("implicit dependency missing", err)
	}
}

func TestV2611ParallelCommits(t *testing.T) {
	s := v269Store(t)

	const count = 64

	results := make(chan error, count)

	var wg sync.WaitGroup

	for i := 0; i < count; i++ {
		wg.Add(1)

		go func(i int) {
			defer wg.Done()

			_, err := s.commitResource(
				context.Background(),
				fmt.Sprintf("resource:%d", i),
				0,
				json.RawMessage(`1`),
				[]string{
					fmt.Sprintf("authority:%d", i),
				},
				func() error { return nil },
				false,
			)

			results <- err
		}(i)
	}

	wg.Wait()
	close(results)

	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}

	for i := 0; i < count; i++ {
		result, err := s.read(
			fmt.Sprintf("resource:%d", i),
		)

		if err != nil || result.Revision != 1 {
			t.Fatal("missing committed resource", i)
		}
	}
}

func TestV2611StaleRevision(t *testing.T) {
	s := v269Store(t)

	for i := 0; i < 2; i++ {
		_, err := s.commitResource(
			context.Background(),
			"resource:A", 0, json.RawMessage(`1`),
			nil,
			func() error { return nil },
			false,
		)

		if i == 0 && err != nil {
			t.Fatal(err)
		}

		if i == 1 && !errors.Is(err, ErrRevisionMismatch) {
			t.Fatal("stale revision accepted", err)
		}
	}
}

func TestV2611Cancellation(t *testing.T) {
	s := v269Store(t)

	ctx, cancel := context.WithCancel(
		context.Background(),
	)
	defer cancel()

	_, err := s.commitResource(
		ctx,
		"resource:A", 0, json.RawMessage(`1`),
		nil,
		func() error {
			cancel()
			return nil
		},
		false,
	)

	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}

	_, err = s.read("resource:A")

	if !errors.Is(err, ErrResourceNotFound) {
		t.Fatal("canceled mutation persisted")
	}
}

func TestV2611WaitingIsolation(t *testing.T) {
	s := v269Store(t)

	release, err := s.coordinator.tryAcquire(
		"authority:A",
	)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ctx, cancel := context.WithCancel(
		context.Background(),
	)
	defer cancel()

	done := make(chan error, 1)

	go func() {
		_, err := s.commitResource(
			ctx,
			"resource:A", 0, json.RawMessage(`1`),
			[]string{"authority:A"},
			func() error { return nil },
			true,
		)

		done <- err
	}()

	_, err = s.commitResource(
		context.Background(),
		"resource:B", 0, json.RawMessage(`2`),
		nil,
		func() error { return nil },
		false,
	)

	if err != nil {
		t.Fatal("unrelated resource blocked", err)
	}

	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation failed")
	}
}

func TestV2611SharedStoreInstances(t *testing.T) {
	directory := t.TempDir()

	a, err := newResourceStateStore(directory)
	if err != nil {
		t.Fatal(err)
	}

	b, err := newResourceStateStore(directory)
	if err != nil {
		t.Fatal(err)
	}

	release, err := a.matrix().tryAcquireSet(
		[]string{"resource:A"},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	_, err = b.commitResource(
		context.Background(),
		"resource:A", 0, json.RawMessage(`1`),
		nil,
		func() error { return nil },
		false,
	)

	if !errors.Is(err, ErrStoreBusy) {
		t.Fatal("store namespace mismatch", err)
	}

	release()

	_, err = b.commitResource(
		context.Background(),
		"resource:A", 0, json.RawMessage(`1`),
		nil,
		func() error { return nil },
		false,
	)

	if err != nil {
		t.Fatal(err)
	}
}
