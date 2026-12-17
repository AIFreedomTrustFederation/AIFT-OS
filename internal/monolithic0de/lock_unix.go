//go:build unix

package monolithic0de

import (
	"fmt"
	"os"
	"syscall"
)

// lockHolderDead reports whether the lock file names a process on this host
// that no longer exists. Unknown or unreadable holders are treated as alive.
func (s *Store) lockHolderDead() bool {
	data, err := os.ReadFile(s.lockPath)
	if err != nil {
		return false
	}
	var pid int
	var ts int64
	if n, _ := fmt.Sscanf(string(data), "%d %d", &pid, &ts); n < 1 || pid <= 0 || pid == os.Getpid() {
		return false
	}
	err = syscall.Kill(pid, 0)
	return err == syscall.ESRCH
}
