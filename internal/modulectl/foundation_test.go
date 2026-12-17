package modulectl

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func testSpec(t *testing.T, root string) Spec {
	t.Helper()
	return Spec{
		Schema:   Schema,
		ID:       "testmod",
		Name:     "Test Module",
		Version:  "1.0.0",
		Binary:   "/bin/true",
		Health:   "true",
		StateDir: filepath.Join(root, "state"),
		Config:   map[string]string{"state_dir": filepath.Join(root, "state")},
	}
}

func testManager(t *testing.T, spec Spec, auth Authorizer) (*Manager, string) {
	t.Helper()
	root := t.TempDir()
	spec.StateDir = filepath.Join(root, "state")
	spec.Config["state_dir"] = spec.StateDir
	m, err := New(spec, root, auth)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return m, root
}

func installFn(m *Manager) func(*State) error {
	return func(st *State) error {
		st.Version = m.Spec.Version
		st.Digest = m.Spec.Digest
		st.Binary = m.Spec.Binary
		st.StateDir = m.Spec.StateDir
		st.ConfigPath = filepath.Join(m.ModuleDir, "install", "config.json")
		if err := st.Transition("installed", "install"); err != nil {
			return err
		}
		st.Revision++
		return nil
	}
}

func TestFoundationDiscoverAndReadOnlyInspection(t *testing.T) {
	m, root := testManager(t, testSpec(t, ""), StaticAuthorizer(func(Mutation) error { return nil }))
	st, err := m.Inspect()
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if st.Revision != 0 || st.Phase != "" {
		t.Fatalf("fresh state = %+v", st)
	}
	if _, err := os.Stat(filepath.Join(root, m.ID, "state.json")); !os.IsNotExist(err) {
		t.Fatalf("read-only inspection created state: %v", err)
	}
	first, err := os.ReadFile(m.StatePath)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read state: %v", err)
	}
	if _, err := m.Inspect(); err != nil {
		t.Fatalf("second Inspect: %v", err)
	}
	second, _ := os.ReadFile(m.StatePath)
	if string(first) != string(second) {
		t.Fatalf("inspect mutated state:\n%s\n%s", first, second)
	}
}

func TestFoundationRejectsInvalidSpecs(t *testing.T) {
	root := t.TempDir()
	valid := testSpec(t, root)
	cases := map[string]Spec{
		"unsupported schema": func() Spec { s := valid; s.Schema = "aift.other.v1"; return s }(),
		"uppercase id":       func() Spec { s := valid; s.ID = "BadMod"; return s }(),
		"path id":            func() Spec { s := valid; s.ID = "../escape"; return s }(),
		"self dependency":    func() Spec { s := valid; s.Requires = map[string]string{"testmod": "1.0.0"}; return s }(),
		"bad digest":         func() Spec { s := valid; s.Digest = "sha256:zz"; return s }(),
		"relative state":     func() Spec { s := valid; s.StateDir = "relative/state"; return s }(),
		"bad config key":     func() Spec { s := valid; s.Config = map[string]string{"bad key": "v"}; return s }(),
		"nul command":        func() Spec { s := valid; s.Health = "true\x00"; return s }(),
	}
	for name, spec := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := New(spec, root, StaticAuthorizer(func(Mutation) error { return nil })); err == nil {
				t.Fatalf("New accepted invalid spec: %+v", spec)
			}
		})
	}
}

func TestFoundationMutationRequiresAuthorizer(t *testing.T) {
	m, _ := testManager(t, testSpec(t, ""), nil)
	_, err := m.Apply("install", installFn(m))
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("nil authorizer error = %v, want ErrUnauthorized", err)
	}
	if _, err := os.Stat(m.StatePath); !os.IsNotExist(err) {
		t.Fatalf("unauthorized mutation wrote state: %v", err)
	}
}

