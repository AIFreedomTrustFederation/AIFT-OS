//go:build !ulptestclock

package monolithic0de

import "time"

// TestClockBuild is false in every normal build: the lease authority uses the
// system clock only.
const TestClockBuild = false

// ServerClock returns nil (system clock) outside the acceptance build.
func ServerClock() func() time.Time { return nil }
