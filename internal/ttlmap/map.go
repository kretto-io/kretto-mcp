package ttlmap

import (
	"container/list"
	"sync"
	"time"
)

// Options sets the collection limits. A zero value means the matching limit is
// absent
type Options[K comparable, V any] struct {
	// TTL is the entry lifetime from the last Set. 0 means entries never expire
	TTL time.Duration

	// Capacity is the entry limit; on overflow the least recently used one is evicted
	// (Get/Set move the entry to the front). 0 means no limit
	Capacity int

	// Sweep is the background purge interval for expired entries. 0 means lazy only
	Sweep time.Duration

	// Now is the time source. nil means time.Now
	Now func() time.Time

	// OnEvict runs for every removed entry: by TTL, by LRU or through Delete
	OnEvict func(key K, value V)
}

// item is a collection entry, held in a list.Element and in items by key
type item[K comparable, V any] struct {
	key       K
	value     V
	expiresAt time.Time
	expiring  bool
}

// pair is an entry snapshot for Range
type pair[K comparable, V any] struct {
	key   K
	value V
}

// eviction is an entry removed under the lock but not handed to OnEvict yet
type eviction[K comparable, V any] struct {
	key   K
	value V
}

// Map is a map with TTL and LRU
type Map[K comparable, V any] struct {
	mu    sync.Mutex
	items map[K]*list.Element
	order *list.List

	opts Options[K, V]
	now  func() time.Time

	pending   []eviction[K, V]
	lastPurge time.Time

	stopOnce sync.Once
	stop     chan struct{}
	done     chan struct{}
}

// New creates the collection
func New[K comparable, V any](opts Options[K, V]) *Map[K, V] {
	if opts.TTL < 0 {
		opts.TTL = 0
	}

	if opts.Capacity < 0 {
		opts.Capacity = 0
	}

	if opts.Sweep < 0 {
		opts.Sweep = 0
	}

	now := opts.Now
	if now == nil {
		now = time.Now
	}

	m := &Map[K, V]{
		items: make(map[K]*list.Element),
		order: list.New(),
		opts:  opts,
		now:   now,
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}

	if opts.Sweep > 0 {
		go m.sweeper()
	} else {
		close(m.done)
	}

	return m
}

// Get returns the value and whether it exists
func (m *Map[K, V]) Get(key K) (V, bool) {
	m.mu.Lock()

	element, ok := m.items[key]
	if !ok {
		m.mu.Unlock()

		var zero V

		return zero, false
	}

	it := element.Value.(*item[K, V])
	if m.expired(it, m.now()) {
		m.removeLocked(element)
		m.unlock()

		var zero V

		return zero, false
	}

	m.order.MoveToFront(element)
	value := it.value
	m.unlock()

	return value, true
}

// Set stores the value and refreshes the entry TTL
func (m *Map[K, V]) Set(key K, value V) {
	m.mu.Lock()

	// Cleanup point on the write path: before both insert and update
	m.purgeOnWriteLocked()

	if element, ok := m.items[key]; ok {
		it := element.Value.(*item[K, V])
		it.value = value
		it.expiresAt, it.expiring = m.expiry(m.now())
		m.order.MoveToFront(element)
		m.unlock()

		return
	}

	it := &item[K, V]{
		key:   key,
		value: value,
	}
	it.expiresAt, it.expiring = m.expiry(m.now())
	m.items[key] = m.order.PushFront(it)

	if m.opts.Capacity > 0 && m.order.Len() > m.opts.Capacity {
		m.evictLocked(m.order.Len() - m.opts.Capacity)
	}

	m.unlock()
}

// LoadOrStore checks the key and stores the value atomically
func (m *Map[K, V]) LoadOrStore(key K, value V) (V, bool) {
	m.mu.Lock()

	if element, ok := m.items[key]; ok {
		it := element.Value.(*item[K, V])
		if !m.expired(it, m.now()) {
			m.order.MoveToFront(element)
			existing := it.value
			m.unlock()

			return existing, true
		}

		m.removeLocked(element)
	}

	it := &item[K, V]{
		key:   key,
		value: value,
	}
	it.expiresAt, it.expiring = m.expiry(m.now())
	m.items[key] = m.order.PushFront(it)

	if m.opts.Capacity > 0 && m.order.Len() > m.opts.Capacity {
		m.evictLocked(m.order.Len() - m.opts.Capacity)
	}

	m.unlock()

	return value, false
}

