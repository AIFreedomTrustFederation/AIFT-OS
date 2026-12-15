//go:build unix

package nervous

import (
	"os"
	"syscall"
)

func acquireLock(dir string) (*os.File, error) {
	f, err := os.OpenFile(dir+"/store.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
			return nil, ErrStoreLocked
		}
		return nil, err
	}
	return f, nil
}

func unlockStoreFile(f *os.File, _ string) error {
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
