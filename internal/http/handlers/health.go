// Package handlers contains HTTP handlers for the Clyp API.
package handlers

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"
)

// defaultReadyTimeout bounds each readiness probe when the caller passes no
// timeout.
const defaultReadyTimeout = 2 * time.Second

// Health reports process liveness: the server can accept requests. It does not
// touch dependencies, so a restart loop is not triggered by a transient
// database or storage outage.
func Health() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	}
}

// Check is a named readiness dependency probe.
type Check struct {
	// Name is the check's key in the response body and log fields.
	Name string
	// Probe returns nil when the dependency can serve requests.
	Probe func(context.Context) error
}

// Ready reports readiness: every dependency must answer within timeout. It
// returns 503 when any probe fails so a load balancer stops sending traffic
// while the process stays alive. Probe details are logged, not returned, so an
// error message cannot leak connection strings or filesystem paths.
func Ready(logger *slog.Logger, timeout time.Duration, checks ...Check) http.HandlerFunc {
	if timeout <= 0 {
		timeout = defaultReadyTimeout
	}

	return func(w http.ResponseWriter, r *http.Request) {
		results := make(map[string]string, len(checks))
		ready := true

		for _, check := range checks {
			if err := runCheck(r.Context(), timeout, check); err != nil {
				ready = false
				results[check.Name] = "unavailable"
				if logger != nil {
					logger.Warn("readiness check failed", "check", check.Name, "error", err)
				}
				continue
			}
			results[check.Name] = "ok"
		}

		status := http.StatusOK
		state := "ok"
		if !ready {
			status = http.StatusServiceUnavailable
			state = "unavailable"
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": state,
			"checks": results,
		})
	}
}

func runCheck(ctx context.Context, timeout time.Duration, check Check) error {
	if check.Probe == nil {
		return &missingProbeError{name: check.Name}
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return check.Probe(probeCtx)
}

type missingProbeError struct {
	name string
}

func (e *missingProbeError) Error() string {
	return "readiness check " + e.name + " has no probe"
}
