package manifests

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/config"
	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/workspace"
)

type Manifest struct {
	Name         string   `json:"name"`
	Role         string   `json:"role"`
	Sovereign    bool     `json:"sovereign"`
	ManagedBy    string   `json:"managedBy"`
	Dependencies []string `json:"dependencies"`
	Capabilities []string `json:"capabilities"`
	CommandsPath string   `json:"commandsPath"`
}

// ManifestPaths lists the supported lifecycle manifest locations, in
// precedence order. The root form is the documented/public layout; the .aift
// form is used by organization metadata repositories and by the CLI creator.
var ManifestPaths = []string{"aift.repo.json", filepath.Join(".aift", "repo.json")}

// validManifest reports whether path holds a manifest with a name and role.
func validManifest(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}

	var m Manifest
	if json.Unmarshal(data, &m) != nil {
		return false
	}

	return m.Name != "" && m.Role != ""
}

// Exists reports whether either supported manifest path exists, even when its
// contents are not yet valid. It lets creation avoid duplicating a manifest
// that already lives in the other layout.
func Exists(repo string) bool {
	for _, rel := range ManifestPaths {
		info, err := os.Stat(filepath.Join(repo, rel))
		if err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

// Path returns an existing supported manifest path, preferring the root form,
// or the canonical .aift creation path when neither exists.
func Path(repo string) string {
	for _, rel := range ManifestPaths {
		path := filepath.Join(repo, rel)
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path
		}
	}
	return filepath.Join(repo, ".aift", "repo.json")
}

func EnsureAll(cfg config.Config) error {
	repos, err := workspace.FindRepos(cfg)
	if err != nil {
		return err
	}

	for _, repo := range repos {
		if err := Ensure(repo); err != nil {
			return err
		}
	}

	return nil
}

func Ensure(repo workspace.Repo) error {
	dir := filepath.Join(repo.Path, ".aift", "commands")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}

	path := Path(repo.Path)
	if Exists(repo.Path) {
		return nil
	}

	role := "sovereign-repository"
	if repo.Name == "AIFT-OS" {
		role = "federation-control-plane"
	}

	m := Manifest{
		Name:         repo.Name,
		Role:         role,
		Sovereign:    true,
		ManagedBy:    "AIFT-OS",
		Dependencies: []string{},
		Capabilities: []string{},
		CommandsPath: ".aift/commands",
	}

	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}

	return os.WriteFile(path, append(data, '\n'), 0644)
}

// Valid reports whether the repository has a well-formed manifest at either
// supported path.
func Valid(repoPath string) bool {
	for _, rel := range ManifestPaths {
		if validManifest(filepath.Join(repoPath, rel)) {
			return true
		}
	}
	return false
}
