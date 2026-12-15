package modulectl

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func supervisedSpec(t *testing.T, root, health string) Spec {
	t.Helper()
	pid := filepath.Join(root, "worker.pid")
	start := "echo $$ > " + pid + "; trap 'exit 0' TERM; while :; do sleep 1; done"
	return Spec{
		Schema:   Schema,
		ID:       "worker",
		Name:     "Worker",
		Version:  "1.0.0",
		Binary:   "/bin/true",
		Start:    start,
		Health:   health,
		StateDir: filepath.Join(root, "state"),
		Config:   map[string]string{"state_dir": filepath.Join(root, "state")},
	}
}

func initializeModule(t *testing.T, m *Manager) {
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

func TestStartStopRestartAndDiagnose(t *testing.T) {
	root := t.TempDir()
	spec := supervisedSpec(t, root, "test ! -f "+filepath.Join(root, "worker.pid")+" || kill -0 $(cat "+filepath.Join(root, "worker.pid")+")")
	m, err := New(spec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	initializeModule(t, m)

	st, err := m.Start()
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if st.Phase != "running" || st.PID == 0 {
		t.Fatalf("start state = %+v", st)
	}
	d, err := m.Diagnose()
	if err != nil {
		t.Fatalf("diagnose: %v", err)
	}
	if !d.OK {
		t.Fatalf("diagnose not ok: %+v", d)
	}
	before, _ := os.ReadFile(m.StatePath)
	if _, err := m.Diagnose(); err != nil {
		t.Fatalf("second diagnose: %v", err)
	}
	after, _ := os.ReadFile(m.StatePath)
	if string(before) != string(after) {
		t.Fatalf("diagnose mutated state")
	}

	st, err = m.Stop()
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	if st.Phase != "stopped" || st.PID != 0 {
		t.Fatalf("stop state = %+v", st)
	}
	if _, err := m.Restart(); err != nil {
		t.Fatalf("restart: %v", err)
	}
	st, _ = m.Inspect()
	if st.Phase != "running" {
		t.Fatalf("restart phase = %s", st.Phase)
	}
	if _, err := m.Stop(); err != nil {
		t.Fatalf("final stop: %v", err)
	}
}

func TestStartFailurePersistsFailedAndTerminates(t *testing.T) {
	root := t.TempDir()
	spec := supervisedSpec(t, root, "true")
	m, err := New(spec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	initializeModule(t, m)
	m.Spec.Health = "false"
	if _, err := m.Start(); err == nil {
		t.Fatalf("start accepted failing health")
	}
	st, _ := m.Inspect()
	if st.Phase != "failed" {
		t.Fatalf("phase = %s, want failed", st.Phase)
	}
	if st.PID != 0 {
		t.Fatalf("failed start left PID %d", st.PID)
	}
	d, _ := m.Diagnose()
	if d.OK {
		t.Fatalf("failed module diagnosed ok")
	}
}

func TestStartRequiresInitialized(t *testing.T) {
	root := t.TempDir()
	spec := supervisedSpec(t, root, "true")
	m, err := New(spec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(); err == nil {
		t.Fatalf("start accepted uninitialized module")
	}
	st, _ := m.Inspect()
	if st.Phase != "installed" {
		t.Fatalf("phase = %s, want installed", st.Phase)
	}
}

func TestStartRequiresAuthorization(t *testing.T) {
	root := t.TempDir()
	spec := supervisedSpec(t, root, "true")
	allowInstall := StaticAuthorizer(func(mu Mutation) error {
		if mu.Operation == "install" || mu.Operation == "configure" || mu.Operation == "initialize" {
			return nil
		}
		return ErrUnauthorized
	})
	m, err := New(spec, root, allowInstall)
	if err != nil {
		t.Fatal(err)
	}
	initializeModule(t, m)
	if _, err := m.Start(); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("start error = %v, want ErrUnauthorized", err)
	}
	st, _ := m.Inspect()
	if st.Phase != "initialized" {
		t.Fatalf("denied start changed phase to %s", st.Phase)
	}
}

func TestStartRequiresDependenciesReady(t *testing.T) {
	root := t.TempDir()
	depSpec := testSpec(t, root)
	depSpec.ID = "dep"
	depSpec.StateDir = filepath.Join(root, "dep-state")
	depSpec.Config["state_dir"] = depSpec.StateDir
	depMgr, err := New(depSpec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := depMgr.Install(); err != nil {
		t.Fatal(err)
	}
	// Dep is installed but not initialized; dependent start must be denied.

	spec := testSpec(t, root)
	spec.ID = "dependent"
	spec.StateDir = filepath.Join(root, "dependent-state")
	spec.Config["state_dir"] = spec.StateDir
	spec.Requires = map[string]string{"dep": "1.0.0"}
	m, err := New(spec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	initializeModule(t, m)
	if _, err := m.Start(); err == nil {
		t.Fatalf("start accepted uninitialized dependency")
	}
	st, _ := m.Inspect()
	if st.Phase != "initialized" {
		t.Fatalf("denied start changed phase to %s", st.Phase)
	}
}
