package platformstatus

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCheckerAggregatesAndSorts(t *testing.T) {
	c := &Checker{Version: "test", Now: func() time.Time { return time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC) }, Probes: []Probe{
		{Name: "z.optional", Run: func(context.Context) error { return context.DeadlineExceeded }},
		{Name: "a.critical", Critical: true, Run: func(context.Context) error { return nil }},
	}}
	r := c.Check(context.Background())
	if r.Status != Degraded || r.Checks[0].Name != "a.critical" || r.ControllerVersion != "test" {
		t.Fatalf("unexpected report: %#v", r)
	}
}

func TestCheckerCriticalFailureIsUnhealthyAndTimesOut(t *testing.T) {
	c := &Checker{PerCheckTimeout: time.Millisecond, OverallTimeout: time.Second, Probes: []Probe{{Name: "critical", Critical: true, Run: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}}}
	r := c.Check(context.Background())
	if r.Status != Unhealthy || r.Checks[0].Status != Unhealthy {
		t.Fatalf("unexpected report: %#v", r)
	}
}

func TestSanitizeRemovesCredentials(t *testing.T) {
	got := Sanitize("failed postgresql://admin:secret@postgres:5432/db\nmore")
	if strings.Contains(got, "secret") || strings.Contains(got, "\n") {
		t.Fatalf("message was not sanitized: %q", got)
	}
}

func TestHTTPProbeOutcomes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", http.StatusServiceUnavailable) }))
	defer server.Close()
	p := HTTPProbe("backend", server.URL, false, server.Client())
	if err := p.Run(context.Background()); err == nil || strings.Contains(err.Error(), "no") {
		t.Fatalf("expected sanitized status-only error, got %v", err)
	}
}

func TestHandlerLivenessAndReadiness(t *testing.T) {
	c := &Checker{Probes: []Probe{{Name: "db", Critical: true, Run: func(context.Context) error { return context.DeadlineExceeded }}}}
	mux := http.NewServeMux()
	Handler{Checker: c}.Register(mux)
	for _, tc := range []struct {
		path string
		want int
	}{{"/healthz", 200}, {"/readyz", 503}, {"/api/v1/platform/status", 200}} {
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, nil))
		if recorder.Code != tc.want {
			t.Errorf("%s: got %d want %d", tc.path, recorder.Code, tc.want)
		}
	}
}