// Delete removes the entry when present
func (m *Map[K, V]) Delete(key K) {
	m.mu.Lock()

	if element, ok := m.items[key]; ok {
		m.removeLocked(element)
	}

	m.unlock()
}

// Len returns the number of live entries
func (m *Map[K, V]) Len() int {
	m.mu.Lock()

	now := m.now()
	count := 0

	for element := m.order.Front(); element != nil; element = element.Next() {
		if !m.expired(element.Value.(*item[K, V]), now) {
			count++
		}
	}

	m.unlock()

	return count
}

// Range walks the live entries without holding the lock
func (m *Map[K, V]) Range(fn func(key K, value V) bool) {
	if fn == nil {
		return
	}

	m.mu.Lock()

	now := m.now()
	snapshot := make([]pair[K, V], 0, len(m.items))

	for element := m.order.Front(); element != nil; element = element.Next() {
		it := element.Value.(*item[K, V])
		if m.expired(it, now) {
			continue
		}

		snapshot = append(snapshot, pair[K, V]{key: it.key, value: it.value})
	}

	m.unlock()

	for _, p := range snapshot {
		if !fn(p.key, p.value) {
			return
		}
	}
}

// Sweep removes the entries expired relative to now and returns how many
func (m *Map[K, V]) Sweep(now time.Time) int {
	m.mu.Lock()
	removed := m.purgeExpiredLocked(now)
	m.mu.Unlock()

	return removed
}

// Stop stops the background purge
func (m *Map[K, V]) Stop() {
	if m == nil {
		return
	}

	m.stopOnce.Do(func() {
		close(m.stop)
	})

	<-m.done
}

// sweeper is the background purge driven by a ticker
func (m *Map[K, V]) sweeper() {
	ticker := time.NewTicker(m.opts.Sweep)
	defer ticker.Stop()
	defer close(m.done)

	for {
		select {
		case <-m.stop:
			return

		case <-ticker.C:
			m.Sweep(m.now())
		}
	}
}

// purgeExpiredLocked removes every expired entry and returns how many
func (m *Map[K, V]) purgeExpiredLocked(now time.Time) int {
	removed := 0

	for element := m.order.Front(); element != nil; {
		next := element.Next()
		it := element.Value.(*item[K, V])

		if m.expired(it, now) {
			m.removeLocked(element)
			removed++
		}

		element = next
	}

	return removed
}

// expiry computes the expiry of a new or refreshed entry
func (m *Map[K, V]) expiry(now time.Time) (time.Time, bool) {
	if m.opts.TTL <= 0 {
		return time.Time{}, false
	}

	return now.Add(m.opts.TTL), true
}

// expired reports whether the entry has expired by now
func (m *Map[K, V]) expired(it *item[K, V], now time.Time) bool {
	return it.expiring && !now.Before(it.expiresAt)
}

// removeLocked unregisters the entry
func (m *Map[K, V]) removeLocked(element *list.Element) {
	it := element.Value.(*item[K, V])

	m.order.Remove(element)
	delete(m.items, it.key)
	m.pending = append(m.pending, eviction[K, V]{key: it.key, value: it.value})
}

// evictLocked evicts count least recently used entries
func (m *Map[K, V]) evictLocked(count int) {
	for range count {
		element := m.order.Back()
		if element == nil {
			return
		}

		m.removeLocked(element)
	}
}

// unlock releases the lock and calls OnEvict for the collected removals
func (m *Map[K, V]) unlock() {
	pending := m.pending
	m.pending = nil

	m.mu.Unlock()

	if m.opts.OnEvict == nil || len(pending) == 0 {
		return
	}

	for _, entry := range pending {
		m.opts.OnEvict(entry.key, entry.value)
	}
}

// purgeOnWriteLocked frees memory on the write path: a full purge at most once per TTL
func (m *Map[K, V]) purgeOnWriteLocked() {
	if m.opts.TTL <= 0 {
		return
	}

	now := m.now()
	if !m.lastPurge.IsZero() && now.Sub(m.lastPurge) < m.opts.TTL {
		return
	}

	m.purgeExpiredLocked(now)
	m.lastPurge = now
}
