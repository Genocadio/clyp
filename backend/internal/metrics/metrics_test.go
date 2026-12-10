package metrics

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRenderIncludesRequestAndSweepMetrics(t *testing.T) {
	registry := New()
	registry.RequestStarted()
	registry.ObserveRequest("GET", "/healthz", 200, 25*time.Millisecond)
	registry.RequestFinished()
	registry.ObserveSweep(100*time.Millisecond, nil, map[string]int{"expired_shares": 2})
	registry.ObserveSweep(200*time.Millisecond, errors.New("database unavailable"), nil)

	var output bytes.Buffer
	if err := registry.Render(&output); err != nil {
		t.Fatalf("Render() error = %v", err)
	}

	for _, want := range []string{
		`clyp_http_requests_in_flight 0`,
		`clyp_http_requests_total{method="GET",route="/healthz",status="200"} 1`,
		`clyp_cleanup_sweeps_total 2`,
		`clyp_cleanup_sweep_failures_total 1`,
		`clyp_cleanup_changes_total{sweep="expired_shares"} 2`,
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("metrics output does not contain %q:\n%s", want, output.String())
		}
	}
	if strings.Contains(output.String(), "database unavailable") {
		t.Errorf("metrics output exposed sweep error: %s", output.String())
	}
	if strings.Contains(output.String(), "clyp_cleanup_last_success_timestamp_seconds 0\n") {
		t.Errorf("successful sweep timestamp was not retained: %s", output.String())
	}
}
