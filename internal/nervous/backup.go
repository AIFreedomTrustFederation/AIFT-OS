package nervous

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

var backupFiles = []string{
	"nodes.json",
	"subscriptions.json",
	"checkpoints.json",
	"events.jsonl",
	"deliveries.jsonl",
	"attestations.jsonl",
}

// Backup writes a consistent, hash-manifested snapshot of store to dest. dest
// must not exist or must be empty; existing data is never overwritten.
func Backup(store *Store, dest string) (BackupManifest, error) {
	if store == nil {
		return BackupManifest{}, fmt.Errorf("nervous: nil store")
	}
	if dest == "" {
		return BackupManifest{}, fmt.Errorf("nervous: empty backup destination")
	}
	if entries, err := os.ReadDir(dest); err == nil && len(entries) > 0 {
		return BackupManifest{}, ErrBackupExists
	} else if err != nil && !os.IsNotExist(err) {
		return BackupManifest{}, err
	}
	if err := os.MkdirAll(dest, 0755); err != nil {
		return BackupManifest{}, err
	}

	manifest := BackupManifest{
		Schema:    "aift.federation.nervous.backup.v1",
		CreatedAt: time.Now().UTC(),
		SourceDir: store.dir,
		Files:     map[string]string{},
		Counts:    map[string]int{},
	}
	for _, name := range backupFiles {
		data, err := os.ReadFile(store.path(name))
		if os.IsNotExist(err) {
			continue
		} else if err != nil {
			return BackupManifest{}, err
		}
		sum := sha256.Sum256(data)
		manifest.Files[name] = hex.EncodeToString(sum[:])
		manifest.Counts[name] = countRecordLine(string(data))
		if err := os.WriteFile(filepath.Join(dest, name), data, 0600); err != nil {
			return BackupManifest{}, err
		}
	}
	payload, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return BackupManifest{}, err
	}
	if err := os.WriteFile(filepath.Join(dest, "manifest.json"), append(payload, '\n'), 0600); err != nil {
		return BackupManifest{}, err
	}
	return manifest, nil
}

// VerifyBackup recomputes every file hash and count in a backup manifest.
func VerifyBackup(dest string) (BackupManifest, error) {
	data, err := os.ReadFile(filepath.Join(dest, "manifest.json"))
	if err != nil {
		return BackupManifest{}, fmt.Errorf("%w: read manifest: %v", ErrIntegrityFailed, err)
	}
	var manifest BackupManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return BackupManifest{}, fmt.Errorf("%w: parse manifest: %v", ErrIntegrityFailed, err)
	}
	if manifest.Schema != "aift.federation.nervous.backup.v1" {
		return BackupManifest{}, fmt.Errorf("%w: unexpected backup schema", ErrIntegrityFailed)
	}
	names := make([]string, 0, len(manifest.Files))
	for name := range manifest.Files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		backupData, err := os.ReadFile(filepath.Join(dest, name))
		if err != nil {
			return BackupManifest{}, fmt.Errorf("%w: missing %s: %v", ErrIntegrityFailed, name, err)
		}
		sum := sha256.Sum256(backupData)
		if hex.EncodeToString(sum[:]) != manifest.Files[name] {
			return BackupManifest{}, fmt.Errorf("%w: checksum mismatch for %s", ErrIntegrityFailed, name)
		}
		if got := countRecordLine(string(backupData)); got != manifest.Counts[name] {
			return BackupManifest{}, fmt.Errorf("%w: count mismatch for %s", ErrIntegrityFailed, name)
		}
	}
	return manifest, nil
}

// RestoreBackup verifies src and copies it into dst, which must not exist or
// must be empty, then opens the restored store. The caller owns the returned
// store and must close it.
func RestoreBackup(src, dst string) (*Store, error) {
	if _, err := VerifyBackup(src); err != nil {
		return nil, err
	}
	if entries, err := os.ReadDir(dst); err == nil && len(entries) > 0 {
		return nil, ErrBackupExists
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err := os.MkdirAll(dst, 0755); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == "manifest.json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(src, entry.Name()))
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dst, entry.Name()), data, 0600); err != nil {
			return nil, err
		}
	}
	store, err := Open(dst)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRestoreFailed, err)
	}
	return store, nil
}

func countRecordLine(data string) int {
	n := 0
	start := 0
	for i := 0; i < len(data); i++ {
		if data[i] == '\n' {
			if i > start {
				n++
			}
			start = i + 1
		}
	}
	if start < len(data) {
		n++
	}
	return n
}
