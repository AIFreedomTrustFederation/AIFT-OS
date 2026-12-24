package monolithic0de

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// liveStore opens a store in a known directory and runs a few mutations.
func liveStore(t *testing.T) (*Store, string, *fakeClock) {
	t.Helper()
	clock := newFakeClock()
	dir := filepath.Join(t.TempDir(), "live")
	s, err := Open(dir, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	l := acquire(t, s, "holder-a", "repo/main", "rev-1", "req-1")
	if _, err := s.Release(ReleaseRequest{RequestID: "rel-1", LeaseID: l.ID, Holder: "holder-a", Fencing: l.Fencing}); err != nil {
		t.Fatal(err)
	}
	acquire(t, s, "holder-b", "repo/dev", "rev-2", "req-2")
	return s, dir, clock
}

func TestBackupVerifiesAndRestoresToFreshDirectory(t *testing.T) {
	s, _, clock := liveStore(t)
	dest := filepath.Join(t.TempDir(), "backup")
	m, err := s.Backup(dest)
	if err != nil {
		t.Fatal(err)
	}
	if m.Schema != BackupSchema || m.MutationSeq == 0 || m.AuditSeq == 0 || len(m.Files) != 3 {
		t.Fatalf("manifest: %+v", m)
	}
	info, err := os.Stat(dest)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("backup dir mode: %v %v", info.Mode(), err)
	}
	for name := range m.Files {
		fi, err := os.Stat(filepath.Join(dest, name))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode: %v %v", name, fi.Mode(), err)
		}
	}
	if _, err := VerifyBackup(dest, clock.Now); err != nil {
		t.Fatalf("verify: %v", err)
	}

	// Restore drill: a fresh directory holding the backup's own copies opens,
	// verifies and carries the same history and leases.
	restored := filepath.Join(t.TempDir(), "restored")
	if err := os.MkdirAll(restored, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{backupState, backupAnchor, backupWitness} {
		copyFile(t, filepath.Join(dest, name), filepath.Join(restored, name))
	}
	r, err := Open(restored, clock.Now)
	if err != nil {
		t.Fatalf("open restored: %v", err)
	}
	if err := r.VerifyAudit(); err != nil {
		t.Fatal(err)
	}
	want, _ := s.Status()
	got, _ := r.Status()
	if got.AuditHead != want.AuditHead || got.AuditEntries != want.AuditEntries || got.Leases != want.Leases || got.ActiveNow != want.ActiveNow {
		t.Fatalf("restored status %+v, want %+v", got, want)
	}
	// The restored store keeps working, with fencing continuing past the backup.
	if l := acquire(t, r, "holder-c", "repo/main", "rev-3", "req-3"); l.Fencing < 2 {
		t.Fatalf("fencing restarted: %d", l.Fencing)
	}
}

func TestStaleBackupOverNewerLiveHistoryIsRefused(t *testing.T) {
	// One later mutation leaves the witness at the next sequence with another
	// state hash; several leave it ahead. Both are a refused rollback.
	for _, tc := range []struct {
		name  string
		later int
		want  error
	}{
		{"one mutation later", 1, ErrTemporalWitnessAhead},
		{"several mutations later", 3, ErrTemporalWitnessAhead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, dir, _ := liveStore(t)
			dest := filepath.Join(t.TempDir(), "backup")
			if _, err := s.Backup(dest); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < tc.later; i++ {
				acquire(t, s, "holder-c", "repo/other-"+string(rune('a'+i)), "rev-9", "req-later-"+string(rune('a'+i)))
			}
			// Roll the live state and anchor back to the backup, keeping the live witness.
			copyFile(t, filepath.Join(dest, backupState), filepath.Join(dir, "state.json"))
			copyFile(t, filepath.Join(dest, backupAnchor), filepath.Join(dir, "temporal.json"))
			rolled, err := Open(dir, newFakeClock().Now)
			if err == nil {
				_, _, err = rolled.Acquire(AcquireRequest{RequestID: "req-x", Holder: "h", Scope: "s", Revision: "r"})
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("rollback to a stale backup must be refused with %v, got %v", tc.want, err)
			}
			st, rerr := rolled.readState()
			if rerr != nil || !st.Restricted {
				t.Fatalf("store must be left restricted: %+v %v", st, rerr)
			}
		})
	}
}

func TestVerifyBackupRejectsTamperingAndIncompleteBackups(t *testing.T) {
	s, _, clock := liveStore(t)
	dest := filepath.Join(t.TempDir(), "backup")
	if _, err := s.Backup(dest); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dest, backupState)
	orig, _ := os.ReadFile(state)
	tampered := append([]byte(nil), orig...)
	tampered[len(tampered)/2] ^= 1
	if err := os.WriteFile(state, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(dest, clock.Now); !errors.Is(err, ErrBackupInvalid) {
		t.Fatalf("tampered state accepted: %v", err)
	}
	if err := os.WriteFile(state, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(dest, clock.Now); err != nil {
		t.Fatalf("restored bytes should verify: %v", err)
	}
	if err := os.Remove(filepath.Join(dest, backupManifest)); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(dest, clock.Now); !errors.Is(err, ErrBackupInvalid) {
		t.Fatalf("backup without manifest accepted: %v", err)
	}
}

func TestBackupRefusesNonEmptyDestinationAndBrokenAudit(t *testing.T) {
	s, dir, _ := liveStore(t)
	dest := t.TempDir()
	if err := os.WriteFile(filepath.Join(dest, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Backup(dest); err == nil {
		t.Fatal("backup into a non-empty directory accepted")
	}
	if _, err := os.Stat(filepath.Join(dest, backupManifest)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("refused backup left a manifest")
	}
	// A store whose audit chain no longer verifies is not backed up.
	raw, _ := os.ReadFile(filepath.Join(dir, "state.json"))
	broken := []byte(string(raw))
	for i := range broken {
		if i+6 < len(broken) && string(broken[i:i+6]) == `"hash"` {
			// flip one hex digit of the first audit hash value
			j := i + 9
			if broken[j] == 'a' {
				broken[j] = 'b'
			} else {
				broken[j] = 'a'
			}
			break
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), broken, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Backup(filepath.Join(t.TempDir(), "b2")); err == nil {
		t.Fatal("backup of a store with a broken audit chain accepted")
	}
}
