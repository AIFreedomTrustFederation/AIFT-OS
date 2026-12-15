package modulectl

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
)

func TestULPInstallAuthorizedAndDenied(t *testing.T) {
	root := t.TempDir()
	store, err := monolithic0de.Open(filepath.Join(root, "leases"), nil)
	if err != nil {
		t.Fatal(err)
	}
	lease, _, err := store.Acquire(monolithic0de.AcquireRequest{
		Holder: "hermes", Scope: "module/svc/install", Revision: "1.0.0", TTL: 600 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, root)
	spec.Version = "1.0.0"
	spec.ID = "svc"
	m, err := New(spec, root, &ULPAuthorizer{Store: store, Holder: "hermes", Scope: lease.Scope, LeaseID: lease.ID, Fencing: lease.Fencing, Revision: lease.Revision, Operations: []string{"install"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(); err != nil {
		t.Fatalf("ULP-authorized install: %v", err)
	}
	st, _ := m.Inspect()
	if st.Phase != "installed" {
		t.Fatalf("phase = %s", st.Phase)
	}

	// A lease bound to the old revision must not authorize the next mutation.
	store2, err := monolithic0de.Open(filepath.Join(root, "leases2"), nil)
	if err != nil {
		t.Fatal(err)
	}
	oldLease, _, err := store2.Acquire(monolithic0de.AcquireRequest{
		Holder: "hermes", Scope: "module/svc/configure", Revision: "2.0.0", TTL: 600 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	denied, err := New(spec, root, &ULPAuthorizer{Store: store2, Holder: "hermes", Scope: oldLease.Scope, LeaseID: oldLease.ID, Fencing: oldLease.Fencing, Revision: oldLease.Revision, Operations: []string{"configure"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := denied.Configure(); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("stale revision install/configure error = %v, want ErrUnauthorized", err)
	}
}
