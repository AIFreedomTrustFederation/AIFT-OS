//go:build unix

package monolithic0de

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"
)

// The lock inode must never be removed while any authority can use it.
func (s *Store) lock() error {
	f, err := os.OpenFile(
		s.lockPath, os.O_CREATE|os.O_RDWR, 0600,
	)
	if err != nil {
		return err
	}

	for {
		err = syscall.Flock(
			int(f.Fd()), syscall.LOCK_EX,
		)

		if errors.Is(err, syscall.EINTR) {
			continue
		}

		if err != nil {
			_ = f.Close()
			return err
		}

		s.lockFile = f
		return nil
	}
}

func (s *Store) unlock() {
	if s.lockFile != nil {
		_ = s.lockFile.Close()
		s.lockFile = nil
	}
}

// sharedReadLock obtains an independent native read lock.
// Multiple readers can hold this lock simultaneously.
// Writers continue to use the same inode exclusively.
func (s *Store) sharedReadLock() (func(), error) {
	f, err := os.OpenFile(
		s.lockPath, os.O_CREATE|os.O_RDWR, 0600,
	)
	if err != nil {
		return nil, err
	}

	for {
		err = syscall.Flock(
			int(f.Fd()), syscall.LOCK_SH,
		)

		if errors.Is(err, syscall.EINTR) {
			continue
		}

		if err != nil {
			_ = f.Close()
			return nil, err
		}

		return func() {
			_ = f.Close()
		}, nil
	}
}

// tryLock attempts immediate exclusive acquisition.
// Contention is reported without imposing an authority deadline.
// Callers must serialize access to the Store's lockFile field.
func (s *Store) tryLock() error {
	f, err := os.OpenFile(
		s.lockPath, os.O_CREATE|os.O_RDWR, 0600,
	)
	if err != nil {
		return err
	}

	for {
		err = syscall.Flock(
			int(f.Fd()),
			syscall.LOCK_EX|syscall.LOCK_NB,
		)

		if errors.Is(err, syscall.EINTR) {
			continue
		}

		if err != nil {
			_ = f.Close()

			if errors.Is(err, syscall.EWOULDBLOCK) ||
				errors.Is(err, syscall.EAGAIN) {
				return ErrStoreBusy
			}

			return err
		}

		s.lockFile = f
		return nil
	}
}

// acquireFileContext acquires the existing authority inode.
// Cancellation affects waiting, not authority validity.
// No mandatory deadline is imposed.
func (s *Store) acquireFileContext(
	ctx context.Context,
	mode int,
) (*os.File, error) {
	if ctx == nil {
		return nil, ErrInvalidRequest
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	f, err := os.OpenFile(
		s.lockPath,
		os.O_CREATE|os.O_RDWR,
		0600,
	)
	if err != nil {
		return nil, err
	}

	acquired := false
	defer func() {
		if !acquired {
			_ = f.Close()
		}
	}()

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		err = syscall.Flock(
			int(f.Fd()),
			mode|syscall.LOCK_NB,
		)

		if err == nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}

			acquired = true
			return f, nil
		}

		if errors.Is(err, syscall.EINTR) {
			continue
		}

		if !errors.Is(err, syscall.EWOULDBLOCK) &&
			!errors.Is(err, syscall.EAGAIN) {
			return nil, err
		}

		// Retry cadence is not an authority deadline.
		timer := time.NewTimer(10 * time.Millisecond)

		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

// Caller must serialize access to lockFile.
func (s *Store) lockContext(
	ctx context.Context,
) error {
	f, err := s.acquireFileContext(
		ctx, syscall.LOCK_EX,
	)
	if err != nil {
		return err
	}

	s.lockFile = f
	return nil
}

func (s *Store) sharedReadLockContext(
	ctx context.Context,
) (func(), error) {
	f, err := s.acquireFileContext(
		ctx, syscall.LOCK_SH,
	)
	if err != nil {
		return nil, err
	}

	return func() {
		_ = f.Close()
	}, nil
}
