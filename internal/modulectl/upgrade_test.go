package modulectl

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func upgradeSpec(t *testing.T, root, version, health string) Spec {
	t.Helper()
	pid := filepath.Join(root, "worker.pid")
	start := "echo $$ > " + pid + "; trap 'exit 0' TERM; while :; do sleep 1; done"
	return Spec{
		Schema:   Schema,
		ID:       "svc",
		Name:     "Service",
		Version:  version,
		Binary:   "/bin/true",
		Start:    start,
		Health:   health,
		StateDir: filepath.Join(root, "state"),
		Config:   map[string]string{"state_dir": filepath.Join(root, "state")},
	}
}

func initializeUpgrade(t *testing.T, m *Manager) {
	t.Helper()
	if _, err := m.Install(); err != nil {
		t.Fatalf("install: %v", err)
	}
	if _, err := m.Configure(); err != nil {
		t.Fatalf("configure: %v", err)
	}
	if _, err := m.Initialize(); err != nil {
		t.Fatalf("initialize: %v", err)
	}
}

func backupDirs(t *testing.T, m *Manager) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(m.ModuleDir, "backups"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, filepath.Join(m.ModuleDir, "backups", e.Name()))
		}
	}
	sort.Strings(out)
	return out
}

func TestUpgradeSuccessAndBackup(t *testing.T) {
	root := t.TempDir()
	oldSpec := upgradeSpec(t, root, "1.0.0", "test ! -f "+filepath.Join(root, "worker.pid")+" || kill -0 $(cat "+filepath.Join(root, "worker.pid")+")")
	m, err := New(oldSpec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	initializeUpgrade(t, m)
	if _, err := m.Start(); err != nil {
		t.Fatalf("start old: %v", err)
	}
	t.Cleanup(func() {
		if _, err := m.Stop(); err != nil {
			t.Logf("cleanup stop: %v", err)
		}
	})
	newSpec := upgradeSpec(t, root, "2.0.0", oldSpec.Health)
	st, err := m.Upgrade(newSpec, UpgradeOptions{RollbackOnFailure: true})
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	if st.Version != "2.0.0" || st.Phase != "running" {
		t.Fatalf("upgraded state = %+v", st)
	}
	dirs := backupDirs(t, m)
	if len(dirs) != 1 {
		t.Fatalf("expected one pre-upgrade backup, got %d", len(dirs))
	}
	if _, err := verifyBackup(dirs[0]); err != nil {
		t.Fatalf("verify backup: %v", err)
	}
	d, err := m.Diagnose()
	if err != nil || !d.OK {
		t.Fatalf("post-upgrade diagnose: %+v err=%v", d, err)
	}
}

func TestUpgradeRollsBackOnFailedHealth(t *testing.T) {
	root := t.TempDir()
	oldSpec := upgradeSpec(t, root, "1.0.0", "test ! -f "+filepath.Join(root, "worker.pid")+" || kill -0 $(cat "+filepath.Join(root, "worker.pid")+")")
	m, err := New(oldSpec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	initializeUpgrade(t, m)
	if _, err := m.Start(); err != nil {
		t.Fatalf("start old: %v", err)
	}
	before := backupDirs(t, m)
	newSpec := upgradeSpec(t, root, "2.0.0", "false")
	if _, err := m.Upgrade(newSpec, UpgradeOptions{RollbackOnFailure: true}); err == nil {
		t.Fatalf("upgrade accepted failing health")
	}
	st, _ := m.Inspect()
	if pidData, err := os.ReadFile(filepath.Join(root, "worker.pid")); err == nil {
		t.Logf("rolled back pid=%d pidfile=%q", st.PID, string(pidData))
	}
	if st.Version != "1.0.0" || st.Phase != "running" {
		t.Fatalf("rollback did not restore old healthy revision: %+v", st)
	}
	d, err := m.Diagnose()
	if err != nil || !d.OK {
		t.Fatalf("rolled-back module not healthy: %+v err=%v", d, err)
	}
	after := backupDirs(t, m)
	if len(after) != len(before)+1 {
		t.Fatalf("expected pre-upgrade backup, got %d", len(after))
	}
}

func TestUpgradePreHealthFailureNoChanges(t *testing.T) {
	root := t.TempDir()
	oldSpec := upgradeSpec(t, root, "1.0.0", "test ! -f "+filepath.Join(root, "worker.pid")+" || kill -0 $(cat "+filepath.Join(root, "worker.pid")+")")
	m, err := New(oldSpec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	initializeUpgrade(t, m)
	if _, err := m.Start(); err != nil {
		t.Fatalf("start old: %v", err)
	}
	t.Cleanup(func() {
		if _, err := m.Stop(); err != nil {
			t.Logf("cleanup stop: %v", err)
		}
	})
	beforeBackups := backupDirs(t, m)
	m.Spec.Health = "false"
	newSpec := upgradeSpec(t, root, "2.0.0", oldSpec.Health)
	if _, err := m.Upgrade(newSpec, UpgradeOptions{RollbackOnFailure: true}); err == nil {
		t.Fatalf("upgrade accepted unhealthy old revision")
	}
	st, _ := m.Inspect()
	if st.Version != "1.0.0" || st.Phase != "running" {
		t.Fatalf("pre-health failure changed state: %+v", st)
	}
	if after := backupDirs(t, m); len(after) != len(beforeBackups) {
		t.Fatalf("pre-health failure created backup")
	}
}

func TestUpgradeRequiresAuthorization(t *testing.T) {
	root := t.TempDir()
	oldSpec := upgradeSpec(t, root, "1.0.0", "test ! -f "+filepath.Join(root, "worker.pid")+" || kill -0 $(cat "+filepath.Join(root, "worker.pid")+")")
	allowSetup := StaticAuthorizer(func(mu Mutation) error {
		switch mu.Operation {
		case "install", "configure", "initialize", "start", "stop", "backup", "rollback":
			return nil
		}
		return ErrUnauthorized
	})
	m, err := New(oldSpec, root, allowSetup)
	if err != nil {
		t.Fatal(err)
	}
	initializeUpgrade(t, m)
	if _, err := m.Start(); err != nil {
		t.Fatalf("start old: %v", err)
	}
	t.Cleanup(func() {
		if _, err := m.Stop(); err != nil {
			t.Logf("cleanup stop: %v", err)
		}
	})
	newSpec := upgradeSpec(t, root, "2.0.0", oldSpec.Health)
	if _, err := m.Upgrade(newSpec, UpgradeOptions{RollbackOnFailure: true}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("upgrade error = %v, want ErrUnauthorized", err)
	}
	st, _ := m.Inspect()
	if st.Version != "1.0.0" || st.Phase != "running" {
		t.Fatalf("unauthorized upgrade changed state: %+v", st)
	}
}

func TestUpgradeRejectsBadDigest(t *testing.T) {
	root := t.TempDir()
	oldSpec := upgradeSpec(t, root, "1.0.0", "true")
	m, err := New(oldSpec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	initializeUpgrade(t, m)
	newSpec := upgradeSpec(t, root, "2.0.0", "true")
	newSpec.Digest = "sha256:" + strings.Repeat("a", 64)
	if _, err := m.Upgrade(newSpec, UpgradeOptions{RollbackOnFailure: true}); err == nil {
		t.Fatalf("upgrade accepted bad artifact digest")
	}
	st, _ := m.Inspect()
	if st.Version != "1.0.0" {
		t.Fatalf("bad digest upgrade changed version: %+v", st)
	}
}
