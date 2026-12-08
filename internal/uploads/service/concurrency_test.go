package service_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"clyp.app/backend/internal/uploads/service"
)

// TestConcurrentCreatesCannotOvershootLimits starts more uploads at once than a
// share allows. Every check runs against the same share, so the reservation must
// be atomic: exactly the permitted number may succeed.
func TestConcurrentCreatesCannotOvershootLimits(t *testing.T) {
	const attempts = 8

	limits := func(files, concurrent int, shareSize int64) service.Limits {
		return service.Limits{
			DefaultLifetime:      2 * time.Hour,
			MaxLifetime:          24 * time.Hour,
			MaxFileSize:          1024,
			MaxShareSize:         shareSize,
			MaxFilesPerShare:     files,
			MaxConcurrentUploads: concurrent,
		}
	}

	cases := []struct {
		name    string
		limits  service.Limits
		size    int64
		want    int
		wantErr error
	}{
		{
			name:    "in-progress upload slots",
			limits:  limits(10, 2, 1<<20),
			size:    1,
			want:    2,
			wantErr: service.ErrTooManyConcurrentUploads,
		},
		{
			name:    "file count",
			limits:  limits(3, 10, 1<<20),
			size:    1,
			want:    3,
			wantErr: service.ErrTooManyFiles,
		},
		{
			name:    "share size quota",
			limits:  limits(10, 10, 10),
			size:    3,
			want:    3,
			wantErr: service.ErrShareQuotaExceeded,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixtureWith(t, tc.limits)
			share := f.createShare(t, 0)

			var (
				wg      sync.WaitGroup
				mu      sync.Mutex
				created int
				refused int
			)
			for i := 0; i < attempts; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					_, err := f.uploads.Create(context.Background(), share.Share.ID, service.CreateInput{
						Name: fmt.Sprintf("file-%d.bin", i),
						Size: tc.size,
					})

					switch {
					case err == nil:
						mu.Lock()
						created++
						mu.Unlock()
					case errors.Is(err, tc.wantErr):
						mu.Lock()
						refused++
						mu.Unlock()
					default:
						t.Errorf("Create() error = %v, want nil or %v", err, tc.wantErr)
					}
				}(i)
			}
			wg.Wait()

			if created != tc.want {
				t.Errorf("created = %d, want exactly %d", created, tc.want)
			}
			if created+refused != attempts {
				t.Errorf("created+refused = %d, want %d", created+refused, attempts)
			}
		})
	}
}
