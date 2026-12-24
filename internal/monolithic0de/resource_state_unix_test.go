//go:build unix

package monolithic0de

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
)

func v269Store(t *testing.T) *resourceStateStore {
	t.Helper()

	s, err := newResourceStateStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	return s
}

func TestV269RevisionLifecycle(t *testing.T) {
	s := v269Store(t)

	first, err := s.compareAndSwap(
		"resource:A", 0, json.RawMessage(`{"value":1}`),
	)
	if err != nil {
		t.Fatal(err)
	}

	second, err := s.compareAndSwap(
		"resource:A", 1, json.RawMessage(`{"value":2}`),
	)
	if err != nil {
		t.Fatal(err)
	}

	if first.Revision != 1 ||
		second.Revision != 2 ||
		second.Previous != first.Digest {
		t.Fatal("invalid revision lineage")
	}

	read, err := s.read("resource:A")
	if err != nil {
		t.Fatal(err)
	}

	if read.Digest != second.Digest {
		t.Fatal("committed state mismatch")
	}
}

func TestV269StaleRevision(t *testing.T) {
	s := v269Store(t)

	_, err := s.compareAndSwap(
		"resource:A", 0, json.RawMessage(`1`),
	)
	if err != nil {
		t.Fatal(err)
	}

	_, err = s.compareAndSwap(
		"resource:A", 0, json.RawMessage(`2`),
	)

	if !errors.Is(err, ErrRevisionMismatch) {
		t.Fatalf("stale revision accepted: %v", err)
	}

	state, err := s.read("resource:A")
	if err != nil {
		t.Fatal(err)
	}

	if string(state.Value) != "1" {
		t.Fatal("stale writer changed state")
	}
}

func TestV269IndependentProgress(t *testing.T) {
	s := v269Store(t)

	release, err := s.coordinator.tryAcquire("resource:A")
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	_, err = s.compareAndSwap(
		"resource:A", 0, json.RawMessage(`1`),
	)

	if !errors.Is(err, ErrStoreBusy) {
		t.Fatalf("expected immediate contention: %v", err)
	}

	state, err := s.compareAndSwap(
		"resource:B", 0, json.RawMessage(`2`),
	)
	if err != nil {
		t.Fatal("unrelated resource blocked:", err)
	}

	if state.Revision != 1 {
		t.Fatal("independent commit failed")
	}
}

func TestV269ParallelCommits(t *testing.T) {
	s := v269Store(t)

	const count = 32

	results := make(chan error, count)
	var wg sync.WaitGroup

	for i := 0; i < count; i++ {
		wg.Add(1)

		go func(i int) {
			defer wg.Done()

			_, err := s.compareAndSwap(
				fmt.Sprintf("resource:%d", i),
				0,
				json.RawMessage(`{"committed":true}`),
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
		state, err := s.read(
			fmt.Sprintf("resource:%d", i),
		)
		if err != nil || state.Revision != 1 {
			t.Fatalf("missing independent commit: %d", i)
		}
	}
}

func TestV269SameRevisionConflict(t *testing.T) {
	s := v269Store(t)

	const count = 16

	results := make(chan error, count)
	var wg sync.WaitGroup

	for i := 0; i < count; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			_, err := s.compareAndSwap(
				"resource:A",
				0,
				json.RawMessage(`1`),
			)

			results <- err
		}()
	}

	wg.Wait()
	close(results)

	committed := 0

	for err := range results {
		if err == nil {
			committed++
		} else if !errors.Is(err, ErrStoreBusy) &&
			!errors.Is(err, ErrRevisionMismatch) {
			t.Fatal(err)
		}
	}

	if committed != 1 {
		t.Fatalf("expected one commit: %d", committed)
	}
}

func TestV269RestartReadback(t *testing.T) {
	directory := t.TempDir()

	first, err := newResourceStateStore(directory)
	if err != nil {
		t.Fatal(err)
	}

	committed, err := first.compareAndSwap(
		"resource:A", 0, json.RawMessage(`42`),
	)
	if err != nil {
		t.Fatal(err)
	}

	second, err := newResourceStateStore(directory)
	if err != nil {
		t.Fatal(err)
	}

	restored, err := second.read("resource:A")
	if err != nil {
		t.Fatal(err)
	}

	if restored.Digest != committed.Digest {
		t.Fatal("restart changed committed state")
	}
}

func TestV269CorruptionIsolation(t *testing.T) {
	s := v269Store(t)

	_, err := s.compareAndSwap(
		"resource:A", 0, json.RawMessage(`1`),
	)
	if err != nil {
		t.Fatal(err)
	}

	path, err := s.path("resource:A")
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(
		path, []byte(`{"corrupt":true}`), 0600,
	); err != nil {
		t.Fatal(err)
	}

	_, err = s.read("resource:A")

	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("corruption not detected: %v", err)
	}

	_, err = s.compareAndSwap(
		"resource:A", 1, json.RawMessage(`2`),
	)

	if !errors.Is(err, ErrCorrupt) {
		t.Fatal("corrupt resource was overwritten")
	}

	_, err = s.compareAndSwap(
		"resource:B", 0, json.RawMessage(`3`),
	)
	if err != nil {
		t.Fatal("corruption spread to unrelated resource")
	}
}

func TestV269InvalidPayload(t *testing.T) {
	s := v269Store(t)

	_, err := s.compareAndSwap(
		"resource:A", 0, json.RawMessage(`{broken`),
	)

	if !errors.Is(err, ErrInvalidRequest) {
		t.Fatal("invalid payload accepted")
	}

	_, err = s.read("resource:A")

	if !errors.Is(err, ErrResourceNotFound) {
		t.Fatal("invalid payload created state")
	}
}

func TestV269ConcurrentReadback(t *testing.T) {
	s := v269Store(t)

	_, err := s.compareAndSwap(
		"resource:A", 0, json.RawMessage(`0`),
	)
	if err != nil {
		t.Fatal(err)
	}

	results := make(chan error, 8)
	var wg sync.WaitGroup

	for i := 0; i < 8; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for j := 0; j < 50; j++ {
				if _, err := s.read("resource:A"); err != nil {
					results <- err
					return
				}
			}

			results <- nil
		}()
	}

	for i := int64(1); i <= 20; i++ {
		_, err := s.compareAndSwap(
			"resource:A",
			i,
			json.RawMessage(fmt.Sprintf("%d", i)),
		)
		if err != nil {
			t.Fatal(err)
		}
	}

	wg.Wait()
	close(results)

	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
}
