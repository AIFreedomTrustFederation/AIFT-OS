package monolithic0de

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// rehashManifest rewrites one file in a backup and updates its manifest hash,
// as an attacker or a careless script could: the manifest is not keyed.
func rehashManifest(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, backupManifest))
	if err != nil {
		t.Fatal(err)
	}
	var m BackupManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m.Files[name] = sha256Hex(data)
	out, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, backupManifest), append(out, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Probe 1 from the post-merge review of #274: a live store whose state and
// anchor were rolled back next to a newer witness must not be backed up, and
// a backup assembled from such files must not verify.
func TestBackupRefusesRolledBackStoreAndVerifyRejectsIt(t *testing.T) {
	s, live, clock := liveStore(t)
	old := filepath.Join(t.TempDir(), "old")
	if _, err := s.Backup(old); err != nil {
		t.Fatal(err)
	}
	acquire(t, s, "holder-c", "repo/ops", "rev-3", "req-3")
	newer := filepath.Join(t.TempDir(), "newer")
	if _, err := s.Backup(newer); err != nil {
		t.Fatal(err)
	}

	// Roll the live state and anchor back, keeping the live witness.
	copyFile(t, filepath.Join(old, backupState), filepath.Join(live, backupState))
	copyFile(t, filepath.Join(old, backupAnchor), filepath.Join(live, backupAnchor))
	if _, err := s.Backup(filepath.Join(t.TempDir(), "rolled")); err == nil || !strings.Contains(err.Error(), "witness attests") {
		t.Fatalf("backup of a rolled-back store must be refused, got %v", err)
	}

	// The same mismatch assembled directly into a backup (old state and
	// anchor, newer witness, manifest re-hashed) must not verify.
	forged := filepath.Join(t.TempDir(), "forged")
	if err := os.MkdirAll(forged, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{backupState, backupAnchor, backupWitness, backupManifest} {
		copyFile(t, filepath.Join(old, name), filepath.Join(forged, name))
	}
	w, _ := os.ReadFile(filepath.Join(newer, backupWitness))
	rehashManifest(t, forged, backupWitness, w)
	if _, err := VerifyBackup(forged, clock.Now); !errors.Is(err, ErrBackupInvalid) {
		t.Fatalf("mismatched witness must not verify, got %v", err)
	}
}

// Probe 2 from the post-merge review: an edited state with a re-hashed
// manifest used to verify and then mutate without restriction.
func TestVerifyBackupRejectsEditedStateWithRehashedManifest(t *testing.T) {
	s, _, clock := liveStore(t)
	dest := filepath.Join(t.TempDir(), "backup")
	if _, err := s.Backup(dest); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dest, backupState))
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.ReplaceAll(string(raw), `"holder-b"`, `"attacker"`)
	if edited == string(raw) {
		t.Fatal("fixture: holder not found in state")
	}
	rehashManifest(t, dest, backupState, []byte(edited))
	_, err = VerifyBackup(dest, clock.Now)
	if !errors.Is(err, ErrBackupInvalid) || !strings.Contains(err.Error(), "state hash does not match") {
		t.Fatalf("edited state must not verify, got %v", err)
	}
}

func TestBackupRefusesRestrictedStore(t *testing.T) {
	s, _, clock := liveStore(t)
	clock.Advance(time.Hour)
	acquire(t, s, "holder-c", "repo/ops", "rev-3", "req-3")
	clock.Advance(-2 * time.Hour) // beyond the allowed skew: restricted recovery
	if _, _, err := s.Acquire(AcquireRequest{RequestID: "req-4", Holder: "holder-d", Scope: "repo/x", Revision: "rev-4"}); err == nil {
		t.Fatal("expected the clock rollback to restrict the store")
	}
	if _, err := s.Backup(filepath.Join(t.TempDir(), "b")); err == nil || !strings.Contains(err.Error(), "restricted") {
		t.Fatalf("backup of a restricted store must be refused, got %v", err)
	}
}

func TestVerifyBackupRejectsUnexpectedAndNonRegularEntries(t *testing.T) {
	s, _, clock := liveStore(t)
	base := filepath.Join(t.TempDir(), "base")
	if _, err := s.Backup(base); err != nil {
		t.Fatal(err)
	}
	clone := func(name string) string {
		d := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{backupState, backupAnchor, backupWitness, backupManifest} {
			copyFile(t, filepath.Join(base, f), filepath.Join(d, f))
		}
		return d
	}

	extra := clone("extra")
	if err := os.WriteFile(filepath.Join(extra, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(extra, clock.Now); !errors.Is(err, ErrBackupInvalid) {
		t.Fatalf("unexpected entry must be rejected, got %v", err)
	}

	link := clone("link")
	target := filepath.Join(t.TempDir(), "state-copy.json")
	copyFile(t, filepath.Join(base, backupState), target)
	if err := os.Remove(filepath.Join(link, backupState)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(link, backupState)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := VerifyBackup(link, clock.Now); !errors.Is(err, ErrBackupInvalid) {
		t.Fatalf("symlinked entry must be rejected, got %v", err)
	}
}

func TestBackupRefusesSymlinkDestination(t *testing.T) {
	s, _, _ := liveStore(t)
	target := filepath.Join(t.TempDir(), "target")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "dest")
	if err := os.Symlink(target, dest); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := s.Backup(dest); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink destination must be refused, got %v", err)
	}
}
