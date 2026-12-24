//go:build unix

package monolithic0de

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestV267CanceledBeforeAcquisition(t *testing.T) {
	s := &Store{
		lockPath: filepath.Join(t.TempDir(), "lock"),
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := s.lockContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}

	if s.lockFile != nil {
		t.Fatal("canceled acquisition retained lock")
	}

	if err := s.tryLock(); err != nil {
		t.Fatal(err)
	}
	s.unlock()
}

func TestV267ContendedCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	holder := &Store{lockPath: path}
	waiter := &Store{lockPath: path}

	if err := holder.lock(); err != nil {
		t.Fatal(err)
	}
	defer holder.unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)

	go func() {
		err := waiter.lockContext(ctx)
		if err == nil {
			waiter.unlock()
		}
		done <- err
	}()

	select {
	case err := <-done:
		t.Fatalf("unexpected early completion: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation did not release waiter")
	}

	holder.unlock()

	if err := waiter.tryLock(); err != nil {
		t.Fatal(err)
	}
	waiter.unlock()
}

func TestV267SharedCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	holder := &Store{lockPath: path}
	reader := &Store{lockPath: path}

	if err := holder.lock(); err != nil {
		t.Fatal(err)
	}
	defer holder.unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)

	go func() {
		release, err := reader.sharedReadLockContext(ctx)
		if err == nil {
			release()
		}
		done <- err
	}()

	select {
	case err := <-done:
		t.Fatalf("unexpected early completion: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shared cancellation failed")
	}
}

func TestV267NoMandatoryDeadline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	a := &Store{lockPath: path}
	b := &Store{lockPath: path}

	ctx := context.Background()

	if _, exists := ctx.Deadline(); exists {
		t.Fatal("unexpected deadline")
	}

	releaseA, err := a.sharedReadLockContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseA()

	releaseB, err := b.sharedReadLockContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseB()

	if err := b.tryLock(); !errors.Is(err, ErrStoreBusy) {
		if err == nil {
			b.unlock()
		}
		t.Fatalf("writer exclusion failed: %v", err)
	}
}
