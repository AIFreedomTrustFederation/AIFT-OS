package modulectl

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func allowAll(m Mutation) error { return nil }

func installModule(t *testing.T, m *Manager) *State {
	t.Helper()
	st, err := m.Install()
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	return st
}

func TestInstallConfigureInitialize(t *testing.T) {
	m, _ := testManager(t, testSpec(t, ""), StaticAuthorizer(allowAll))
	st := installModule(t, m)
	if st.Phase != "installed" || st.Revision != 1 {
		t.Fatalf("install = %+v", st)
	}
	st, err := m.Configure()
	if err != nil {
		t.Fatalf("configure: %v", err)
	}
	if st.Phase != "configured" || st.Revision != 2 {
		t.Fatalf("configure = %+v", st)
	}
	st, err = m.Initialize()
	if err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if st.Phase != "initialized" || st.Revision != 3 {
		t.Fatalf("initialize = %+v", st)
	}
	if _, err := os.Stat(filepath.Join(m.Root, m.ID, "install", "bin", "true")); err != nil {
		t.Fatalf("installed binary missing: %v", err)
	}
	if _, err := os.Stat(m.stateDir()); err != nil {
		t.Fatalf("state directory missing: %v", err)
	}
	// Reopening preserves the installed revision.
	reopened, err := New(m.Spec, m.Root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	st2, err := reopened.Inspect()
	if err != nil {
		t.Fatalf("reopen inspect: %v", err)
	}
	if st2.Phase != "initialized" || st2.Revision != 3 {
		t.Fatalf("persistent state = %+v", st2)
	}
}

func TestInstallIdempotent(t *testing.T) {
	m, _ := testManager(t, testSpec(t, ""), StaticAuthorizer(allowAll))
	first := installModule(t, m)
	second, err := m.Install()
	if err != nil {
		t.Fatalf("second install: %v", err)
	}
	if second.Revision != first.Revision || second.Phase != first.Phase {
		t.Fatalf("install not idempotent: %+v -> %+v", first, second)
	}
	cfg, err := m.Configure()
	if err != nil {
		t.Fatalf("configure: %v", err)
	}
	cfg2, err := m.Configure()
	if err != nil {
		t.Fatalf("second configure: %v", err)
	}
	if cfg2.Revision != cfg.Revision {
		t.Fatalf("configure not idempotent: %d -> %d", cfg.Revision, cfg2.Revision)
	}
}

func TestInstallDependencyAdmission(t *testing.T) {
	root := t.TempDir()
	depSpec := testSpec(t, root)
	depSpec.ID = "dep"
	depSpec.Version = "1.0.0"
	depSpec.StateDir = filepath.Join(root, "dep-state")
	depSpec.Config["state_dir"] = depSpec.StateDir
	depMgr, err := New(depSpec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	installModule(t, depMgr)

	spec := testSpec(t, root)
	spec.ID = "dependent"
	spec.Version = "1.0.0"
	spec.StateDir = filepath.Join(root, "dependent-state")
	spec.Config["state_dir"] = spec.StateDir
	spec.Requires = map[string]string{"dep": "1.0.0"}
	m, err := New(spec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	st, err := m.Install()
	if err != nil {
		t.Fatalf("install with dependency: %v", err)
	}
	if st.Phase != "installed" {
		t.Fatalf("phase = %s", st.Phase)
	}

	// Wrong dependency version is rejected before state mutation.
	bad := spec
	bad.Requires = map[string]string{"dep": "2.0.0"}
	badMgr, err := New(bad, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := badMgr.Install(); err == nil {
		t.Fatalf("expected dependency version error, got nil")
	}
}

func TestInstallRejectsVersionChange(t *testing.T) {
	m, root := testManager(t, testSpec(t, ""), StaticAuthorizer(allowAll))
	installModule(t, m)
	next := m.Spec
	next.Version = "2.0.0"
	next.StateDir = filepath.Join(root, "state2")
	next.Config["state_dir"] = next.StateDir
	m2, err := New(next, m.Root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Install(); !errors.Is(err, ErrVersionChange) {
		t.Fatalf("version change error = %v, want ErrVersionChange", err)
	}
	st, _ := m.Inspect()
	if st.Version != "1.0.0" || st.Revision != 1 {
		t.Fatalf("state changed on refused upgrade: %+v", st)
	}
}

func TestInstallVerifiesArtifactDigest(t *testing.T) {
	root := t.TempDir()
	spec := testSpec(t, root)
	spec.Digest = "sha256:" + "0000000000000000000000000000000000000000000000000000000000000000"
	m, err := New(spec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(); err == nil {
		t.Fatalf("install accepted bad digest")
	}
	st, err := m.Inspect()
	if err != nil {
		t.Fatalf("inspect after failed install: %v", err)
	}
	if st.Revision != 0 || st.Phase != "" {
		t.Fatalf("failed install changed state: %+v", st)
	}
	if _, err := os.Stat(filepath.Join(m.ModuleDir, "install", "bin", "true")); !os.IsNotExist(err) {
		t.Fatalf("failed install left an artifact")
	}
}

func TestInstallRepairsInterruptedSameRevision(t *testing.T) {
	m, _ := testManager(t, testSpec(t, ""), StaticAuthorizer(allowAll))
	installModule(t, m)
	binary := filepath.Join(m.ModuleDir, "install", "bin", "true")
	if err := os.Remove(binary); err != nil {
		t.Fatal(err)
	}
	st, err := m.Install()
	if err != nil {
		t.Fatalf("repair install: %v", err)
	}
	if st.Revision != 1 {
		t.Fatalf("repair changed revision to %d", st.Revision)
	}
	if _, err := os.Stat(binary); err != nil {
		t.Fatalf("repair did not restore binary: %v", err)
	}
}

func TestInitializeHealthFailurePersistsFailed(t *testing.T) {
	m, _ := testManager(t, testSpec(t, ""), StaticAuthorizer(allowAll))
	m.Spec.Health = "false"
	installModule(t, m)
	if _, err := m.Configure(); err != nil {
		t.Fatalf("configure: %v", err)
	}
	_, err := m.Initialize()
	if err == nil {
		t.Fatalf("initialize accepted failing health")
	}
	st, _ := m.Inspect()
	if st.Phase != "failed" {
		t.Fatalf("phase = %s, want failed", st.Phase)
	}
	if st.LastError == "" {
		t.Fatalf("failed phase has no error")
	}
}

func TestSpecFromModuleManifest(t *testing.T) {
	dir := t.TempDir()
	manifestPath := filepath.Join(dir, "module.json")
	manifest := `{"id":"demo","name":"Demo","version":"1.2.3","commands":{"status":"demo status"},"capabilities":["test"]}`
	if err := os.WriteFile(manifestPath, []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}
	spec, err := SpecFromModuleManifest(manifestPath, "/bin/true", filepath.Join(dir, "state"))
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	if spec.ID != "demo" || spec.Version != "1.2.3" || spec.Binary != "/bin/true" {
		t.Fatalf("spec = %+v", spec)
	}
	if spec.Health != "/bin/true --version" {
		t.Fatalf("health = %q", spec.Health)
	}
	m, err := New(spec, filepath.Join(dir, "root"), StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	st, err := m.Install()
	if err != nil {
		t.Fatalf("install converted manifest: %v", err)
	}
	if st.Version != "1.2.3" {
		t.Fatalf("version = %s", st.Version)
	}
}

func TestDependencyCycleRejected(t *testing.T) {
	root := t.TempDir()
	newSpec := func(id, version string, requires map[string]string) Spec {
		s := testSpec(t, root)
		s.ID = id
		s.Version = version
		s.StateDir = filepath.Join(root, id+"-state")
		s.Config["state_dir"] = s.StateDir
		s.Requires = requires
		return s
	}
	aSpec := newSpec("a", "1.0.0", map[string]string{"b": "1.0.0"})
	bSpec := newSpec("b", "1.0.0", map[string]string{"a": "1.0.0"})
	writeSpecFile(t, root, aSpec)
	writeSpecFile(t, root, bSpec)
	a, _ := New(aSpec, root, StaticAuthorizer(allowAll))
	b, _ := New(bSpec, root, StaticAuthorizer(allowAll))
	if _, err := a.Install(); err == nil {
		t.Fatalf("cycle accepted")
	} else if !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("expected cycle error, got %v", err)
	}
	_ = b
}

func writeSpecFile(t *testing.T, root string, spec Spec) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, spec.ID), 0750); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, spec.ID, "spec.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestMonolithic0deManifestPreset(t *testing.T) {
	manifestPath := "../../manifests/monolithic0de.module.json"
	dir := t.TempDir()
	bin := filepath.Join(dir, "mock-monolithic0de")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"monolithic0de\" ] && [ \"$2\" = \"status\" ]; then echo '{\"ok\":true}'; exit 0; fi\n" +
		"exit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	spec, err := SpecFromModuleManifest(manifestPath, bin, filepath.Join(dir, "state"))
	if err != nil {
		t.Fatalf("convert monolithic0de manifest: %v", err)
	}
	if spec.ID != "monolithic0de" || spec.Version != "0.1.0" {
		t.Fatalf("spec = %+v", spec)
	}
	if !strings.Contains(spec.Health, "monolithic0de status --dir") {
		t.Fatalf("health = %q", spec.Health)
	}
	m, err := New(spec, filepath.Join(dir, "root"), StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	st, err := m.Install()
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if _, err := m.Configure(); err != nil {
		t.Fatalf("configure: %v", err)
	}
	st, err = m.Initialize()
	if err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if st.Phase != "initialized" {
		t.Fatalf("phase = %s", st.Phase)
	}
}