func TestFoundationRejectsInvalidTransition(t *testing.T) {
	m, _ := testManager(t, testSpec(t, ""), StaticAuthorizer(func(Mutation) error { return nil }))
	_, err := m.Apply("probe", func(st *State) error {
		return st.Transition("running", "probe")
	})
	if !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("invalid transition error = %v, want ErrInvalidTransition", err)
	}
	st, _ := m.Inspect()
	if st.Revision != 0 || st.Phase != "" {
		t.Fatalf("failed transition mutated state: %+v", st)
	}
}

func TestFoundationPersistenceAndDuplicateOperation(t *testing.T) {
	m, _ := testManager(t, testSpec(t, ""), StaticAuthorizer(func(Mutation) error { return nil }))
	st, err := m.ApplyOnce("install", installFn(m))
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if st.Phase != "installed" || st.Revision != 1 {
		t.Fatalf("install state = %+v", st)
	}
	reopened, err := New(m.Spec, m.Root, StaticAuthorizer(func(Mutation) error { return nil }))
	if err != nil {
		t.Fatalf("reopen New: %v", err)
	}
	st2, err := reopened.Inspect()
	if err != nil {
		t.Fatalf("reopen Inspect: %v", err)
	}
	if st2.Phase != "installed" || st2.Revision != 1 {
		t.Fatalf("state did not persist: %+v", st2)
	}
	calls := 0
	_, err = reopened.ApplyOnce("install", func(st *State) error {
		calls++
		st.Revision++
		return nil
	})
	if err != nil {
		t.Fatalf("duplicate ApplyOnce: %v", err)
	}
	if calls != 0 {
		t.Fatalf("duplicate operation ran fn %d times", calls)
	}
	if st2.Revision != 1 {
		t.Fatalf("duplicate operation changed revision to %d", st2.Revision)
	}
}

func TestFoundationConcurrentMutationsSerialize(t *testing.T) {
	m, _ := testManager(t, testSpec(t, ""), StaticAuthorizer(func(Mutation) error { return nil }))
	const n = 12
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := m.Apply("increment", func(st *State) error {
				st.Revision++
				return nil
			})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Apply: %v", err)
		}
	}
	st, _ := m.Inspect()
	if st.Revision != n {
		t.Fatalf("revision = %d, want %d (lost update)", st.Revision, n)
	}
}

func TestFoundationCorruptStateFailsClosed(t *testing.T) {
	m, _ := testManager(t, testSpec(t, ""), StaticAuthorizer(func(Mutation) error { return nil }))
	if err := os.MkdirAll(m.ModuleDir, 0750); err != nil {
		t.Fatal(err)
	}
	corrupt := []byte("{ not json")
	if err := os.WriteFile(m.StatePath, corrupt, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Inspect(); !errors.Is(err, ErrCorruptState) {
		t.Fatalf("Inspect corrupt = %v, want ErrCorruptState", err)
	}
	before, _ := os.ReadFile(m.StatePath)
	_, err := m.Apply("install", installFn(m))
	if err == nil {
		t.Fatalf("Apply accepted corrupt state")
	}
	after, _ := os.ReadFile(m.StatePath)
	if string(before) != string(after) {
		t.Fatalf("mutated corrupt state: %s -> %s", before, after)
	}
}

func TestFoundationAuthorizerOperationScope(t *testing.T) {
	m, _ := testManager(t, testSpec(t, ""), StaticAuthorizer(func(mu Mutation) error {
		if mu.Operation == "install" {
			return nil
		}
		return ErrUnauthorized
	}))
	if _, err := m.Apply("install", installFn(m)); err != nil {
		t.Fatalf("install: %v", err)
	}
	before, _ := m.Inspect()
	_, err := m.Apply("configure", func(st *State) error {
		return st.Transition("configured", "configure")
	})
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("unauthorized configure = %v, want ErrUnauthorized", err)
	}
	after, _ := m.Inspect()
	if before.Revision != after.Revision || before.Phase != after.Phase {
		t.Fatalf("denied mutation changed state: %+v -> %+v", before, after)
	}
}
