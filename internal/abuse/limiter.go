package abuse

import (
	"math"
	"sync"
	"time"
)

// failureRetention is how long a failure streak is remembered after the last
// failure, so keys that are never used again are eventually pruned.
const failureRetention = time.Hour

// Policy is a fixed-window attempt budget for one key.
type Policy struct {
	// Limit is the number of allowed attempts per Window. A non-positive value
	// disables accounting.
	Limit int
	// Window is the accounting period.
	Window time.Duration
}

// Enabled reports whether the policy limits anything.
func (p Policy) Enabled() bool {
	return p.Limit > 0 && p.Window > 0
}

// Delay is progressive backoff applied after repeated failures for one key.
type Delay struct {
	// After is the number of consecutive failures tolerated with no penalty.
	After int
	// Base is the first penalty. It doubles for each failure past After.
	Base time.Duration
	// Max caps the penalty. Zero means uncapped.
	Max time.Duration
}

// Enabled reports whether the delay penalizes anything.
func (d Delay) Enabled() bool {
	return d.Base > 0 && d.After >= 0
}

// duration returns the penalty for the given consecutive failure count.
func (d Delay) duration(failures int) time.Duration {
	if !d.Enabled() || failures <= d.After {
		return 0
	}

	penalty := d.Base
	for i := d.After + 1; i < failures; i++ {
		// Stop at the cap, and before doubling could overflow.
		if d.Max > 0 && penalty >= d.Max {
			return d.Max
		}
		if penalty > math.MaxInt64/2 {
			break
		}
		penalty *= 2
	}
	if d.Max > 0 && penalty > d.Max {
		return d.Max
	}
	return penalty
}

// Limiter is an in-process attempt limiter keyed by caller-chosen strings.
//
// State is per process and is lost on restart. It throttles short-lived abuse;
// it is not a durable security record and does not replace per-deployment
// coordination when several instances run.
type Limiter struct {
	mu      sync.Mutex
	entries map[string]*counter
	now     func() time.Time
	ops     int
}

type counter struct {
	windowStart time.Time
	attempts    int
	failures    int
	delayUntil  time.Time
	retainUntil time.Time
}

// NewLimiter constructs a limiter. If now is nil, time.Now is used.
func NewLimiter(now func() time.Time) *Limiter {
	if now == nil {
		now = time.Now
	}
	return &Limiter{entries: make(map[string]*counter), now: now}
}

// Allow consumes one attempt for key. When the attempt is refused it reports how
// long the caller must wait and consumes nothing.
func (l *Limiter) Allow(key string, policy Policy) (time.Duration, bool) {
	if !policy.Enabled() {
		return 0, true
	}

	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(now)

	entry := l.counter(key, now)
	entry.retain(now.Add(policy.Window))

	if wait := entry.wait(now); wait > 0 {
		return wait, false
	}
	if now.Sub(entry.windowStart) >= policy.Window {
		entry.windowStart = now
		entry.attempts = 0
	}
	if entry.attempts >= policy.Limit {
		return policy.Window - now.Sub(entry.windowStart), false
	}
	entry.attempts++
	return 0, true
}

// Blocked reports a pending progressive delay for key without consuming an
// attempt.
func (l *Limiter) Blocked(key string) (time.Duration, bool) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	entry := l.entries[key]
	if entry == nil {
		return 0, false
	}
	wait := entry.wait(now)
	return wait, wait > 0
}

// Fail records a failed attempt and applies the progressive delay for key.
func (l *Limiter) Fail(key string, delay Delay) {
	if !delay.Enabled() {
		return
	}

	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	entry := l.counter(key, now)
	entry.failures++
	entry.retain(now.Add(failureRetention))
	penalty := delay.duration(entry.failures)
	if penalty <= 0 {
		return
	}
	entry.delayUntil = now.Add(penalty)
	entry.retain(entry.delayUntil)
}

// Reset clears the failure streak for key after a successful attempt. The
// attempt window is preserved so a success cannot refill a spent budget.
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if entry := l.entries[key]; entry != nil {
		entry.failures = 0
		entry.delayUntil = time.Time{}
	}
}

func (l *Limiter) counter(key string, now time.Time) *counter {
	entry := l.entries[key]
	if entry == nil {
		entry = &counter{windowStart: now}
		l.entries[key] = entry
	}
	return entry
}

// prune drops expired counters so an unbounded key space cannot grow without
// limit. It runs occasionally rather than on every call.
func (l *Limiter) prune(now time.Time) {
	l.ops++
	if l.ops%1024 != 0 {
		return
	}
	for key, entry := range l.entries {
		if now.Before(entry.delayUntil) || now.Before(entry.retainUntil) {
			continue
		}
		delete(l.entries, key)
	}
}

func (c *counter) wait(now time.Time) time.Duration {
	if now.Before(c.delayUntil) {
		return c.delayUntil.Sub(now)
	}
	return 0
}

// retain keeps the counter at least until deadline.
func (c *counter) retain(deadline time.Time) {
	if deadline.After(c.retainUntil) {
		c.retainUntil = deadline
	}
}
