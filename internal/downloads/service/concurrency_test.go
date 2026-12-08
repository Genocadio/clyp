package service_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"clyp.app/backend/internal/downloads"
	downloadservice "clyp.app/backend/internal/downloads/service"
)

// TestConcurrentClaimsCannotOvershootSlots starts more claims at once than the
// share allows. Exactly the permitted number of slots may be reserved.
func TestConcurrentClaimsCannotOvershootSlots(t *testing.T) {
	const (
		attempts = 8
		slots    = 2
	)

	ctx := context.Background()
	store, svc, now := newHarness(t, downloadservice.Limits{MaxConcurrent: slots})
	share := newActiveShare(t, ctx, store, *now)
	item := newTextItem(t, ctx, store, share.ID, "hello world", *now)

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		claimed int
		refused int
	)
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := svc.Claim(ctx, share.ID, item.ID, "cap_race")

			switch {
			case err == nil:
				mu.Lock()
				claimed++
				mu.Unlock()
			case errors.Is(err, downloads.ErrTooManyConcurrent):
				mu.Lock()
				refused++
				mu.Unlock()
			default:
				t.Errorf("Claim() error = %v, want nil or ErrTooManyConcurrent", err)
			}
		}()
	}
	wg.Wait()

	if claimed != slots {
		t.Errorf("claimed = %d, want exactly %d", claimed, slots)
	}
	if claimed+refused != attempts {
		t.Errorf("claimed+refused = %d, want %d", claimed+refused, attempts)
	}
}
