//go:build ulptestclock

package monolithic0de

import (
	"os"

	"strings"
	"time"
)

// TestClockBuild is true only in binaries built with -tags ulptestclock for
// real-process acceptance tests. Discovery reports it so such a binary can
// never be mistaken for a production authority.
const TestClockBuild = true

// ServerClock reads a fixed absolute test timestamp shared across restarts.
func ServerClock() func() time.Time {
	path := os.Getenv("AIFT_ULP_TEST_CLOCK_FILE")
	if path == "" {
		return nil
	}
	return func() time.Time {
		data, err := os.ReadFile(path)
		if err != nil {
			return time.Time{}
		}
		n, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(data)))
		if err != nil {
			return time.Time{}
		}
		return n
	}
}
