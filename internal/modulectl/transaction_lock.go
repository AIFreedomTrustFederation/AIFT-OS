package modulectl

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// lockTransaction serializes cooperating processes/operations that share a
// grant. It is advisory across processes using the same lifecycle root and
// grant, and does not replace per-state locking.
func (m *Manager) lockTransaction(grantID string) (*os.File, error) {
	if grantID == "" {
		return nil, fmt.Errorf("transaction grant id is required")
	}
	dir := filepath.Join(m.Root, "transactions", "locks")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(grantID))
	path := filepath.Join(dir, hex.EncodeToString(sum[:])+".lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if err == syscall.EAGAIN || err == syscall.EWOULDBLOCK {
			return nil, ErrTransactionInProgress
		}
		return nil, err
	}
	return f, nil
}

func unlockTransaction(f *os.File) {
	if f == nil {
		return
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}
