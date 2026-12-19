//go:build !unix

package nervous

import (
	"os"
)

func acquireLock(dir string) (*os.File, error) {
	f, err := os.OpenFile(dir+"/store.lock", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		if os.IsExist(err) {
			return nil, ErrStoreLocked
		}
		return nil, err
	}
	return f, nil
}

func unlockStoreFile(f *os.File, lockPath string) error {
	if err := f.Close(); err != nil {
		return err
	}
	return os.Remove(lockPath)
}
