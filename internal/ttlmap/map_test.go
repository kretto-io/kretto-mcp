package ttlmap

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeClock — a controlled clock: TTL tests do not depend on the wall clock.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

// TestMap_SetGetDelete checks the basic lifecycle of an entry.
//
// Route: Set -> Get(true) -> Delete -> Get(false)
func TestMap_SetGetDelete(t *testing.T) {
	m := New[string, int](Options[string, int]{})

	m.Set("a", 1)
	m.Set("b", 2)

	value, ok := m.Get("a")
	require.True(t, ok)
	require.Equal(t, 1, value)
	require.Equal(t, 2, m.Len())

	m.Delete("a")

	_, ok = m.Get("a")
	require.False(t, ok)
	require.Equal(t, 1, m.Len())
}

// TestMap_GetDropsExpired checks that an entry disappears by TTL: Get does not
// return it, and Len does not count it.
//
// Route: TTL -> Advance(TTL+1s) -> Get(false), Len(0)
func TestMap_GetDropsExpired(t *testing.T) {
	clock := newFakeClock()
	m := New[string, struct{}](Options[string, struct{}]{TTL: time.Minute, Now: clock.Now})

	m.Set("uid", struct{}{})
	require.Equal(t, 1, m.Len())

	clock.Advance(time.Minute + time.Second)

	_, ok := m.Get("uid")
	require.False(t, ok)
	require.Equal(t, 0, m.Len())
}

// TestMap_EvictsLeastRecentlyUsed checks LRU eviction: a read entry
// counts as used and is evicted last.
//
// Route: Capacity=2, Set(a),Set(b), Get(a), Set(c) -> b evicted, a alive
func TestMap_EvictsLeastRecentlyUsed(t *testing.T) {
	m := New[string, int](Options[string, int]{Capacity: 2})

	m.Set("a", 1)
	m.Set("b", 2)

	_, ok := m.Get("a")
	require.True(t, ok)

	m.Set("c", 3)

	_, ok = m.Get("b")
	require.False(t, ok, "the least recently used entry must be evicted")

	_, ok = m.Get("a")
	require.True(t, ok, "a read entry must not be evicted first")

	require.Equal(t, 2, m.Len())
}

// TestMap_LoadOrStoreIsAtomic checks dedup semantics: the first attempt
// stores the value, the repeated one returns the already stored value.
//
// Route: LoadOrStore(k) -> (v,false); LoadOrStore(k) -> (v,true), the value is not overwritten
func TestMap_LoadOrStoreIsAtomic(t *testing.T) {
	m := New[string, string](Options[string, string]{})

	first, loaded := m.LoadOrStore("uid", "first")
	require.False(t, loaded)
	require.Equal(t, "first", first)

	second, loaded := m.LoadOrStore("uid", "second")
	require.True(t, loaded)
	require.Equal(t, "first", second, "a repeated store must not overwrite the value")
}

// TestMap_RangeSkipsExpired checks that the walk returns only live entries and
// does not hold the lock during the callback (modifying the collection from the callback
// is allowed).
//
// Route: Range(fn) -> live entries only; fn may write to m
func TestMap_RangeSkipsExpired(t *testing.T) {
	clock := newFakeClock()
	m := New[string, int](Options[string, int]{TTL: time.Minute, Now: clock.Now})

	m.Set("old", 1)
	clock.Advance(2 * time.Minute)
	m.Set("fresh", 2)

	seen := make(map[string]int)

	m.Range(func(key string, value int) bool {
		seen[key] = value
		m.Set("from-callback", value)

		return true
	})

	require.Equal(t, map[string]int{"fresh": 2}, seen)
	require.Equal(t, 2, m.Len())
}

