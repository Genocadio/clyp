package middleware

import (
	"context"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"clyp.app/backend/internal/abuse"
)

// Throttle applies short-lived attempt limits to public routes. Client identity
// comes from the connection unless the server is explicitly configured to trust
// a reverse proxy's forwarded header.
type Throttle struct {
	limiter    abuse.AttemptLimiter
	trustProxy bool
}

// NewThrottle constructs a throttle. trustProxy must only be enabled when every
// request arrives through a proxy that appends the client address, because a
// client can forge forwarded headers otherwise.
func NewThrottle(limiter abuse.AttemptLimiter, trustProxy bool) *Throttle {
	if limiter == nil {
		panic("middleware: NewThrottle requires a limiter")
	}
	return &Throttle{limiter: limiter, trustProxy: trustProxy}
}

// PerIP limits attempts per client address within one route namespace and
// records the client address for handlers that need it.
func (t *Throttle) PerIP(namespace string, policy abuse.Policy) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			client := t.clientIP(r)
			retryAfter, allowed := t.limiter.Allow(namespace+":ip:"+client, policy)
			if !allowed {
				WriteThrottled(w, retryAfter)
				return
			}

			ctx := context.WithValue(r.Context(), clientIPKey{}, client)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

type clientIPKey struct{}

// ClientIPFromContext returns the client address recorded by PerIP.
func ClientIPFromContext(ctx context.Context) string {
	value, _ := ctx.Value(clientIPKey{}).(string)
	return value
}

// WriteThrottled writes a 429 response with a Retry-After header.
func WriteThrottled(w http.ResponseWriter, retryAfter time.Duration) {
	seconds := int(math.Ceil(retryAfter.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	writeAuthError(w, http.StatusTooManyRequests, "rate_limited", "too many attempts; try again later")
}

func (t *Throttle) clientIP(r *http.Request) string {
	if t.trustProxy {
		if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
			// The rightmost entry is the one the trusted proxy appended.
			parts := strings.Split(forwarded, ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
				return last
			}
		}
		if real := strings.TrimSpace(r.Header.Get("X-Real-IP")); real != "" {
			return real
		}
	}

	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}
