//go:build !unix

package monolithic0de

// lockHolderDead is conservative on platforms without a portable liveness
// probe: the 30s stale-lock takeover remains the only recovery path.
func (s *Store) lockHolderDead() bool { return false }
