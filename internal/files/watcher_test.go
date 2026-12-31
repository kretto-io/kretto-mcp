package files

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFingerprintsOf_ExistingMissingAndEmpty checks fingerprints: an existing file, a missing file, an empty path
func TestFingerprintsOf_ExistingMissingAndEmpty(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cert.crt")
	require.NoError(t, os.WriteFile(path, []byte("data"), 0o600))

	fingerprints, err := FingerprintsOf(path, filepath.Join(dir, "absent.crt"), "")
	require.NoError(t, err)
	require.Len(t, fingerprints, 3)

	assert.True(t, fingerprints[0].Exists)
	assert.EqualValues(t, 4, fingerprints[0].Size)
	assert.False(t, fingerprints[1].Exists)
	assert.False(t, fingerprints[2].Exists)
}

// TestFingerprintsOf_StatError returns an error if stat fails not because the file is missing
func TestFingerprintsOf_StatError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	require.NoError(t, os.WriteFile(path, []byte("data"), 0o600))

	// ENOTDIR: a path "inside" a regular file
	_, err := FingerprintsOf(filepath.Join(path, "child"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to stat")
}

// TestWatcher_NoPaths does not start watching without paths
func TestWatcher_NoPaths(t *testing.T) {
	called := false
	watcher := NewWatcher(nil, 10*time.Millisecond, func() error { called = true; return nil }, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	watcher.Run(ctx)

	assert.False(t, called)
}

// TestWatcher_DefaultInterval substitutes the default interval
func TestWatcher_DefaultInterval(t *testing.T) {
	watcher := NewWatcher([]string{"cert.crt"}, 0, func() error { return nil }, nil)

	assert.Equal(t, DefaultWatchInterval, watcher.interval)
}

// TestWatcher_TriggersOnChange calls onChange when the file changes.
//
// Route: file changed -> FingerprintsOf -> onChange
func TestWatcher_TriggersOnChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cert.crt")
	require.NoError(t, os.WriteFile(path, []byte("first"), 0o600))

	changed := make(chan struct{}, 1)
	watcher := NewWatcher([]string{path}, 10*time.Millisecond, func() error {
		select {
		case changed <- struct{}{}:

		default:
		}

		return nil
	}, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan struct{})
	go func() {
		watcher.Run(ctx)
		close(done)
	}()

	// Rewrite the file (size and mtime change) until the first trigger — this way the test
	// does not depend on whether the watcher managed to take the initial fingerprint
	require.Eventually(t, func() bool {
		if err := os.WriteFile(path, []byte(fmt.Sprintf("content-%d", time.Now().UnixNano())), 0o600); err != nil {
			return false
		}

		select {
		case <-changed:
			return true

		default:
			return false
		}
	}, 3*time.Second, 20*time.Millisecond, "onChange must be called after file change")

	cancel()
	<-done
}

// TestWatcher_MissingFileAppears calls onChange when the file appears
func TestWatcher_MissingFileAppears(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cert.crt")

	changed := make(chan struct{}, 1)
	watcher := NewWatcher([]string{path}, 10*time.Millisecond, func() error {
		select {
		case changed <- struct{}{}:

		default:
		}

		return nil
	}, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go watcher.Run(ctx)

	require.Eventually(t, func() bool {
		if err := os.WriteFile(path, []byte("appeared"), 0o600); err != nil {
			return false
		}

		select {
		case <-changed:
			return true

		default:
			return false
		}
	}, 3*time.Second, 20*time.Millisecond, "onChange must be called when the file appears")
}

// TestWatcher_NoChangeNoCallback does not call onChange while the files have not changed
func TestWatcher_NoChangeNoCallback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cert.crt")
	require.NoError(t, os.WriteFile(path, []byte("stable"), 0o600))

	changed := make(chan struct{}, 1)
	watcher := NewWatcher([]string{path}, 10*time.Millisecond, func() error {
		select {
		case changed <- struct{}{}:

		default:
		}

		return nil
	}, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go watcher.Run(ctx)

	time.Sleep(150 * time.Millisecond)

	select {
	case <-changed:
		t.Fatal("onChange must not be called without file changes")

	default:
	}
}

// TestWatcher_RecoversAfterInitialStatError checks that an initial stat error does not stop
// the watcher: after the cause is fixed the file is watched again and a change triggers onChange.
//
// Route: FingerprintsOf (ENOTDIR) -> onError -> cause fixed -> onChange
func TestWatcher_RecoversAfterInitialStatError(t *testing.T) {
	dir := t.TempDir()

	// ENOTDIR: a path "inside" a regular file
	blocker := filepath.Join(dir, "blocker")
	require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))

	watched := filepath.Join(blocker, "cert.crt")

	changed := make(chan struct{}, 1)
	errCh := make(chan error, 1)

	watcher := NewWatcher([]string{watched}, 10*time.Millisecond, func() error {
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

	done := make(chan struct{})
	go func() {
		watcher.Run(ctx)
		close(done)
	}()

	// The initial stat error is delivered to onError
	select {
	case <-errCh:

	case <-time.After(2 * time.Second):
		t.Fatal("onError must be called for a stat error")
	}

	// The watcher must not finish because of the error
	select {
	case <-done:
		t.Fatal("watcher must not stop on a stat error")

	default:
	}

	// Fix the cause: a directory with the watched file instead of the file
	require.NoError(t, os.Remove(blocker))
	require.NoError(t, os.Mkdir(blocker, 0o755))
	require.NoError(t, os.WriteFile(watched, []byte("appeared"), 0o600))

	select {
	case <-changed:

	case <-time.After(3 * time.Second):
		t.Fatal("onChange must be called after the stat error is fixed")
	}

	cancel()
	<-done
}

// TestWatcher_ReportsError delivers a stat error to onError
func TestWatcher_ReportsError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	require.NoError(t, os.WriteFile(path, []byte("data"), 0o600))

	errCh := make(chan error, 1)
	watcher := NewWatcher([]string{filepath.Join(path, "child")}, 10*time.Millisecond, func() error { return nil }, func(err error) {
		errCh <- err
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go watcher.Run(ctx)

	select {
	case err := <-errCh:
		require.Error(t, err)

	case <-time.After(2 * time.Second):
		t.Fatal("onError was not called")
	}
}
