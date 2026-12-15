package modulectl

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type BackupFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type BackupManifest struct {
	Schema    string       `json:"schema"`
	ModuleID  string       `json:"module_id"`
	Version   string       `json:"version"`
	CreatedAt time.Time    `json:"created_at"`
	Reason    string       `json:"reason"`
	Files     []BackupFile `json:"files"`
	BackupDir string       `json:"backup_dir"`
}

type BackupInfo struct {
	ModuleID  string       `json:"module_id"`
	Path      string       `json:"path"`
	Version   string       `json:"version"`
	CreatedAt time.Time    `json:"created_at"`
	Reason    string       `json:"reason"`
	Files     []BackupFile `json:"files"`
}

func safeBackupComponent(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "unversioned"
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	out := b.String()
	if out == "" {
		return "unversioned"
	}
	return out
}

// createBackup writes a durable, integrity-checked snapshot of the module
// state, effective configuration, spec and binary. Backups are local and
// permission-restricted; they are not exported into public artifacts.
func (m *Manager) createBackup(reason string) (*BackupInfo, error) {
	st, err := m.Inspect()
	if err != nil {
		return nil, err
	}
	return m.createBackupFor(st, reason)
}

// Backup is an authorized, durable backup operation. It records the backup
// path in state without changing the module revision.
func (m *Manager) Backup(reason string) (*BackupInfo, error) {
	var info *BackupInfo
	_, err := m.withState("backup", false, func(st *State) error {
		var err error
		info, err = m.createBackupFor(st, reason)
		if err != nil {
			return err
		}
		st.Backup = info.Path
		return nil
	})
	return info, err
}

func (m *Manager) createBackupFor(st *State, reason string) (*BackupInfo, error) {
	if st.Revision == 0 {
		return nil, fmt.Errorf("%w: cannot back up an uninstalled module", ErrNotInstalled)
	}
	if st.Binary != "" {
		if _, err := os.Stat(st.Binary); err != nil {
			return nil, fmt.Errorf("backup binary unavailable: %w", err)
		}
	}
	ts := time.Now().UTC().Format("20060102T150405.000000000Z")
	dir := filepath.Join(m.ModuleDir, "backups", fmt.Sprintf("%s-%s-%s", ts, safeBackupComponent(st.Version), safeBackupComponent(reason)))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info := &BackupInfo{ModuleID: st.ModuleID, Path: dir, Version: st.Version, CreatedAt: time.Now().UTC(), Reason: reason}
	add := func(src, rel string, perm os.FileMode) error {
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		target := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(target, data, perm); err != nil {
			return err
		}
		info.Files = append(info.Files, BackupFile{Path: rel, SHA256: "sha256:" + hex.EncodeToString(sum[:]), Size: int64(len(data))})
		return nil
	}
	if err := add(m.StatePath, "state.json", 0600); err != nil {
		return nil, err
	}
	if err := add(filepath.Join(m.installDir(), "config.json"), "install/config.json", 0600); err != nil {
		return nil, err
	}
	if err := add(m.SpecPath, "spec.json", 0600); err != nil {
		return nil, err
	}
	if st.Binary != "" {
		rel := filepath.ToSlash(filepath.Join("install", "bin", filepath.Base(st.Binary)))
		if err := add(st.Binary, rel, 0755); err != nil {
			return nil, err
		}
	}
	if st.StateDir != "" {
		err := filepath.Walk(st.StateDir, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(st.StateDir, path)
			if err != nil {
				return err
			}
			if rel == "." {
				return nil
			}
			if info.IsDir() {
				return os.MkdirAll(filepath.Join(dir, "data", rel), 0700)
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("backup refuses symlink in state directory: %s", path)
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("backup refuses non-regular state file: %s", path)
			}
			return add(path, filepath.ToSlash(filepath.Join("state", rel)), 0600)
		})
		if err != nil {
			return nil, err
		}
	}
	manifest := BackupManifest{
		Schema:    "aift.module.backup.v1",
		ModuleID:  st.ModuleID,
		Version:   st.Version,
		CreatedAt: info.CreatedAt,
		Reason:    reason,
		Files:     info.Files,
		BackupDir: dir,
	}
	data, _ := json.MarshalIndent(manifest, "", "  ")
	data = append(data, '\n')
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), data, 0600); err != nil {
		return nil, err
	}
	if _, err := verifyBackup(dir); err != nil {
		return nil, err
	}
	return info, nil
}

func verifyBackup(path string) (*BackupInfo, error) {
	data, err := os.ReadFile(filepath.Join(path, "manifest.json"))
	if err != nil {
		return nil, err
	}
	var manifest BackupManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("parse backup manifest: %w", err)
	}
	if manifest.Schema != "aift.module.backup.v1" {
		return nil, fmt.Errorf("unsupported backup schema %q", manifest.Schema)
	}
	for _, f := range manifest.Files {
		if filepath.IsAbs(f.Path) || strings.Contains(f.Path, "..") {
			return nil, fmt.Errorf("unsafe backup path %q", f.Path)
		}
		target := filepath.Join(path, filepath.FromSlash(f.Path))
		info, err := os.Stat(target)
		if err != nil {
			return nil, fmt.Errorf("backup file missing: %w", err)
		}
		if info.Size() != f.Size {
			return nil, fmt.Errorf("backup size mismatch for %s", f.Path)
		}
		data, err := os.ReadFile(target)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		got := "sha256:" + hex.EncodeToString(sum[:])
		if got != f.SHA256 {
			return nil, fmt.Errorf("backup integrity mismatch for %s", f.Path)
		}
	}
	return &BackupInfo{ModuleID: manifest.ModuleID, Path: path, Version: manifest.Version, CreatedAt: manifest.CreatedAt, Reason: manifest.Reason, Files: manifest.Files}, nil
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("restore refuses symlink in state data: %s", path)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("restore refuses non-regular state data: %s", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0600)
	})
}

// restoreBackup restores files and state from a verified backup. It does not
// start or stop services; callers must authorize and supervise the result.
func restoreBackup(moduleDir, backupPath, targetStateDir string) (*BackupInfo, error) {
	info, err := verifyBackup(backupPath)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(moduleDir, 0750); err != nil {
		return nil, err
	}
	for _, f := range info.Files {
		if filepath.IsAbs(f.Path) || strings.Contains(f.Path, "..") {
			return nil, fmt.Errorf("unsafe backup path %q", f.Path)
		}
		if strings.HasPrefix(f.Path, "state/") {
			continue
		}
		src := filepath.Join(backupPath, filepath.FromSlash(f.Path))
		dst := filepath.Join(moduleDir, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(dst), 0750); err != nil {
			return nil, err
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return nil, err
		}
		perm := os.FileMode(0600)
		if strings.HasPrefix(f.Path, "install/bin/") {
			perm = 0755
		}
		if err := os.WriteFile(dst, data, perm); err != nil {
			return nil, err
		}
	}
	stateData := filepath.Join(backupPath, "state")
	if _, err := os.Stat(stateData); err == nil {
		if data, err := os.ReadFile(filepath.Join(moduleDir, "state.json")); err == nil {
			var st State
			if json.Unmarshal(data, &st) == nil {
				st.StateDir = targetStateDir
				if err := copyTree(stateData, st.StateDir); err != nil {
					return nil, err
				}
			}
		}
	}
	return info, nil
}
