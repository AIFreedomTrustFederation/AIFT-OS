//go:build aift_crash_test

package monolithic0de

import (
	"os"
	"syscall"
)

func crashPoint(point string) {
	if os.Getenv("AIFT_CRASH_POINT") == point {
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	}
}
