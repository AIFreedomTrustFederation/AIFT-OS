//go:build unix

package monolithic0de

import (
	"context"
	"errors"
	"math/rand/v2"
	"sort"
	"sync"
	"time"
)

// genomeMatrix coordinates explicit dependency sets.
// It is not an authorization provider or transaction
// dispatcher. It owns no global execution queue.
type genomeMatrix struct {
	coordinator *resourceCoordinator
}

func newGenomeMatrix(
	directory string,
) (*genomeMatrix, error) {
	c, err := newResourceCoordinator(directory)
	if err != nil {
		return nil, err
	}

	return &genomeMatrix{
		coordinator: c,
	}, nil
}

// normalize validates and deduplicates dependencies.
// Deterministic ordering prevents inconsistent
// multi-resource acquisition ordering.
func (m *genomeMatrix) normalize(
	dependencies []string,
) ([]string, error) {
	if len(dependencies) == 0 {
		return nil, ErrInvalidRequest
	}

	seen := make(map[string]struct{})
	result := make([]string, 0, len(dependencies))

	for _, id := range dependencies {
		if _, err := m.coordinator.resourcePath(id); err != nil {
			return nil, err
		}

		if _, exists := seen[id]; exists {
			continue
		}

		seen[id] = struct{}{}
		result = append(result, id)
	}

	sort.Strings(result)

	return result, nil
}

// tryAcquireSet never waits for a dependency.
// Partial acquisitions are released immediately
// when any dependency cannot be acquired.
func (m *genomeMatrix) tryAcquireSet(
	dependencies []string,
) (func(), error) {
	ids, err := m.normalize(dependencies)
	if err != nil {
		return nil, err
	}

	releases := make([]func(), 0, len(ids))

	var once sync.Once

	releaseAll := func() {
		once.Do(func() {
			for i := len(releases) - 1; i >= 0; i-- {
				releases[i]()
			}
		})
	}

	for _, id := range ids {
		release, err := m.coordinator.tryAcquire(id)
		if err != nil {
			releaseAll()
			return nil, err
		}

		releases = append(releases, release)
	}

	return releaseAll, nil
}

// tryExecute performs immediate dependency-local work.
// Callers remain responsible for authorization and
// atomicity of the actual operation.
func (m *genomeMatrix) tryExecute(
	ctx context.Context,
	dependencies []string,
	execute func() error,
) error {
	if ctx == nil || execute == nil {
		return ErrInvalidRequest
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	release, err := m.tryAcquireSet(dependencies)
	if err != nil {
		return err
	}

	defer release()

	if err := ctx.Err(); err != nil {
		return err
	}

	return execute()
}

// executeContext permits caller-controlled waiting.
//
// No lock is retained between unsuccessful attempts.
// No mandatory deadline is imposed.
// No unrelated operation enters a shared queue.
func (m *genomeMatrix) executeContext(
	ctx context.Context,
	dependencies []string,
	execute func() error,
) error {
	if ctx == nil || execute == nil {
		return ErrInvalidRequest
	}

	ids, err := m.normalize(dependencies)
	if err != nil {
		return err
	}

	delay := time.Millisecond

	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		release, err := m.tryAcquireSet(ids)

		if err == nil {
			defer release()

			if err := ctx.Err(); err != nil {
				return err
			}

			// Never automatically retry a callback:
			// it may already have produced effects.
			return execute()
		}

		if !errors.Is(err, ErrStoreBusy) {
			return err
		}

		jitter := time.Duration(rand.Int64N(int64(delay) + 1))
		timer := time.NewTimer(delay + jitter)

		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()

		case <-timer.C:
		}

		if delay < 32*time.Millisecond {
			delay *= 2
		}
	}
}

// prepareAndExecute separates independent preparation
// from the short dependency-local commit boundary.
//
// Preparation must not perform protected mutations.
// The commit callback must revalidate current authority
// and resource revisions before producing effects.
//
// No authorization is implied by preparation.
func (m *genomeMatrix) prepareAndExecute(
	ctx context.Context,
	dependencies []string,
	prepare func(context.Context) (func() error, error),
) error {
	if ctx == nil || prepare == nil {
		return ErrInvalidRequest
	}

	ids, err := m.normalize(dependencies)
	if err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	commit, err := prepare(ctx)
	if err != nil {
		return err
	}

	if commit == nil {
		return ErrInvalidRequest
	}

	return m.executeContext(ctx, ids, commit)
}
