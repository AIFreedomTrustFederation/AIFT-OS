//go:build !aift_crash_test

package monolithic0de

// crashPoint is a no-op in normal builds. The aift_crash_test build replaces
// it with a self-kill so integration tests can terminate a real process at a
// durable transaction boundary without adding test hooks to production paths.
func crashPoint(string) {}
