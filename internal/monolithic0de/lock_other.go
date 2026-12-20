//go:build !unix

package monolithic0de

// Unsupported platforms must fail closed.
func (s *Store) lock() error { return ErrStoreBusy }
func (s *Store) unlock()     {}
