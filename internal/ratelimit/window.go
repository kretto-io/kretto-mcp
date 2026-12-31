package ratelimit

import (
	"sync"
	"time"

	"kretto-mcp/internal/ttlmap"
)

const (
	// DefaultAttempts is how many failures in the window reject a pair (IP + username)
	DefaultAttempts = 5
	DefaultWindow   = 5 * time.Minute
	// defaultIdleTTL is how long an idle key stays in memory
	defaultIdleTTL = 30 * time.Minute
	// storeCapacity is the emergency cap on the number of keys in the limiter stores
	storeCapacity = 65536
)

// Options configures the limiter
type Options struct {
	// Attempts is how many failures inside the window block the key; 0 means DefaultAttempts
	Attempts int
	// Window is the span the failures are counted in; 0 means DefaultWindow
	Window time.Duration
	// IdleTTL is how long an idle key stays in memory; 0 means 30 minutes
	IdleTTL time.Duration
	// Now is the time source; nil means time.Now
	Now func() time.Time
}

// entry holds the failure times of one key in ascending order
type entry struct {
	failures []time.Time
}

// Limiter counts failures inside a sliding window
type Limiter struct {
	mu      sync.Mutex
	entries *ttlmap.Map[string, entry]

	attempts int
	window   time.Duration
	now      func() time.Time
}

// New creates the limiter
func New(opts Options) *Limiter {
	if opts.Attempts < 1 {
		opts.Attempts = DefaultAttempts
	}

	if opts.Window <= 0 {
		opts.Window = DefaultWindow
	}

	if opts.IdleTTL <= 0 {
		opts.IdleTTL = defaultIdleTTL
	}

	if opts.Now == nil {
		opts.Now = time.Now
	}

	limiter := &Limiter{
		attempts: opts.Attempts,
		window:   opts.Window,
		now:      opts.Now,
	}

	limiter.entries = ttlmap.New[string, entry](ttlmap.Options[string, entry]{
		TTL:      opts.IdleTTL,
		Capacity: storeCapacity,
		Now:      opts.Now,
	})

	return limiter
}

// Failed records a failure of the key and reports whether the key is blocked now and how long to wait
func (l *Limiter) Failed(key string) (bool, time.Duration) {
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	e := l.load(key)
	l.trim(&e, now)

	// The window is exhausted already: the attempt is not stored, or noise could extend it
	if len(e.failures) < l.attempts {
		e.failures = append(e.failures, now)
	}

	l.entries.Set(key, e)

	if len(e.failures) >= l.attempts {
		return true, l.wait(e, now)
	}

	return false, 0
}

// Blocked reports whether the key is blocked now and how long to wait
func (l *Limiter) Blocked(key string) (bool, time.Duration) {
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	e, ok := l.entries.Get(key)
	if !ok {
		return false, 0
	}

	l.trim(&e, now)

	l.entries.Set(key, e)

	if len(e.failures) < l.attempts {
		return false, 0
	}

	return true, l.wait(e, now)
}

// Reset drops every failure of the key (a successful authentication)
func (l *Limiter) Reset(key string) {
	l.entries.Delete(key)
}

// Len is the number of tracked keys
func (l *Limiter) Len() int {
	return l.entries.Len()
}

// load returns the entry of a key
func (l *Limiter) load(key string) entry {
	e, _ := l.entries.Get(key)

	return e
}

// trim drops the failures that left the window
func (l *Limiter) trim(e *entry, now time.Time) {
	threshold := now.Add(-l.window)

	kept := e.failures[:0]

	for _, at := range e.failures {
		if at.After(threshold) {
			kept = append(kept, at)
		}
	}

	e.failures = kept
}

// wait is how long until the failure holding the refusal leaves the window
func (l *Limiter) wait(e entry, now time.Time) time.Duration {
	oldest := e.failures[len(e.failures)-l.attempts]

	remaining := oldest.Add(l.window).Sub(now)
	if remaining < 0 {
		remaining = 0
	}

	return remaining
}
