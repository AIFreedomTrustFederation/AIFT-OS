//go:build ulptestclock

package monolithic0de

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// TestClockBuild is true only in binaries built with -tags ulptestclock for
// real-process acceptance tests. Discovery reports it so such a binary can
// never be mistaken for a production authority.
const TestClockBuild = true

// ServerClock returns the system clock advanced by the whole number of seconds
// stored in $AIFT_ULP_TEST_CLOCK_FILE (re-read on every call).
func ServerClock() func() time.Time {
	path := os.Getenv("AIFT_ULP_TEST_CLOCK_FILE")
	if path == "" {
		return nil
	}
	return func() time.Time {
		data, err := os.ReadFile(path)
		if err != nil {
			return time.Now()
		}
		n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
		if err != nil {
			return time.Now()
		}
		return time.Now().Add(time.Duration(n) * time.Second)
	}
}
