package modulectl

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
)

func TestLifecycleEventsDurableThroughNervous(t *testing.T) {
	root, _, oldSpec, newSpec, _ := transactionFixture(t)
	store, err := nervous.Open(filepath.Join(root, "nervous"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := store.RegisterNode(nervous.Node{
		ID:           "modulectl-producer",
		KeyID:        strings.Repeat("ab", 32),
		Capabilities: []nervous.Capability{{Name: "lifecycle", Version: "1.0.0"}},
		Status:       "active",
		RegisteredAt: now,
	}, now); err != nil {
		t.Fatal(err)
	}
	outbox, err := nervous.OpenOutbox(filepath.Join(root, "outbox"), 5)
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(oldSpec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	m.SetEventSink(outbox, func(e nervous.Envelope) error {
		_, err := store.Publish(e, time.Now().UTC())
		return err
	})
	for _, op := range []func() error{
		func() error { _, err := m.Install(); return err },
		func() error { _, err := m.Configure(); return err },
		func() error { _, err := m.Initialize(); return err },
		func() error { _, err := m.Start(); return err },
	} {
		if err := op(); err != nil {
			t.Fatalf("lifecycle operation: %v", err)
		}
	}
	stats, err := outbox.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.Pending != 0 || stats.Published < 4 {
		t.Fatalf("outbox stats = %+v; want 4+ published and 0 pending", stats)
	}
	if _, err := m.Upgrade(newSpec, UpgradeOptions{RollbackOnFailure: true}); err != nil {
		t.Fatalf("transaction upgrade with events: %v", err)
	}
	summary, err := store.Summary(now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if summary.Events < 5 {
		t.Fatalf("nervous events = %d; want at least 5 including upgrade", summary.Events)
	}
}

func TestLifecycleDenialIsDurable(t *testing.T) {
	root, _, oldSpec, _, _ := transactionFixture(t)
	store, err := nervous.Open(filepath.Join(root, "nervous"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := store.RegisterNode(nervous.Node{
		ID:           "modulectl-producer",
		KeyID:        strings.Repeat("cd", 32),
		Capabilities: []nervous.Capability{{Name: "lifecycle", Version: "1.0.0"}},
		Status:       "active",
		RegisteredAt: now,
	}, now); err != nil {
		t.Fatal(err)
	}
	outbox, err := nervous.OpenOutbox(filepath.Join(root, "outbox"), 5)
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(oldSpec, root, StaticAuthorizer(func(Mutation) error { return ErrUnauthorized }))
	if err != nil {
		t.Fatal(err)
	}
	m.SetEventSink(outbox, func(e nervous.Envelope) error {
		_, err := store.Publish(e, time.Now().UTC())
		return err
	})
	if _, err := m.Install(); err == nil {
		t.Fatal("denied install succeeded")
	}
	stats, err := outbox.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.Pending != 0 || stats.Published != 1 {
		t.Fatalf("denial outbox stats = %+v; want one published denial", stats)
	}
}

func TestLifecycleEventPublishFailureBlocksAndRecovers(t *testing.T) {
	root, _, oldSpec, newSpec, _ := transactionFixture(t)
	store, err := nervous.Open(filepath.Join(root, "nervous"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := store.RegisterNode(nervous.Node{
		ID:           "modulectl-producer",
		KeyID:        strings.Repeat("ab", 32),
		Capabilities: []nervous.Capability{{Name: "lifecycle", Version: "1.0.0"}},
		Status:       "active",
		RegisteredAt: now,
	}, now); err != nil {
		t.Fatal(err)
	}
	outbox, err := nervous.OpenOutbox(filepath.Join(root, "outbox"), 5)
	if err != nil {
		t.Fatal(err)
	}
	failPublish := false
	publish := func(e nervous.Envelope) error {
		if failPublish {
			return fmt.Errorf("broker unavailable")
		}
		_, err := store.Publish(e, time.Now().UTC())
		return err
	}
	m, err := New(oldSpec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	m.SetEventSink(outbox, publish)
	for _, op := range []func() error{
		func() error { _, err := m.Install(); return err },
		func() error { _, err := m.Configure(); return err },
		func() error { _, err := m.Initialize(); return err },
		func() error { _, err := m.Start(); return err },
	} {
		if err := op(); err != nil {
			t.Fatalf("setup: %v", err)
		}
	}
	failPublish = true
	if _, err := m.Upgrade(newSpec, UpgradeOptions{RollbackOnFailure: true}); err == nil {
		t.Fatal("upgrade committed without a durable event")
	}
	st, err := m.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != "1.0.0" {
		t.Fatalf("failed event publish changed version to %s", st.Version)
	}
	stats, err := outbox.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.Pending == 0 {
		t.Fatalf("failed publish left no durable outbox record: %+v", stats)
	}
	failPublish = false
	// Retire the failed publish backoff before retrying.
	if _, err := outbox.Drain(func(e nervous.Envelope) error {
		_, err := store.Publish(e, time.Now().UTC())
		return err
	}, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Upgrade(newSpec, UpgradeOptions{RollbackOnFailure: true}); err != nil {
		t.Fatalf("recovered upgrade: %v", err)
	}
	stats, err = outbox.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.Pending != 0 || stats.Published < 5 {
		t.Fatalf("recovered outbox stats = %+v", stats)
	}
	st, _ = m.Inspect()
	if st.Version != "2.0.0" {
		t.Fatalf("recovered version = %s", st.Version)
	}
}

func TestTransactionLockExcludesConcurrentHolder(t *testing.T) {
	root, _, oldSpec, _, _ := transactionFixture(t)
	m, err := New(oldSpec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	first, err := m.lockTransaction("grant-concurrent")
	if err != nil {
		t.Fatal(err)
	}
	defer unlockTransaction(first)
	if _, err := m.lockTransaction("grant-concurrent"); err == nil {
		t.Fatal("second transaction acquired the same grant lock")
	} else if !errors.Is(err, ErrTransactionInProgress) {
		t.Fatalf("second lock error = %v; want ErrTransactionInProgress", err)
	}
	if _, err := m.lockTransaction("grant-other"); err != nil {
		t.Fatalf("unrelated grant lock = %v", err)
	}
}
