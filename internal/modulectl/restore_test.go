package modulectl

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func restoreTestSetup(t *testing.T) (string, *Manager, string) {
	t.Helper()
	root := t.TempDir()
	oldSpec := upgradeSpec(t, root, "1.0.0", "test ! -f "+filepath.Join(root, "worker.pid")+" || kill -0 $(cat "+filepath.Join(root, "worker.pid")+")")
	m, err := New(oldSpec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	initializeUpgrade(t, m)
	if err := os.WriteFile(filepath.Join(m.stateDir(), "marker.txt"), []byte("persistent-state"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(); err != nil {
		t.Fatalf("start old: %v", err)
	}
	backup, err := m.createBackup("pre-upgrade")
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	return root, m, backup.Path
}

func TestRestoreRestoresPreviousRevision(t *testing.T) {
	root, m, backupPath := restoreTestSetup(t)
	newSpec := upgradeSpec(t, root, "2.0.0", "test ! -f "+filepath.Join(root, "worker.pid")+" || kill -0 $(cat "+filepath.Join(root, "worker.pid")+")")
	if _, err := m.Upgrade(newSpec, UpgradeOptions{RollbackOnFailure: true}); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	st, err := m.Restore(backupPath, RestoreOptions{Start: true})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if st.Version != "1.0.0" || st.Phase != "running" {
		t.Fatalf("restored state = %+v", st)
	}
	d, err := m.Diagnose()
	if err != nil || !d.OK {
		t.Fatalf("restored module not healthy: %+v err=%v", d, err)
	}
	if _, err := os.Stat(filepath.Join(root, m.ID, "backups")); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
}

func TestRestoreRequiresAuthorization(t *testing.T) {
	root, m, backupPath := restoreTestSetup(t)
	denyRestore := StaticAuthorizer(func(mu Mutation) error {
		switch mu.Operation {
		case "install", "configure", "initialize", "start", "stop", "backup", "upgrade":
			return nil
		}
		return ErrUnauthorized
	})
	restricted, err := New(m.Spec, root, denyRestore)
	if err != nil {
		t.Fatal(err)
	}
	newSpec := upgradeSpec(t, root, "2.0.0", "test ! -f "+filepath.Join(root, "worker.pid")+" || kill -0 $(cat "+filepath.Join(root, "worker.pid")+")")
	if _, err := restricted.Upgrade(newSpec, UpgradeOptions{RollbackOnFailure: true}); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	if _, err := restricted.Restore(backupPath, RestoreOptions{Start: true}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("restore error = %v, want ErrUnauthorized", err)
	}
	st, _ := restricted.Inspect()
	if st.Version != "2.0.0" || st.Phase != "running" {
		t.Fatalf("unauthorized restore changed state: %+v", st)
	}
}

func TestRecoverInterruptedRestoration(t *testing.T) {
	root, m, backupPath := restoreTestSetup(t)
	newSpec := upgradeSpec(t, root, "2.0.0", "test ! -f "+filepath.Join(root, "worker.pid")+" || kill -0 $(cat "+filepath.Join(root, "worker.pid")+")")
	if _, err := m.Upgrade(newSpec, UpgradeOptions{RollbackOnFailure: true}); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	// Simulate an interrupted restore: the durable marker points at the
	// previous revision, but the current state is not a valid restored state.
	if _, err := m.withState("simulate", false, func(st *State) error {
		st.Phase = "recovering"
		st.Backup = backupPath
		st.LastError = "interrupted restore"
		return nil
	}); err != nil {
		t.Fatalf("simulate interruption: %v", err)
	}
	st, err := m.Recover(RecoverOptions{Start: true})
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if st.Version != "1.0.0" || st.Phase != "running" {
		t.Fatalf("recovered state = %+v", st)
	}
	d, _ := m.Diagnose()
	if !d.OK {
		t.Fatalf("recovered module not healthy: %+v", d)
	}
}

func TestRestoreDisposableEnvironment(t *testing.T) {
	root1, _, backupPath := restoreTestSetup(t)
	_ = root1
	root2 := t.TempDir()
	oldSpec := upgradeSpec(t, root2, "1.0.0", "test ! -f "+filepath.Join(root2, "worker.pid")+" || kill -0 $(cat "+filepath.Join(root2, "worker.pid")+")")
	m2, err := New(oldSpec, root2, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	initializeUpgrade(t, m2)
	if _, err := m2.Restore(backupPath, RestoreOptions{Start: false}); err != nil {
		t.Fatalf("restore into disposable environment: %v", err)
	}
	st, _ := m2.Inspect()
	if st.Version != "1.0.0" || st.Phase != "stopped" {
		t.Fatalf("restored disposable state = %+v", st)
	}
	data, err := os.ReadFile(filepath.Join(root2, "state", "marker.txt"))
	if err != nil || string(data) != "persistent-state" {
		t.Fatalf("restored state data missing: %q err=%v", data, err)
	}
	if _, err := m2.Start(); err != nil {
		t.Fatalf("start restored disposable: %v", err)
	}
	st, _ = m2.Inspect()
	if st.Phase != "running" {
		t.Fatalf("restored disposable not running: %+v", st)
	}
	d, _ := m2.Diagnose()
	if !d.OK {
		t.Fatalf("restored disposable not healthy: %+v", d)
	}
}
