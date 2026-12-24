//go:build unix

package monolithic0de

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func v2610Matrix(t *testing.T) *genomeMatrix {
	t.Helper()

	m, err := newGenomeMatrix(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	return m
}

func TestV2610IndependentProgress(t *testing.T) {
	m := v2610Matrix(t)

	release, err := m.tryAcquireSet([]string{"resource:A"})
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	err = m.tryExecute(
		context.Background(),
		[]string{"resource:B"},
		func() error { return nil },
	)

	if err != nil {
		t.Fatal("unrelated resource blocked:", err)
	}
}

func TestV2610PartialRelease(t *testing.T) {
	m := v2610Matrix(t)

	release, err := m.tryAcquireSet([]string{"resource:B"})
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	_, err = m.tryAcquireSet(
		[]string{"resource:A", "resource:B"},
	)

	if !errors.Is(err, ErrStoreBusy) {
		t.Fatal("expected contention:", err)
	}

	independent, err := m.tryAcquireSet(
		[]string{"resource:A"},
	)
	if err != nil {
		t.Fatal("partial acquisition leaked:", err)
	}

	independent()
}

func TestV2610DuplicateDependencies(t *testing.T) {
	m := v2610Matrix(t)

	release, err := m.tryAcquireSet(
		[]string{"resource:A", "resource:A"},
	)
	if err != nil {
		t.Fatal(err)
	}

	release()
	release()
}

func TestV2610ConcurrentMatrix(t *testing.T) {
	m := v2610Matrix(t)

	const count = 64

	var wg sync.WaitGroup
	var committed atomic.Int64

	results := make(chan error, count)

	for i := 0; i < count; i++ {
		wg.Add(1)

		go func(i int) {
			defer wg.Done()

			id := fmt.Sprintf("resource:%d", i)

			results <- m.tryExecute(
				context.Background(),
				[]string{id},
				func() error {
					committed.Add(1)
					return nil
				},
			)
		}(i)
	}

	wg.Wait()
	close(results)

	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}

	if committed.Load() != count {
		t.Fatal("missing independent execution")
	}
}

func TestV2610CancellationIsolation(t *testing.T) {
	m := v2610Matrix(t)

	release, err := m.tryAcquireSet([]string{"resource:A"})
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	result := make(chan error, 1)

	go func() {
		result <- m.executeContext(
			ctx,
			[]string{"resource:A"},
			func() error {
				return errors.New("unexpected execution")
			},
		)
	}()

	err = m.tryExecute(
		context.Background(),
		[]string{"resource:B"},
		func() error { return nil },
	)

	if err != nil {
		t.Fatal(err)
	}

	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}

	case <-time.After(2 * time.Second):
		t.Fatal("cancellation did not terminate")
	}
}

func TestV2610PreparationDoesNotLock(t *testing.T) {
	m := v2610Matrix(t)

	started := make(chan struct{})
	resume := make(chan struct{})
	result := make(chan error, 1)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		result <- m.prepareAndExecute(
			ctx,
			[]string{"resource:A"},
			func(ctx context.Context) (func() error, error) {
				close(started)

				select {
				case <-resume:
				case <-ctx.Done():
					return nil, ctx.Err()
				}

				return func() error { return nil }, nil
			},
		)
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("preparation did not start")
	}

	err := m.tryExecute(
		context.Background(),
		[]string{"resource:A"},
		func() error { return nil },
	)

	close(resume)

	if err != nil {
		t.Fatal("preparation blocked resource:", err)
	}

	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("prepared execution did not complete")
	}
}

func TestV2610CallbackNeverRetried(t *testing.T) {
	m := v2610Matrix(t)

	calls := 0

	err := m.executeContext(
		context.Background(),
		[]string{"resource:A"},
		func() error {
			calls++
			return ErrStoreBusy
		},
	)

	if !errors.Is(err, ErrStoreBusy) || calls != 1 {
		t.Fatal("callback was incorrectly retried")
	}
}

func TestV2610OverlappingDependencies(t *testing.T) {
	m := v2610Matrix(t)

	release, err := m.tryAcquireSet(
		[]string{"resource:A", "resource:B"},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	_, err = m.tryAcquireSet(
		[]string{"resource:B", "resource:C"},
	)

	if !errors.Is(err, ErrStoreBusy) {
		t.Fatal("overlapping dependency accepted")
	}

	independent, err := m.tryAcquireSet(
		[]string{"resource:C"},
	)
	if err != nil {
		t.Fatal("unrelated dependency retained:", err)
	}

	independent()
}

func TestV2610InvalidDependencySet(t *testing.T) {
	m := v2610Matrix(t)

	_, err := m.tryAcquireSet(nil)

	if !errors.Is(err, ErrInvalidRequest) {
		t.Fatal("empty dependency set accepted")
	}
}

func TestV2610ErrorReleasesDependencies(t *testing.T) {
	m := v2610Matrix(t)

	expected := errors.New("execution failure")

	err := m.tryExecute(
		context.Background(),
		[]string{"resource:A", "resource:B"},
		func() error { return expected },
	)

	if !errors.Is(err, expected) {
		t.Fatal(err)
	}

	release, err := m.tryAcquireSet(
		[]string{"resource:A", "resource:B"},
	)
	if err != nil {
		t.Fatal("failed execution retained locks:", err)
	}

	release()
}