// TestMap_OnEvictCalledWithoutLock checks that OnEvict is called on every
// entry disappearance (LRU, TTL, Delete) and WITHOUT holding the lock: a callback
// that accesses the collection itself must not cause a deadlock.
//
// Route: eviction/expiry/Delete -> OnEvict(key); OnEvict -> m.Get (no deadlock)
func TestMap_OnEvictCalledWithoutLock(t *testing.T) {
	clock := newFakeClock()

	var (
		mu     sync.Mutex
		evicts []string
	)

	var m *Map[string, int]

	m = New[string, int](Options[string, int]{
		TTL:      time.Minute,
		Capacity: 2,
		Now:      clock.Now,
		OnEvict: func(key string, _ int) {
			mu.Lock()
			evicts = append(evicts, key)
			mu.Unlock()

			// Re-entering the collection from the callback: under the lock this would be a deadlock.
			m.Get(key)
		},
	})

	m.Set("lru", 1)
	m.Set("ttl", 2)
	m.Set("third", 3) // evicts "lru" by Capacity

	clock.Advance(2 * time.Minute) // "ttl" and "third" expire
	require.Equal(t, 0, m.Len())

	m.Set("deleted", 4)
	m.Delete("deleted")

	mu.Lock()
	defer mu.Unlock()

	require.ElementsMatch(t, []string{"lru", "ttl", "third", "deleted"}, evicts)
}

// TestMap_WithoutBoundsKeepsEverything checks that zero Options introduce
// neither a TTL nor a limit: the collection behaves like a plain map.
//
// Route: Options{} -> entries neither expire nor get evicted
func TestMap_WithoutBoundsKeepsEverything(t *testing.T) {
	clock := newFakeClock()
	m := New[string, int](Options[string, int]{Now: clock.Now})

	for i := range 100 {
		m.Set(fmt.Sprintf("key-%d", i), i)
	}

	clock.Advance(1000 * time.Hour)

	require.Equal(t, 100, m.Len())
}

// TestMap_StopIsIdempotent checks that background cleanup stops and
// a repeated Stop does not panic (closing a closed channel). Without Sweep, Stop is a no-op.
//
// Route: Stop(); Stop() -> no panic; New(Sweep>0) -> the goroutine is finished
func TestMap_StopIsIdempotent(t *testing.T) {
	noSweeper := New[string, int](Options[string, int]{})
	noSweeper.Stop()
	noSweeper.Stop()

	sweeper := New[string, int](Options[string, int]{TTL: time.Minute, Sweep: time.Hour})

	done := make(chan struct{})

	go func() {
		sweeper.Stop()
		sweeper.Stop()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not finish: the background goroutine did not stop")
	}
}

// TestMap_SweepRemovesExpired checks that Sweep returns the number of removed
// entries: a manual call is equivalent to the background one.
//
// Route: Sweep(now) -> count of removed expired entries
func TestMap_SweepRemovesExpired(t *testing.T) {
	clock := newFakeClock()
	m := New[string, int](Options[string, int]{TTL: time.Minute, Now: clock.Now})

	m.Set("a", 1)
	clock.Advance(30 * time.Second)
	m.Set("b", 2)

	require.Equal(t, 1, m.Sweep(clock.Now().Add(31*time.Second)), "only the first key expired")
	require.Equal(t, 1, m.Len())
}

// TestMap_SetPurgesExpiredGlobally checks that memory is freed on a store.
// Otherwise expired entries that are never accessed again would live until a restart —
// this is how ratelimit stores leaked after the background gc goroutine was dropped.
//
// Route: Set(a), Set(b) -> +2m -> Set(c) -> purging expired entries
func TestMap_SetPurgesExpiredGlobally(t *testing.T) {
	clock := newFakeClock()
	m := New[string, int](Options[string, int]{TTL: time.Minute, Now: clock.Now})

	m.Set("a", 1)
	m.Set("b", 2)

	clock.Advance(2 * time.Minute)

	require.Equal(t, 2, len(m.items), "before purging the expired entries are still there")

	m.Set("c", 3)

	require.Equal(t, 1, len(m.items), "Set must purge the expired entries")
}

// TestMap_RangeDoesNotMutate checks that the walk is a read path: it skips
// expired entries but does not delete them (Collector.Collect in Prometheus must be idempotent).
//
// Route: Range(fn) -> live entries, len(items) does not change
func TestMap_RangeDoesNotMutate(t *testing.T) {
	clock := newFakeClock()
	m := New[string, int](Options[string, int]{TTL: time.Minute, Now: clock.Now})

	m.Set("old", 1)
	clock.Advance(2 * time.Minute)

	seen := 0
	m.Range(func(string, int) bool {
		seen++

		return true
	})

	require.Equal(t, 0, seen, "expired entries must not get into the walk")
	require.Equal(t, 1, len(m.items), "Range must not delete entries")
	require.Equal(t, 0, m.Len(), "Len counts only live entries")
}
