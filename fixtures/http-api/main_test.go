package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"
)

type recordingObserver struct {
	called bool
	failed bool
}

func (o *recordingObserver) Observe(_ context.Context, _ string, failed bool, _ time.Duration) {
	o.called = true
	o.failed = failed
}

func noSpan(ctx context.Context, _ string) (context.Context, trace.Span) {
	return trace.NewNoopTracerProvider().Tracer("test").Start(ctx, "test")
}

func TestHealthAndReadiness(t *testing.T) {
	application := newApp(&recordingObserver{}, noSpan)
	for _, test := range []struct {
		path string
		body string
	}{{"/healthz", `"healthy"`}, {"/readyz", `"ready"`}} {
		request := httptest.NewRequest(http.MethodGet, test.path, nil)
		response := httptest.NewRecorder()
		application.routes().ServeHTTP(response, request)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), test.body) {
			t.Fatalf("GET %s = %d %s", test.path, response.Code, response.Body.String())
		}
	}
}

func TestWorkEmitsSuccessObservation(t *testing.T) {
	observer := &recordingObserver{}
	application := newApp(observer, noSpan)
	request := httptest.NewRequest(http.MethodGet, "/api/work", nil)
	request.Header.Set("X-Request-ID", "request-1")
	response := httptest.NewRecorder()

	application.routes().ServeHTTP(response, request)

	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "request-1") {
		t.Fatalf("GET /api/work = %d %s", response.Code, response.Body.String())
	}
	if !observer.called || observer.failed {
		t.Fatalf("observation = called:%v failed:%v", observer.called, observer.failed)
	}
}

func TestWorkCanEmitBoundedFailure(t *testing.T) {
	observer := &recordingObserver{}
	application := newApp(observer, noSpan)
	request := httptest.NewRequest(http.MethodGet, "/api/work?fail=true", nil)
	response := httptest.NewRecorder()

	application.routes().ServeHTTP(response, request)

	if response.Code != http.StatusServiceUnavailable || !observer.failed {
		t.Fatalf("failure response = %d; observation failed:%v", response.Code, observer.failed)
	}
}

func TestSyntheticIntervalValidation(t *testing.T) {
	t.Setenv("SYNTHETIC_INTERVAL", "500ms")
	if _, err := syntheticInterval(); err == nil {
		t.Fatal("syntheticInterval() accepted an interval below 1s")
	}
}
