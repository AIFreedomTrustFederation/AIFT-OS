package modulectl

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

var ErrVersionChange = fmt.Errorf("modulectl: version change requires an explicit upgrade")

type moduleManifest struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Version      string            `json:"version"`
	Commands     map[string]string `json:"commands"`
	Capabilities []string          `json:"capabilities"`
}

// SpecFromModuleManifest adapts an existing AIFT module manifest
// (id/version/commands/capabilities) to the lifecycle spec. It does not
// authenticate the manifest or grant execution authority; the caller supplies
// the exact executable and any digest.
func SpecFromModuleManifest(manifestPath, binary, stateDir string) (Spec, error) {
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return Spec{}, err
	}
	var manifest moduleManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return Spec{}, fmt.Errorf("parse module manifest: %w", err)
	}
	if manifest.ID == "" || manifest.Version == "" {
		return Spec{}, fmt.Errorf("module manifest requires id and version")
	}
	if strings.TrimSpace(binary) == "" {
		return Spec{}, fmt.Errorf("module executable/binary is required")
	}
	if strings.TrimSpace(stateDir) == "" {
		stateDir = filepath.Join(filepath.Dir(manifestPath), "..", "..", "state", manifest.ID)
	}
	if !filepath.IsAbs(stateDir) {
		return Spec{}, fmt.Errorf("state_dir must be absolute")
	}
	health := binary + " --version"
	if manifest.ID == "monolithic0de" {
		health = fmt.Sprintf("%q monolithic0de status --dir %q", binary, stateDir)
	}
	return Spec{
		Schema:   Schema,
		ID:       manifest.ID,
		Name:     manifest.Name,
		Version:  manifest.Version,
		Manifest: manifestPath,
		Binary:   binary,
		Health:   health,
		StateDir: stateDir,
		Config:   map[string]string{"state_dir": stateDir},
	}, nil
}

func (m *Manager) stateDir() string {
	if strings.TrimSpace(m.Spec.StateDir) != "" {
		return m.Spec.StateDir
	}
	return filepath.Join(m.ModuleDir, "install", "state")
}

const minInstallFreeBytes = 8 << 20

func checkResources(root string) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(root, &st); err != nil {
		return fmt.Errorf("resource admission: %w", err)
	}
	available := uint64(st.Bavail) * uint64(st.Bsize)
	if available < minInstallFreeBytes {
		return fmt.Errorf("resource admission: %d bytes free, need %d", available, minInstallFreeBytes)
	}
	return nil
}

func (m *Manager) installDir() string {
	return filepath.Join(m.ModuleDir, "install")
}

func writeAtomicFile(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func copyFile(src, dst string, perm os.FileMode) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return writeAtomicFile(dst, data, perm)
}

