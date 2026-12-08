package abuse

import (
	"sync"
	"testing"
	"time"
)

func TestAllowEnforcesWindowBudget(t *testing.T) {
	now := time.Now()
	limiter := NewLimiter(func() time.Time { return now })
	policy := Policy{Limit: 2, Window: time.Minute}

	for attempt := 1; attempt <= 2; attempt++ {
		if _, allowed := limiter.Allow("key", policy); !allowed {
			t.Fatalf("Allow() attempt %d = false, want true", attempt)
		}
	}

	retryAfter, allowed := limiter.Allow("key", policy)
	if allowed {
		t.Fatal("Allow() third attempt = true, want false")
	}
	if retryAfter <= 0 || retryAfter > time.Minute {
		t.Errorf("retryAfter = %s, want a value within the window", retryAfter)
	}

	// Keys are independent.
	if _, allowed := limiter.Allow("other", policy); !allowed {
		t.Error("Allow(other key) = false, want true")
	}

	// The window resets after it elapses.
	now = now.Add(time.Minute + time.Second)
	if _, allowed := limiter.Allow("key", policy); !allowed {
		t.Error("Allow() after window = false, want true")
	}
}

func TestAllowConsumesNothingWhenRefused(t *testing.T) {
	now := time.Now()
	limiter := NewLimiter(func() time.Time { return now })
	policy := Policy{Limit: 1, Window: time.Minute}

	if _, allowed := limiter.Allow("key", policy); !allowed {
		t.Fatal("first Allow() = false, want true")
	}
	for i := 0; i < 5; i++ {
		if _, allowed := limiter.Allow("key", policy); allowed {
			t.Fatal("Allow() past the limit = true, want false")
		}
	}

	now = now.Add(time.Minute + time.Second)
	if _, allowed := limiter.Allow("key", policy); !allowed {
		t.Error("Allow() after window = false, want true")
	}
}

func TestDisabledPolicyAlwaysAllows(t *testing.T) {
	limiter := NewLimiter(nil)
	for i := 0; i < 100; i++ {
		if _, allowed := limiter.Allow("key", Policy{}); !allowed {
			t.Fatal("Allow() with a disabled policy = false, want true")
		}
	}
}

func TestFailAppliesProgressiveDelay(t *testing.T) {
	now := time.Now()
	limiter := NewLimiter(func() time.Time { return now })
	delay := Delay{After: 2, Base: time.Second, Max: 4 * time.Second}

	// The first failures past After double the penalty: 1s, 2s, then capped.
	want := []time.Duration{0, 0, time.Second, 2 * time.Second, 4 * time.Second, 4 * time.Second}
	for i, expected := range want {
		limiter.Fail("key", delay)
		wait, blocked := limiter.Blocked("key")
		if expected == 0 {
			if blocked {
				t.Fatalf("failure %d: Blocked() = %s, want no delay", i+1, wait)
			}
			continue
		}
		if !blocked {
			t.Fatalf("failure %d: Blocked() = false, want a %s delay", i+1, expected)
		}
		if wait != expected {
			t.Errorf("failure %d: wait = %s, want %s", i+1, wait, expected)
		}
	}
}

func TestUncappedDelaySaturatesInsteadOfOverflowing(t *testing.T) {
	now := time.Now()
	limiter := NewLimiter(func() time.Time { return now })
	delay := Delay{After: 0, Base: time.Second}

	for i := 0; i < 200; i++ {
		limiter.Fail("key", delay)
	}

	// Doubling is bounded, so a long streak cannot overflow into no delay.
	if wait, blocked := limiter.Blocked("key"); !blocked || wait <= 0 {
		t.Fatalf("Blocked() = %s/%v, want a positive delay", wait, blocked)
	}
}

func TestIdleFailureStreaksArePruned(t *testing.T) {
	now := time.Now()
	limiter := NewLimiter(func() time.Time { return now })
	delay := Delay{After: 1, Base: time.Second}

	limiter.Fail("idle", delay)
	now = now.Add(2 * failureRetention)
	for i := 0; i < 1024; i++ {
		limiter.Allow("busy", Policy{Limit: 1024, Window: time.Hour})
	}

	// The streak was pruned, so one failure is tolerated again.
	limiter.Fail("idle", delay)
	if wait, blocked := limiter.Blocked("idle"); blocked {
		t.Fatalf("Blocked() = %s, want the pruned streak to start over", wait)
	}
}

func TestBlockedExpiresAndResetClearsStreak(t *testing.T) {
	now := time.Now()
	limiter := NewLimiter(func() time.Time { return now })
	delay := Delay{After: 0, Base: time.Second}

	limiter.Fail("key", delay)
	if wait, blocked := limiter.Blocked("key"); !blocked || wait != time.Second {
		t.Fatalf("Blocked() = %s/%v, want 1s/true", wait, blocked)
	}

	now = now.Add(time.Second)
	if _, blocked := limiter.Blocked("key"); blocked {
		t.Fatal("Blocked() after the delay = true, want false")
	}

	// Reset clears the streak, so the next failure starts from the base again.
	limiter.Reset("key")
	limiter.Fail("key", delay)
	if wait, blocked := limiter.Blocked("key"); !blocked || wait != time.Second {
		t.Fatalf("Blocked() after reset = %s/%v, want 1s/true", wait, blocked)
	}
}

func TestResetPreservesAttemptBudget(t *testing.T) {
	now := time.Now()
	limiter := NewLimiter(func() time.Time { return now })
	policy := Policy{Limit: 1, Window: time.Minute}

	if _, allowed := limiter.Allow("key", policy); !allowed {
		t.Fatal("first Allow() = false, want true")
	}
	limiter.Reset("key")
	if _, allowed := limiter.Allow("key", policy); allowed {
		t.Error("Allow() after Reset = true, want the spent budget preserved")
	}
}

func TestAllowIsSafeUnderConcurrency(t *testing.T) {
	limiter := NewLimiter(nil)
	policy := Policy{Limit: 50, Window: time.Minute}

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		allowed int
	)
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, ok := limiter.Allow("key", policy); ok {
				mu.Lock()
				allowed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if allowed != policy.Limit {
		t.Errorf("allowed = %d, want exactly %d", allowed, policy.Limit)
	}
}
