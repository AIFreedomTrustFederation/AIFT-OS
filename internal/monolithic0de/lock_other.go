//go:build !unix

package monolithic0de

import "context"

// Unsupported platforms must fail closed.
func (s *Store) lock() error { return ErrStoreBusy }
func (s *Store) unlock()     {}

func (s *Store) sharedReadLock() (func(), error) {
	return nil, ErrStoreBusy
}

// Unsupported platforms fail closed.
func (s *Store) tryLock() error {
	return ErrStoreBusy
}

func (s *Store) lockContext(
	ctx context.Context,
) error {
	if ctx == nil {
		return ErrInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return ErrStoreBusy
}

func (s *Store) sharedReadLockContext(
	ctx context.Context,
) (func(), error) {
	return nil, s.lockContext(ctx)
}
