package modulectl

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func removeSetup(t *testing.T) (string, *Manager) {
	t.Helper()
	root := t.TempDir()
	spec := upgradeSpec(t, root, "1.0.0", "test ! -f "+filepath.Join(root, "worker.pid")+" || kill -0 $(cat "+filepath.Join(root, "worker.pid")+")")
	m, err := New(spec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	initializeUpgrade(t, m)
	if _, err := m.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := os.WriteFile(filepath.Join(m.stateDir(), "marker.txt"), []byte("persistent"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.createBackup("pre-removal"); err != nil {
		t.Fatalf("pre-removal backup: %v", err)
	}
	return root, m
}

func TestRemoveRequiresAuthorization(t *testing.T) {
	root, m := removeSetup(t)
	denyRemove := StaticAuthorizer(func(mu Mutation) error {
		switch mu.Operation {
		case "install", "configure", "initialize", "start", "stop":
			return nil
		}
		return ErrUnauthorized
	})
	restricted, err := New(m.Spec, root, denyRemove)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restricted.Remove(RemoveOptions{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("remove error = %v, want ErrUnauthorized", err)
	}
	st, _ := restricted.Inspect()
	if st.Phase != "running" || st.Version != "1.0.0" {
		t.Fatalf("unauthorized remove changed state: %+v", st)
	}
}

func TestRemoveStopsAndPreservesData(t *testing.T) {
	root, m := removeSetup(t)
	st, err := m.Remove(RemoveOptions{})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if st.Phase != "removed" || st.PID != 0 {
		t.Fatalf("removed state = %+v", st)
	}
	if _, err := os.Stat(filepath.Join(m.ModuleDir, "install")); !os.IsNotExist(err) {
		t.Fatalf("install directory still present: %v", err)
	}
	if _, err := os.Stat(m.SpecPath); !os.IsNotExist(err) {
		t.Fatalf("spec still present: %v", err)
	}
	matches, _ := filepath.Glob(filepath.Join(m.ModuleDir, "preserved", "*", "marker.txt"))
	if len(matches) != 1 {
		t.Fatalf("preserved state data not found: %v", matches)
	}
	if _, err := os.Stat(filepath.Join(m.ModuleDir, "backups")); err != nil {
		t.Fatalf("backups should be preserved: %v", err)
	}
	recordData, err := os.ReadFile(filepath.Join(m.ModuleDir, "removal.json"))
	if err != nil || !strings.Contains(string(recordData), `"module_id": "svc"`) {
		t.Fatalf("removal record missing: %v", err)
	}
	reopened, err := New(m.Spec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Install(); !errors.Is(err, ErrRemoved) {
		t.Fatalf("reinstall after removal error = %v, want ErrRemoved", err)
	}
}

func TestRemoveBlockedByDependent(t *testing.T) {
	root, m := removeSetup(t)
	depSpec := upgradeSpec(t, root, "1.0.0", "true")
	depSpec.ID = "dependent"
	depSpec.StateDir = filepath.Join(root, "dependent-state")
	depSpec.Config["state_dir"] = depSpec.StateDir
	depSpec.Requires = map[string]string{"svc": "1.0.0"}
	dep, err := New(depSpec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dep.Install(); err != nil {
		t.Fatalf("install dependent: %v", err)
	}
	if _, err := dep.Configure(); err != nil {
		t.Fatalf("configure dependent: %v", err)
	}
	if _, err := dep.Initialize(); err != nil {
		t.Fatalf("initialize dependent: %v", err)
	}
	if _, err := m.Remove(RemoveOptions{}); err == nil || !strings.Contains(err.Error(), "required by") {
		t.Fatalf("remove dependent target error = %v", err)
	}
	st, _ := m.Inspect()
	if st.Phase == "removed" {
		t.Fatalf("target removed despite dependent")
	}
}

func TestRemoveExplicitDataDeletion(t *testing.T) {
	_, m := removeSetup(t)
	st, err := m.Remove(RemoveOptions{DeletePersistentData: true})
	if err != nil {
		t.Fatalf("remove with data deletion: %v", err)
	}
	if st.Phase != "removed" {
		t.Fatalf("phase = %s", st.Phase)
	}
	if _, err := os.Stat(m.stateDir()); !os.IsNotExist(err) {
		t.Fatalf("persistent data still present: %v", err)
	}
	if _, err := os.Stat(filepath.Join(m.ModuleDir, "backups")); err != nil {
		t.Fatalf("backups should be retained: %v", err)
	}
	recordData, _ := os.ReadFile(filepath.Join(m.ModuleDir, "removal.json"))
	if !strings.Contains(string(recordData), "\"deleted_persistent_data\": true") {
		t.Fatalf("removal record does not show deletion: %s", recordData)
	}
}

func TestRemoveDeniedDataDeletion(t *testing.T) {
	root, m := removeSetup(t)
	allowRemove := StaticAuthorizer(func(mu Mutation) error {
		if mu.Operation == "remove" {
			return nil
		}
		return ErrUnauthorized
	})
	restricted, err := New(m.Spec, root, allowRemove)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restricted.Remove(RemoveOptions{DeletePersistentData: true}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("remove-data error = %v, want ErrUnauthorized", err)
	}
	if _, err := os.Stat(filepath.Join(m.stateDir(), "marker.txt")); err != nil {
		t.Fatalf("data deleted despite missing authorization: %v", err)
	}
	st, _ := restricted.Inspect()
	if st.Phase == "removed" {
		t.Fatalf("module removed despite missing remove-data authorization")
	}
}

func TestRemoveInterruptedCompletion(t *testing.T) {
	_, m := removeSetup(t)
	if _, err := m.withState("simulate", false, func(st *State) error {
		st.Phase = "removed"
		st.PID = 0
		st.LastError = "interrupted removal"
		return nil
	}); err != nil {
		t.Fatalf("simulate interrupted removal: %v", err)
	}
	st, err := m.Remove(RemoveOptions{})
	if err != nil {
		t.Fatalf("complete interrupted removal: %v", err)
	}
	if st.Phase != "removed" {
		t.Fatalf("phase = %s", st.Phase)
	}
	if _, err := os.Stat(filepath.Join(m.ModuleDir, "install")); !os.IsNotExist(err) {
		t.Fatalf("install not cleaned up: %v", err)
	}
	matches, _ := filepath.Glob(filepath.Join(m.ModuleDir, "preserved", "*", "marker.txt"))
	if len(matches) != 1 {
		t.Fatalf("interrupted removal did not preserve data: %v", matches)
	}
}
