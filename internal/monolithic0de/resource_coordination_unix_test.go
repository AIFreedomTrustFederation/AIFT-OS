//go:build unix

package monolithic0de

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestV268IndependentResources(t *testing.T) {
	c, err := newResourceCoordinator(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	releaseA, err := c.acquire(
		context.Background(),
		"repo:AIFT-OS",
	)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseA()

	resources := []string{
		"repo:AIFT-Genesis",
		"repo:AI-Freedom-Trust",
		"service:FractalHub",
		"service:FIAM",
	}

	for _, resource := range resources {
		release, err := c.tryAcquire(resource)
		if err != nil {
			t.Fatalf(
				"unrelated resource blocked: %s: %v",
				resource, err,
			)
		}
		release()
	}
}

func TestV268SameResourceExclusion(t *testing.T) {
	directory := t.TempDir()

	a, err := newResourceCoordinator(directory)
	if err != nil {
		t.Fatal(err)
	}

	b, err := newResourceCoordinator(directory)
	if err != nil {
		t.Fatal(err)
	}

	release, err := a.tryAcquire("repo:AIFT-OS")
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	second, err := b.tryAcquire("repo:AIFT-OS")

	if second != nil {
		second()
	}

	if !errors.Is(err, ErrStoreBusy) {
		t.Fatalf("expected contention: %v", err)
	}

	release()

	second, err = b.tryAcquire("repo:AIFT-OS")
	if err != nil {
		t.Fatal(err)
	}
	second()
}

func TestV268CancellationIsolation(t *testing.T) {
	c, err := newResourceCoordinator(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	release, err := c.tryAcquire("resource:A")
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
		unlock, err := c.acquire(ctx, "resource:A")
		if unlock != nil {
			unlock()
		}
		done <- err
	}()

	select {
	case err := <-done:
		t.Fatalf("unexpected acquisition: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	independent, err := c.tryAcquire("resource:B")
	if err != nil {
		t.Fatal("unrelated resource blocked:", err)
	}
	independent()

	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation failed")
	}

	second, err := c.tryAcquire("resource:A")
	if second != nil {
		second()
	}

	if !errors.Is(err, ErrStoreBusy) {
		t.Fatal("cancellation affected existing owner")
	}
}

func TestV268ParallelResources(t *testing.T) {
	c, err := newResourceCoordinator(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	const count = 32

	acquired := make(chan error, count)
	releaseAll := make(chan struct{})

	var wg sync.WaitGroup
	defer wg.Wait()
	defer close(releaseAll)

	for i := 0; i < count; i++ {
		wg.Add(1)

		go func(i int) {
			defer wg.Done()

			release, err := c.tryAcquire(
				fmt.Sprintf("resource:%d", i),
			)

			acquired <- err

			if err == nil {
				defer release()
				<-releaseAll
			}
		}(i)
	}

	for i := 0; i < count; i++ {
		select {
		case err := <-acquired:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("independent acquisition stalled")
		}
	}
}

func TestV268IdempotentRelease(t *testing.T) {
	c, err := newResourceCoordinator(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	first, err := c.tryAcquire("resource:A")
	if err != nil {
		t.Fatal(err)
	}

	first()

	second, err := c.tryAcquire("resource:A")
	if err != nil {
		t.Fatal(err)
	}
	defer second()

	// An old release function must not release
	// a newer resource owner.
	first()

	third, err := c.tryAcquire("resource:A")
	if third != nil {
		third()
	}

	if !errors.Is(err, ErrStoreBusy) {
		t.Fatal("stale release affected current owner")
	}
}

func TestV268NoMandatoryDeadline(t *testing.T) {
	c, err := newResourceCoordinator(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()

	if _, exists := ctx.Deadline(); exists {
		t.Fatal("unexpected deadline")
	}

	release, err := c.acquire(ctx, "resource:A")
	if err != nil {
		t.Fatal(err)
	}

	release()
}

func TestV268ResourceIdentity(t *testing.T) {
	c, err := newResourceCoordinator(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	a, err := c.resourcePath("repo:A")
	if err != nil {
		t.Fatal(err)
	}

	b, err := c.resourcePath("repo:B")
	if err != nil {
		t.Fatal(err)
	}

	again, err := c.resourcePath("repo:A")
	if err != nil {
		t.Fatal(err)
	}

	if a == b || a != again {
		t.Fatal("resource identity mapping failed")
	}

	for _, invalid := range []string{
		"",
		" resource:A",
		"resource:A ",
		"resource:\x00A",
	} {
		if _, err := c.resourcePath(invalid); err == nil {
			t.Fatalf("invalid identity accepted: %q", invalid)
		}
	}
}
