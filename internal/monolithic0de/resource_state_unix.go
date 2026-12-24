//go:build unix

package monolithic0de

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
)

// resourceState is an independently versioned record.
//
// This storage primitive does not grant authority.
// Production mutation requires authorization,
// fencing, revocation and replay enforcement.
type resourceState struct {
	Version  int             `json:"version"`
	ID       string          `json:"id"`
	Revision int64           `json:"revision"`
	Value    json.RawMessage `json:"value"`
	Previous string          `json:"previous,omitempty"`
	Digest   string          `json:"digest"`
}

type resourceStateStore struct {
	directory   string
	coordinator *resourceCoordinator
}

var errResourceCommitUncertain = errors.New(
	"monolithic0de: resource commit durability uncertain",
)

func newResourceStateStore(
	directory string,
) (*resourceStateStore, error) {
	if directory == "" {
		return nil, ErrInvalidRequest
	}

	absolute, err := filepath.Abs(directory)
	if err != nil {
		return nil, err
	}

	records := filepath.Join(absolute, "records")

	if err := os.MkdirAll(records, 0700); err != nil {
		return nil, err
	}

	coordinator, err := newResourceCoordinator(
		filepath.Join(absolute, "locks"),
	)
	if err != nil {
		return nil, err
	}

	return &resourceStateStore{
		directory:   records,
		coordinator: coordinator,
	}, nil
}

func (s *resourceStateStore) path(
	id string,
) (string, error) {
	if _, err := s.coordinator.resourcePath(id); err != nil {
		return "", err
	}

	digest := sha256.Sum256([]byte(
		"aift.resource.state.v1:" + id,
	))

	return filepath.Join(
		s.directory,
		hex.EncodeToString(digest[:])+".json",
	), nil
}

func resourceStateDigest(
	state resourceState,
) (string, error) {
	state.Digest = ""

	data, err := json.Marshal(state)
	if err != nil {
		return "", err
	}

	hash := sha256.Sum256(data)

	return hex.EncodeToString(hash[:]), nil
}

// read observes either the previous committed record
// or the next committed record through atomic rename.
//
// No global reader lock is required.
func (s *resourceStateStore) read(
	id string,
) (resourceState, error) {
	path, err := s.path(id)
	if err != nil {
		return resourceState{}, err
	}

	data, err := os.ReadFile(path)

	if errors.Is(err, os.ErrNotExist) {
		return resourceState{}, ErrResourceNotFound
	}

	if err != nil {
		return resourceState{}, err
	}

	var state resourceState

	if err := json.Unmarshal(data, &state); err != nil {
		return resourceState{}, ErrCorrupt
	}

	if state.Version != 1 ||
		state.ID != id ||
		state.Revision < 1 ||
		!json.Valid(state.Value) {
		return resourceState{}, ErrCorrupt
	}

	if state.Revision == 1 && state.Previous != "" {
		return resourceState{}, ErrCorrupt
	}

	if state.Revision > 1 {
		previous, err := hex.DecodeString(state.Previous)

		if err != nil || len(previous) != sha256.Size {
			return resourceState{}, ErrCorrupt
		}
	}

	digest, err := resourceStateDigest(state)

	if err != nil || digest != state.Digest {
		return resourceState{}, ErrCorrupt
	}

	return state, nil
}

// writeAtomic publishes a complete record through
// a same-directory rename and durability barriers.
//
// A post-rename failure is reported as uncertain,
// not as a safely aborted mutation.
func (s *resourceStateStore) writeAtomic(
	path string,
	state resourceState,
) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}

	f, err := os.CreateTemp(
		s.directory,
		".resource-*",
	)
	if err != nil {
		return err
	}

	temporary := f.Name()

	defer os.Remove(temporary)
	defer f.Close()

	if err := f.Chmod(0600); err != nil {
		return err
	}

	if _, err := f.Write(data); err != nil {
		return err
	}

	if err := f.Sync(); err != nil {
		return err
	}

	if err := f.Close(); err != nil {
		return err
	}

	directory, err := os.Open(s.directory)
	if err != nil {
		return err
	}
	defer directory.Close()

	if err := os.Rename(temporary, path); err != nil {
		return err
	}

	if err := directory.Sync(); err != nil {
		return fmt.Errorf(
			"%w: %v",
			errResourceCommitUncertain,
			err,
		)
	}

	return nil
}

// compareAndSwap never waits for another resource.
//
// expected == 0 creates a previously absent record.
// expected > 0 updates only that exact revision.
//
// A busy resource returns ErrStoreBusy immediately.
// A stale revision returns ErrRevisionMismatch.
//
// This is a storage-level primitive, not a public
// authorization or execution endpoint.

func (s *resourceStateStore) compareAndSwap(
	id string,
	expected int64,
	value json.RawMessage,
) (resourceState, error) {
	release, err := s.coordinator.tryAcquire(id)
	if err != nil {
		return resourceState{}, err
	}
	defer release()

	return s.compareAndSwapHeld(id, expected, value)
}

// compareAndSwapHeld requires ownership of the
// canonical resource lock. It grants no authority.
func (s *resourceStateStore) compareAndSwapHeld(
	id string,
	expected int64,
	value json.RawMessage,
) (resourceState, error) {
	if expected < 0 || expected == math.MaxInt64 || !json.Valid(value) {
		return resourceState{}, ErrInvalidRequest
	}

	path, err := s.path(id)
	if err != nil {
		return resourceState{}, err
	}

	current, err := s.read(id)

	if errors.Is(err, ErrResourceNotFound) {
		if expected != 0 {
			return resourceState{}, ErrRevisionMismatch
		}

		current = resourceState{}
	} else if err != nil {
		return resourceState{}, err
	} else if current.Revision != expected {
		return resourceState{}, ErrRevisionMismatch
	}

	next := resourceState{
		Version:  1,
		ID:       id,
		Revision: expected + 1,
		Value:    append(json.RawMessage(nil), value...),
		Previous: current.Digest,
	}

	next.Digest, err = resourceStateDigest(next)
	if err != nil {
		return resourceState{}, err
	}

	if err := s.writeAtomic(path, next); err != nil {
		return resourceState{}, err
	}

	return next, nil
}

// matrix shares the state store's lock namespace.
func (s *resourceStateStore) matrix() *genomeMatrix {
	return &genomeMatrix{
		coordinator: s.coordinator,
	}
}

// commitResource coordinates validation and one
// resource mutation under a shared dependency set.
// It is not a production authorization endpoint.
func (s *resourceStateStore) commitResource(
	ctx context.Context,
	id string,
	expected int64,
	value json.RawMessage,
	dependencies []string,
	validate func() error,
	wait bool,
) (resourceState, error) {
	if ctx == nil || validate == nil {
		return resourceState{}, ErrInvalidRequest
	}

	if expected < 0 || expected == math.MaxInt64 || !json.Valid(value) {
		return resourceState{}, ErrInvalidRequest
	}

	ids := append([]string(nil), dependencies...)
	ids = append(ids, id)

	payload := append(json.RawMessage(nil), value...)

	var committed resourceState

	execute := func() error {
		if err := validate(); err != nil {
			return err
		}

		if err := ctx.Err(); err != nil {
			return err
		}

		var err error

		committed, err = s.compareAndSwapHeld(
			id, expected, payload,
		)

		return err
	}

	m := s.matrix()

	var err error

	if wait {
		err = m.executeContext(ctx, ids, execute)
	} else {
		err = m.tryExecute(ctx, ids, execute)
	}

	return committed, err
}
