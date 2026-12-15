package modulectl

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestUpgradeDeniesBeforeBackupOrStaging(t *testing.T) {
	root := t.TempDir()
	spec := testSpec(t, root)
	m, err := New(spec, root, StaticAuthorizer(func(Mutation) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(m.StatePath)
	if err != nil {
		t.Fatal(err)
	}
	m.Authorizer = nil
	target := spec
	target.Version = "2.0.0"
	if _, err := m.Upgrade(target, UpgradeOptions{RollbackOnFailure: true}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("unauthorized upgrade: %v", err)
	}
	if _, err := os.Stat(filepath.Join(m.ModuleDir, "backups")); !os.IsNotExist(err) {
		t.Fatalf("unauthorized upgrade created backup directory: %v", err)
	}
	after, err := os.ReadFile(m.StatePath)
	if err != nil || string(before) != string(after) {
		t.Fatalf("unauthorized upgrade changed state: %v", err)
	}
}

func TestInterruptedRemoveRequiresCurrentAuthorization(t *testing.T) {
	root := t.TempDir()
	spec := testSpec(t, root)
	m, err := New(spec, root, StaticAuthorizer(func(Mutation) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply("fixture-interrupted-removal", func(st *State) error {
		st.Phase = "removed"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m.Authorizer = nil
	if _, err := m.Remove(RemoveOptions{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("interrupted removal accepted absent authorization: %v", err)
	}
	if _, err := os.Stat(m.SpecPath); err != nil {
		t.Fatalf("unauthorized cleanup removed spec: %v", err)
	}
}
