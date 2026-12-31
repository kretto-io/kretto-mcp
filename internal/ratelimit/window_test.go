package ratelimit

import (
	"strconv"
	"sync"
	"testing"
	"time"
)

// TestLimiter_Threshold checks the window threshold: the first attempts-1 failures do not block,
// the attempts-th one blocks and reports the full window as the wait, and further failures do not
// move the unblock time (the window slides with time only).
func TestLimiter_Threshold(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	limiter := New(Options{Attempts: 3, Window: 5 * time.Minute, Now: func() time.Time { return now }})

	for i := 1; i <= 2; i++ {
		if blocked, _ := limiter.Failed("ip:10.0.0.1"); blocked {
			t.Fatalf("failure %d blocked the key, want the threshold at 3 failures", i)
		}
	}

	blocked, retryAfter := limiter.Failed("ip:10.0.0.1")
	if !blocked {
		t.Fatal("the 3rd failure must block the key")
	}
	if retryAfter != 5*time.Minute {
		t.Errorf("RetryAfter = %s, want %s", retryAfter, 5*time.Minute)
	}

	now = now.Add(time.Minute)

	blocked, retryAfter = limiter.Failed("ip:10.0.0.1")
	if !blocked {
		t.Fatal("the key must stay blocked inside the window")
	}
	if retryAfter != 4*time.Minute {
		t.Errorf("RetryAfter = %s, want %s: repeated failures must not extend the block", retryAfter, 4*time.Minute)
	}
}

// TestLimiter_Sliding checks the sliding window: the key is blocked only while the last Attempts
// failures fit into Window, so a failure that left the window frees the key.
func TestLimiter_Sliding(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	limiter := New(Options{Attempts: 2, Window: time.Minute, Now: func() time.Time { return now }})

	limiter.Failed("ip:10.0.0.1")
	now = now.Add(30 * time.Second)
	limiter.Failed("ip:10.0.0.1")

	if blocked, _ := limiter.Blocked("ip:10.0.0.1"); !blocked {
		t.Fatal("two failures inside the window must block the key")
	}

	now = now.Add(31 * time.Second) // the first failure left the window

	if blocked, _ := limiter.Blocked("ip:10.0.0.1"); blocked {
		t.Error("after the old failure leaves the window the key must be allowed again")
	}
}

// TestLimiter_ResetAndKeys checks that a successful authentication resets its key only and does
// not affect the other addresses.
func TestLimiter_ResetAndKeys(t *testing.T) {
	limiter := New(Options{Attempts: 1, Window: time.Minute})

	limiter.Failed("ip:10.0.0.1")
	if blocked, _ := limiter.Blocked("ip:10.0.0.1"); !blocked {
		t.Fatal("one failure must block the key with Attempts=1")
	}
	if blocked, _ := limiter.Blocked("ip:10.0.0.2"); blocked {
		t.Error("another key must not be blocked")
	}

	limiter.Reset("ip:10.0.0.1")

	if blocked, _ := limiter.Blocked("ip:10.0.0.1"); blocked {
		t.Error("reset must clear the window of the key")
	}
	if limiter.Len() != 0 {
		t.Errorf("Len() = %d, want 0 after the reset", limiter.Len())
	}
}

// TestLimiter_IdleKeysExpire checks that a key idle longer than IdleTTL is forgotten by ttlmap,
// so an old failure list cannot block an address much later.
func TestLimiter_IdleKeysExpire(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	limiter := New(Options{
		Attempts: 2,
		Window:   time.Minute,
		IdleTTL:  time.Minute,
		Now:      func() time.Time { return now },
	})

	limiter.Failed("ip:10.0.0.1")
	if limiter.Len() != 1 {
		t.Fatalf("Len() = %d, want 1", limiter.Len())
	}

	now = now.Add(2 * time.Minute)

	if limiter.Len() != 0 {
		t.Errorf("Len() = %d, want 0 after the idle TTL", limiter.Len())
	}
}

// TestLimiter_Concurrent checks the limiter for data races (run with -race): concurrent failures,
// checks and resets of shared keys must neither corrupt the map nor panic.
func TestLimiter_Concurrent(t *testing.T) {
	limiter := New(Options{Attempts: 1000, Window: time.Minute})

	var wg sync.WaitGroup

	for worker := range 8 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for i := range 200 {
				key := "ip:10.0.0." + strconv.Itoa((worker+i)%5)

				limiter.Failed(key)
				limiter.Blocked(key)

				if i%50 == 0 {
					limiter.Reset(key)
				}
			}
		}()
	}

	wg.Wait()
}
