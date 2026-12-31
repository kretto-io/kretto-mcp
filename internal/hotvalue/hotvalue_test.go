package hotvalue

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestValue_NewIsLoaded — the value from the constructor is available immediately
func TestValue_NewIsLoaded(t *testing.T) {
	value := New("creds")

	current, loaded := value.Get()
	require.True(t, loaded)
	assert.Equal(t, "creds", current)
	assert.True(t, value.Loaded())
}

// TestValue_NewEmptyIsNotLoaded — an empty value returns nothing
func TestValue_NewEmptyIsNotLoaded(t *testing.T) {
	value := NewEmpty[string]()

	current, loaded := value.Get()
	assert.False(t, loaded)
	assert.Empty(t, current)
	assert.False(t, value.Loaded())
}

// TestValue_StoreNotifiesListeners — Store notifies all listeners with the applied value
func TestValue_StoreNotifiesListeners(t *testing.T) {
	value := NewEmpty[string]()

	var first, second []string

	value.OnChange(func(v string) { first = append(first, v) })
	value.OnChange(func(v string) { second = append(second, v) })

	assert.Empty(t, first, "there must be no notifications before the first Store")
	assert.Empty(t, second)

	value.Store("one")
	value.Store("two")

	assert.Equal(t, []string{"one", "two"}, first)
	assert.Equal(t, []string{"one", "two"}, second)
	assert.True(t, value.Loaded())
}

// TestValue_OnChangeReplaysCurrentValue — a subscription after Store immediately gets the current value
func TestValue_OnChangeReplaysCurrentValue(t *testing.T) {
	value := NewEmpty[string]()
	value.Store("current")

	var got []string

	value.OnChange(func(v string) { got = append(got, v) })

	assert.Equal(t, []string{"current"}, got)
}

// TestValue_ResetKeepsListenersSilent — Reset clears the value but does not touch subscribers
func TestValue_ResetKeepsListenersSilent(t *testing.T) {
	value := New("current")

	var got []string

	value.OnChange(func(v string) { got = append(got, v) })
	require.Equal(t, []string{"current"}, got, "a subscription to a loaded value calls the listener immediately")

	value.Reset()

	current, loaded := value.Get()
	assert.False(t, loaded)
	assert.Empty(t, current)
	assert.Equal(t, []string{"current"}, got, "Reset does not notify listeners")
}

// TestValue_ClearNotifiesWithZero — Clear resets the value and notifies with a zero value
func TestValue_ClearNotifiesWithZero(t *testing.T) {
	value := New("current")

	var got []string

	value.OnChange(func(v string) { got = append(got, v) })
	value.Clear()

	assert.Equal(t, []string{"current", ""}, got)
	assert.False(t, value.Loaded())
}

// TestValue_ListenerReadsSnapshotWithoutDeadlock — the callback can read the value:
// notification happens outside the lock
func TestValue_ListenerReadsSnapshotWithoutDeadlock(t *testing.T) {
	value := NewEmpty[int]()

	var seen int
	var loadedInCallback bool

	value.OnChange(func(v int) {
		current, loaded := value.Get()
		seen = current
		loadedInCallback = loaded

		require.Equal(t, v, current)
	})

	value.Store(42)

	assert.Equal(t, 42, seen)
	assert.True(t, loadedInCallback)
}

// TestValue_ConcurrentStoreAndGet — no races with concurrent Store/Get/OnChange
// (checked under -race)
func TestValue_ConcurrentStoreAndGet(t *testing.T) {
	value := NewEmpty[int]()

	const workers = 8

	var wg sync.WaitGroup

	wg.Add(workers * 3)

	for i := 0; i < workers; i++ {
		go func(n int) {
			defer wg.Done()

			for j := 0; j < 100; j++ {
				value.Store(n*100 + j)
			}
		}(i)
	}

	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()

			for j := 0; j < 100; j++ {
				_, _ = value.Get()
				_ = value.Loaded()
			}
		}()
	}

	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()

			for j := 0; j < 100; j++ {
				value.OnChange(func(int) {})
			}
		}()
	}

	wg.Wait()

	assert.True(t, value.Loaded())
}
