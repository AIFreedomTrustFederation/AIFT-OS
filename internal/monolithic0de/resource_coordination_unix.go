//go:build unix

package monolithic0de

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// resourceCoordinator coordinates individual canonical
// resource identities without a global execution lock.
//
// All cooperating processes must use the same trusted
// coordination directory and canonical resource identities.
//
// This primitive does not grant authority.
type resourceCoordinator struct {
	directory string
}

func newResourceCoordinator(
	directory string,
) (*resourceCoordinator, error) {
	if directory == "" {
		return nil, ErrInvalidRequest
	}

	absolute, err := filepath.Abs(directory)
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(absolute, 0700); err != nil {
		return nil, err
	}

	return &resourceCoordinator{
		directory: absolute,
	}, nil
}

// resourcePath isolates resources and prevents resource
// identifiers from being interpreted as filesystem paths.
func (c *resourceCoordinator) resourcePath(
	resource string,
) (string, error) {
	if resource == "" ||
		strings.TrimSpace(resource) != resource ||
		strings.ContainsRune(resource, 0) ||
		len(resource) > 4096 {
		return "", ErrInvalidRequest
	}

	digest := sha256.Sum256([]byte(
		"aift.resource.coordination.v1:" + resource,
	))

	return filepath.Join(
		c.directory,
		hex.EncodeToString(digest[:])+".lock",
	), nil
}

// acquire waits only for the specified resource.
// Cancellation is optional and never revokes ownership
// after successful acquisition.
func (c *resourceCoordinator) acquire(
	ctx context.Context,
	resource string,
) (func(), error) {
	path, err := c.resourcePath(resource)
	if err != nil {
		return nil, err
	}

	// Reuse the validated V26.7a acquisition primitive.
	// This Store instance contains only the resource lock
	// path and is not an authoritative state store.
	lock := &Store{lockPath: path}

	f, err := lock.acquireFileContext(
		ctx,
		syscall.LOCK_EX,
	)
	if err != nil {
		return nil, err
	}

	var once sync.Once

	return func() {
		once.Do(func() {
			_ = f.Close()
		})
	}, nil
}

// tryAcquire reports contention immediately.
// It never enters a global waiting queue.
func (c *resourceCoordinator) tryAcquire(
	resource string,
) (func(), error) {
	path, err := c.resourcePath(resource)
	if err != nil {
		return nil, err
	}

	f, err := os.OpenFile(
		path,
		os.O_CREATE|os.O_RDWR,
		0600,
	)
	if err != nil {
		return nil, err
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
				return nil, ErrStoreBusy
			}

			return nil, err
		}

		var once sync.Once

		return func() {
			once.Do(func() {
				_ = f.Close()
			})
		}, nil
	}
}