func (m *Manager) materialize() (string, error) {
	if err := rejectSymlink(m.ModuleDir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(m.ModuleDir, 0750); err != nil {
		return "", err
	}
	install := m.installDir()
	if err := os.MkdirAll(install, 0750); err != nil {
		return "", err
	}
	binPath := ""
	if strings.TrimSpace(m.Spec.Binary) != "" {
		info, err := os.Stat(m.Spec.Binary)
		if err != nil {
			return "", fmt.Errorf("module binary: %w", err)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("module binary is not regular: %s", m.Spec.Binary)
		}
		if m.Spec.Digest != "" {
			data, err := os.ReadFile(m.Spec.Binary)
			if err != nil {
				return "", err
			}
			sum := sha256.Sum256(data)
			got := "sha256:" + hex.EncodeToString(sum[:])
			if got != m.Spec.Digest {
				return "", fmt.Errorf("artifact digest mismatch: got %s want %s", got, m.Spec.Digest)
			}
		}
		binDir := filepath.Join(install, "bin")
		if err := os.MkdirAll(binDir, 0750); err != nil {
			return "", err
		}
		binPath = filepath.Join(binDir, filepath.Base(m.Spec.Binary))
		if err := copyFile(m.Spec.Binary, binPath, 0755); err != nil {
			return "", fmt.Errorf("install module binary: %w", err)
		}
	}
	config := map[string]string{}
	for k, v := range m.Spec.Config {
		config[k] = v
	}
	config["state_dir"] = m.stateDir()
	configData, _ := json.MarshalIndent(config, "", "  ")
	if err := writeAtomicFile(filepath.Join(install, "config.json"), append(configData, '\n'), 0600); err != nil {
		return "", err
	}
	if err := os.MkdirAll(m.stateDir(), 0700); err != nil {
		return "", err
	}
	specData, err := json.MarshalIndent(m.Spec, "", "  ")
	if err != nil {
		return "", err
	}
	if err := writeAtomicFile(m.SpecPath, append(specData, '\n'), 0600); err != nil {
		return "", err
	}
	return binPath, nil
}

func (m *Manager) run(command string) error {
	if strings.TrimSpace(command) == "" {
		return nil
	}
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = m.ModuleDir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func (m *Manager) health() error {
	return m.run(m.Spec.Health)
}

func (m *Manager) dependencyList() ([]string, error) {
	if len(m.Spec.Requires) == 0 {
		return nil, nil
	}
	states := map[string]int{}
	var walk func(id, want string) error
	walk = func(id, want string) error {
		if states[id] == 2 {
			return nil
		}
		if states[id] == 1 {
			return fmt.Errorf("dependency cycle at %s", id)
		}
		states[id] = 1
		specData, err := os.ReadFile(filepath.Join(m.Root, id, "spec.json"))
		if err != nil {
			return fmt.Errorf("required module %s is not installed or has no spec: %w", id, err)
		}
		var depSpec Spec
		if err := json.Unmarshal(specData, &depSpec); err != nil {
			return fmt.Errorf("parse required module %s spec: %w", id, err)
		}
		deps := make([]string, 0, len(depSpec.Requires))
		for dep := range depSpec.Requires {
			deps = append(deps, dep)
		}
		sort.Strings(deps)
		for _, dep := range deps {
			if err := walk(dep, depSpec.Requires[dep]); err != nil {
				return err
			}
		}
		stateData, err := os.ReadFile(filepath.Join(m.Root, id, "state.json"))
		if err != nil {
			return fmt.Errorf("required module %s is not installed: %w", id, err)
		}
		var depState State
		if err := json.Unmarshal(stateData, &depState); err != nil {
			return fmt.Errorf("read required module %s state: %w", id, err)
		}
		if depState.Version != want {
			return fmt.Errorf("required module %s is %s, want %s", id, depState.Version, want)
		}
		states[id] = 2
		return nil
	}
	ids := make([]string, 0, len(m.Spec.Requires))
	for id := range m.Spec.Requires {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := walk(id, m.Spec.Requires[id]); err != nil {
			return nil, err
		}
	}
	out := make([]string, 0, len(states))
	for id := range states {
		out = append(out, id)
	}
	sort.Strings(out)
	return out, nil
}

func (m *Manager) checkDependencies() error {
	_, err := m.dependencyList()
	return err
}

func (m *Manager) verifyInstalled(st *State) error {
	if st.Binary != "" {
		info, err := os.Stat(st.Binary)
		if err != nil {
			return fmt.Errorf("installed binary missing: %w", err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("installed binary is not regular: %s", st.Binary)
		}
	}
	if st.ConfigPath != "" {
		if _, err := os.Stat(st.ConfigPath); err != nil {
			return fmt.Errorf("installed config missing: %w", err)
		}
	}
	if st.StateDir != "" {
		info, err := os.Stat(st.StateDir)
		if err != nil {
			return fmt.Errorf("installed state directory missing: %w", err)
		}
		if !info.IsDir() {
			return fmt.Errorf("installed state path is not a directory: %s", st.StateDir)
		}
	}
	if _, err := os.Stat(m.SpecPath); err != nil {
		return fmt.Errorf("installed spec missing: %w", err)
	}
	return nil
}

// Install performs a dependency-aware, idempotent initial installation. It
// refuses version changes (use Upgrade), verifies artifact digests when
// supplied, and repairs an interrupted installation of the same revision
// without incrementing the revision.
func (m *Manager) Install() (*State, error) {
	return m.withState("install", false, func(st *State) error {
		if st.Revision > 0 {
			if st.Phase == "removed" {
				return fmt.Errorf("%w: reinstall required", ErrRemoved)
			}
			if st.Version != m.Spec.Version {
				return fmt.Errorf("%w: installed %s, requested %s", ErrVersionChange, st.Version, m.Spec.Version)
			}
			if st.Phase == "failed" {
				return fmt.Errorf("module is failed; run recover before reinstall")
			}
			if err := m.checkDependencies(); err != nil {
				return err
			}
			if err := m.verifyInstalled(st); err != nil {
				if _, err := m.materialize(); err != nil {
					return err
				}
			}
			return nil
		}
		if err := checkResources(m.Root); err != nil {
			return err
		}
		if err := m.checkDependencies(); err != nil {
			return err
		}
		binPath, err := m.materialize()
		if err != nil {
			return err
		}
		st.Version = m.Spec.Version
		st.Digest = m.Spec.Digest
		st.Binary = binPath
		st.StateDir = m.stateDir()
		st.ConfigPath = filepath.Join(m.installDir(), "config.json")
		if err := st.Transition("installed", "install"); err != nil {
			return err
		}
		st.Revision++
		return nil
	})
}

// Configure writes the effective configuration and transitions installed to
// configured. It is idempotent for the current revision.
func (m *Manager) Configure() (*State, error) {
	return m.withState("configure", true, func(st *State) error {
		if st.Revision == 0 {
			return fmt.Errorf("%w: run install first", ErrNotInstalled)
		}
		if st.Phase == "configured" {
			return nil
		}
		if st.Phase != "installed" {
			return fmt.Errorf("configure requires installed, got %s", st.Phase)
		}
		if err := checkResources(m.Root); err != nil {
			return err
		}
		if err := m.checkDependencies(); err != nil {
			return err
		}
		if _, err := m.materialize(); err != nil {
			return err
		}
		st.ConfigPath = filepath.Join(m.installDir(), "config.json")
		if err := st.Transition("configured", "configure"); err != nil {
			return err
		}
		st.Revision++
		return nil
	})
}

// Initialize creates the persistent state directory, verifies configuration
// and runs the health command. A health failure persists the failed phase.
func (m *Manager) Initialize() (*State, error) {
	return m.withState("initialize", true, func(st *State) error {
		if st.Revision == 0 {
			return fmt.Errorf("%w: run install first", ErrNotInstalled)
		}
		if st.Phase == "initialized" {
			return nil
		}
		if st.Phase != "configured" {
			return fmt.Errorf("initialize requires configured, got %s", st.Phase)
		}
		if err := checkResources(m.Root); err != nil {
			return err
		}
		if err := m.checkDependencies(); err != nil {
			return err
		}
		if _, err := m.materialize(); err != nil {
			return err
		}
		if err := os.MkdirAll(st.StateDir, 0700); err != nil {
			return err
		}
		if err := m.health(); err != nil {
			st.Phase = "failed"
			st.LastError = err.Error()
			return fmt.Errorf("health after initialize: %w", err)
		}
		if err := st.Transition("initialized", "initialize"); err != nil {
			return err
		}
		st.Revision++
		return nil
	})
}
