//go:build unix

package monolithic0de

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO in place of a backup file used to make VerifyBackup block forever.
func TestVerifyBackupRejectsFIFOWithoutBlocking(t *testing.T) {
	s, _, clock := liveStore(t)
	dest := filepath.Join(t.TempDir(), "backup")
	if _, err := s.Backup(dest); err != nil {
		t.Fatal(err)
	}
	w := filepath.Join(dest, backupWitness)
	if err := os.Remove(w); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(w, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	done := make(chan error, 1)
	go func() { _, err := VerifyBackup(dest, clock.Now); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrBackupInvalid) {
			t.Fatalf("FIFO must be rejected, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("VerifyBackup blocked on a FIFO")
	}
}
