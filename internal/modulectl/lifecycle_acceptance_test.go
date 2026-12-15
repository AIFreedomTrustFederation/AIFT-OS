package modulectl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEndToEndLifecycleAcceptance(t *testing.T) {
	root := t.TempDir()
	pidFile := filepath.Join(root, "svc.pid")
	health := "test ! -f " + pidFile + " || kill -0 $(cat " + pidFile + ")"
	start := "echo $$ > " + pidFile + "; trap 'exit 0' TERM; while :; do sleep 1; done"

	depSpec := Spec{Schema: Schema, ID: "dep", Name: "Dependency", Version: "1.0.0", Binary: "/bin/true", Health: "true", StateDir: filepath.Join(root, "dep-state"), Config: map[string]string{"state_dir": filepath.Join(root, "dep-state")}}
	dep, err := New(depSpec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dep.Install(); err != nil {
		t.Fatalf("discover/install dependency: %v", err)
	}
	if _, err := dep.Configure(); err != nil {
		t.Fatalf("configure dependency: %v", err)
	}
	if _, err := dep.Initialize(); err != nil {
		t.Fatalf("initialize dependency: %v", err)
	}

	svcSpec := Spec{Schema: Schema, ID: "svc", Name: "Service", Version: "1.0.0", Binary: "/bin/true", Start: start, Health: health, StateDir: filepath.Join(root, "svc-state"), Config: map[string]string{"state_dir": filepath.Join(root, "svc-state")}, Requires: map[string]string{"dep": "1.0.0"}}
	m, err := New(svcSpec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := m.Stop(); err != nil && !strings.Contains(err.Error(), "stopped") {
			t.Logf("cleanup stop: %v", err)
		}
	})

	// Discover/resolve/install/configure/initialize/start/inspect/diagnose.
	st, err := m.Install()
	if err != nil {
		t.Fatalf("install service: %v", err)
	}
	if st.Phase != "installed" {
		t.Fatalf("install phase = %s", st.Phase)
	}
	if _, err := m.Configure(); err != nil {
		t.Fatalf("configure service: %v", err)
	}
	if _, err := m.Initialize(); err != nil {
		t.Fatalf("initialize service: %v", err)
	}
	if _, err := m.Start(); err != nil {
		t.Fatalf("start service: %v", err)
	}
	d, err := m.Diagnose()
	if err != nil || !d.OK {
		t.Fatalf("diagnose running service: %+v err=%v", d, err)
	}
	if _, err := m.Restart(); err != nil {
		t.Fatalf("restart: %v", err)
	}
	if _, err := m.Stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if _, err := m.Start(); err != nil {
		t.Fatalf("restart after stop: %v", err)
	}

	// Backup, upgrade and restore.
	backup, err := m.createBackup("pre-upgrade")
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	v2 := svcSpec
	v2.Version = "2.0.0"
	if _, err := m.Upgrade(v2, UpgradeOptions{RollbackOnFailure: true}); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	st, err = m.Restore(backup.Path, RestoreOptions{Start: true})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if st.Version != "1.0.0" || st.Phase != "running" {
		t.Fatalf("restored service = %+v", st)
	}

	// Interrupted recovery from the recorded backup.
	if _, err := m.withState("simulate", false, func(st *State) error {
		st.Phase = "recovering"
		st.Backup = backup.Path
		st.LastError = "interrupted"
		return nil
	}); err != nil {
		t.Fatalf("simulate interruption: %v", err)
	}
	st, err = m.Recover(RecoverOptions{Start: true})
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if st.Version != "1.0.0" || st.Phase != "running" {
		t.Fatalf("recovered service = %+v", st)
	}

	// Safe removal is blocked by a dependent, then completes after the
	// dependent is removed; persistent data is preserved.
	depSvc := svcSpec
	depSvc.ID = "consumer"
	depSvc.Version = "1.0.0"
	depSvc.Start = ""
	depSvc.Health = "true"
	depSvc.StateDir = filepath.Join(root, "consumer-state")
	depSvc.Config["state_dir"] = depSvc.StateDir
	depSvc.Requires = map[string]string{"svc": "1.0.0"}
	consumer, err := New(depSvc, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := consumer.Install(); err != nil {
		t.Fatalf("install consumer: %v", err)
	}
	if _, err := consumer.Configure(); err != nil {
		t.Fatalf("configure consumer: %v", err)
	}
	if _, err := consumer.Initialize(); err != nil {
		t.Fatalf("initialize consumer: %v", err)
	}
	if _, err := m.Remove(RemoveOptions{}); err == nil || !strings.Contains(err.Error(), "required by") {
		t.Fatalf("remove with dependent error = %v", err)
	}
	if _, err := consumer.Remove(RemoveOptions{}); err != nil {
		t.Fatalf("remove consumer: %v", err)
	}
	st, err = m.Remove(RemoveOptions{})
	if err != nil {
		t.Fatalf("remove service: %v", err)
	}
	if st.Phase != "removed" {
		t.Fatalf("service phase = %s", st.Phase)
	}
	if _, err := os.Stat(filepath.Join(m.ModuleDir, "preserved")); err != nil {
		t.Fatalf("preserved data missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(m.ModuleDir, "backups")); err != nil {
		t.Fatalf("backups missing: %v", err)
	}
}
