//go:build unix

package monolithic0de

import (
	"errors"
	"os"
	"syscall"
	"time"
)

// The lock inode must never be removed while any authority can use it.
func (s *Store) lock() error {
	f, err := os.OpenFile(s.lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			s.lockFile = f
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return err
		}
		if !time.Now().Before(deadline) {
			f.Close()
			return ErrStoreBusy
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (s *Store) unlock() {
	if s.lockFile != nil {
		_ = s.lockFile.Close()
		s.lockFile = nil
	}
}
