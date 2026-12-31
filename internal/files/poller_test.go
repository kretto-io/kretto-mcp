package files

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dirPaths returns a "list directory files" function — like the caller's directory walk
func dirPaths(t *testing.T, dir string) func() ([]string, error) {
	t.Helper()

	return func() ([]string, error) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}

		paths := make([]string, 0, len(entries))
		for _, entry := range entries {
			paths = append(paths, filepath.Join(dir, entry.Name()))
		}

		return paths, nil
	}
}

// TestPoller_TriggersOnChangeForDynamicPaths checks the basic scenario: the path set
// is computed on every tick, a file change triggers onChange.
//
// Route: Poller(paths=dir) -> file change -> FingerprintsOf -> onChange
func TestPoller_TriggersOnChangeForDynamicPaths(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "password")
	require.NoError(t, os.WriteFile(path, []byte("old"), 0o600))

	changed := make(chan struct{}, 1)
	poller := NewPoller(dirPaths(t, dir), nil, 10*time.Millisecond, func() error {
		select {
		case changed <- struct{}{}:

		default:
		}

		return nil
	}, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go poller.Run(ctx)

	require.Eventually(t, func() bool {
		if err := os.WriteFile(path, []byte("rotated-value"), 0o600); err != nil {
			return false
		}

		select {
		case <-changed:
			return true

		default:
			return false
		}
	}, 3*time.Second, 20*time.Millisecond)
}

// TestPoller_InitialBaselineNotLost checks that a change between data load and
// Poller start is not lost: the baseline comes from initial rather than being taken at start.
//
// Route: FingerprintsOf -> file changed -> NewPoller(initial) -> onChange on the first tick
func TestPoller_InitialBaselineNotLost(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "password")
	require.NoError(t, os.WriteFile(path, []byte("old"), 0o600))

	initial, err := FingerprintsOf(path)
	require.NoError(t, err)

	// The rotation happened BEFORE the watcher started
	require.NoError(t, os.WriteFile(path, []byte("rotated-before-run"), 0o600))

	changed := make(chan struct{}, 1)
	poller := NewPoller(dirPaths(t, dir), initial, 10*time.Millisecond, func() error {
		select {
		case changed <- struct{}{}:

		default:
		}

		return nil
	}, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go poller.Run(ctx)

	select {
	case <-changed:

	case <-time.After(3 * time.Second):
		t.Fatal("onChange must fire for a change that happened before Run")
	}
}

// TestPoller_ReportsErrorAndKeepsRunning checks that a path retrieval error goes to onError
// while the watcher keeps running.
//
// Route: paths() -> error -> onError -> paths() -> ok -> change -> onChange
func TestPoller_ReportsErrorAndKeepsRunning(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "password")
	require.NoError(t, os.WriteFile(path, []byte("old"), 0o600))

	failing := &atomic.Bool{}
	failing.Store(true)
	errCh := make(chan error, 1)
	changed := make(chan struct{}, 1)

	poller := NewPoller(func() ([]string, error) {
		if failing.Load() {
			return nil, errors.New("boom")
		}

		return dirPaths(t, dir)()
	}, nil, 10*time.Millisecond, func() error {
		select {
		case changed <- struct{}{}:

		default:
		}

		return nil
	}, func(err error) {
		select {
		case errCh <- err:

		default:
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go poller.Run(ctx)

	select {
	case err := <-errCh:
		require.Error(t, err)

	case <-time.After(2 * time.Second):
		t.Fatal("onError must be called")
	}

	failing.Store(false)

	require.Eventually(t, func() bool {
		if err := os.WriteFile(path, []byte("rotated-value"), 0o600); err != nil {
			return false
		}

		select {
		case <-changed:
			return true

		default:
			return false
		}
	}, 3*time.Second, 20*time.Millisecond)
}

// TestPoller_NoPathsFuncOrCallback does not start the loop without mandatory dependencies
func TestPoller_NoPathsFuncOrCallback(t *testing.T) {
	assert.NotPanics(t, func() {
		NewPoller(nil, nil, 10*time.Millisecond, func() error { return nil }, nil).Run(context.Background())
		NewPoller(dirPaths(t, t.TempDir()), nil, 10*time.Millisecond, nil, nil).Run(context.Background())
	})
}

// TestPoller_RetriesWhileCallbackFails checks retrying the application: while onChange returns
// an error, the baseline does not advance and the next tick tries again even though the files no longer change.
//
// Route: FingerprintsOf(old) -> NewPoller(initial) -> file changed -> onChange(error) x2 ->
// onChange(nil) -> no more retries
func TestPoller_RetriesWhileCallbackFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "password")
	require.NoError(t, os.WriteFile(path, []byte("old"), 0o600))

	initial, err := FingerprintsOf(path)
	require.NoError(t, err)

	var calls atomic.Int32

	applied := make(chan struct{}, 1)

	poller := NewPoller(dirPaths(t, dir), initial, 10*time.Millisecond, func() error {
		if calls.Add(1) <= 2 {
			return errors.New("reload failed")
		}

		select {
		case applied <- struct{}{}:

		default:
		}

		return nil
	}, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go poller.Run(ctx)

	// The only file change: after that the fingerprint is stable, and retries come from errors
	require.NoError(t, os.WriteFile(path, []byte("rotated-value"), 0o600))

	select {
	case <-applied:

	case <-time.After(3 * time.Second):
		t.Fatal("onChange must be retried while it returns an error")
	}

	assert.EqualValues(t, 3, calls.Load(), "two failures and one success")

	// After success the baseline is advanced — there are no retries
	time.Sleep(100 * time.Millisecond)
	assert.EqualValues(t, 3, calls.Load(), "there must be no retries after a successful application")
}

// TestPoller_CallbackErrorIsNotReported pins the contract: the owner reports the application error
// (it has the context), while onError receives only fingerprint errors.
func TestPoller_CallbackErrorIsNotReported(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "password")
	require.NoError(t, os.WriteFile(path, []byte("old"), 0o600))

	initial, err := FingerprintsOf(path)
	require.NoError(t, err)

	var reported atomic.Int32

	failed := make(chan struct{}, 1)

	poller := NewPoller(dirPaths(t, dir), initial, 10*time.Millisecond, func() error {
		select {
		case failed <- struct{}{}:

		default:
		}

		return errors.New("reload failed")
	}, func(error) { reported.Add(1) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go poller.Run(ctx)

	require.NoError(t, os.WriteFile(path, []byte("rotated-value"), 0o600))

	select {
	case <-failed:

	case <-time.After(3 * time.Second):
		t.Fatal("onChange must be called")
	}

	time.Sleep(50 * time.Millisecond)

	assert.Zero(t, reported.Load(), "the owner reports the application error itself")
}

// TestEqualFingerprints checks comparing fingerprint sets
func TestEqualFingerprints(t *testing.T) {
	a := []Fingerprint{{Size: 1, Exists: true}, {Size: 2, Exists: true}}
	b := []Fingerprint{{Size: 1, Exists: true}, {Size: 2, Exists: true}}
	c := []Fingerprint{{Size: 1, Exists: true}, {Size: 3, Exists: true}}

	assert.True(t, EqualFingerprints(a, b))
	assert.False(t, EqualFingerprints(a, c))
	assert.False(t, EqualFingerprints(a, a[:1]))
	assert.True(t, EqualFingerprints(nil, nil))
}
