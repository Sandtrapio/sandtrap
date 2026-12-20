package main

import (
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	"google.golang.org/protobuf/proto"
)

// The telemetry smoke check finds the fixture's log by request.id, so this reads
// what a collector receives rather than what the SDK was handed.
func TestObservationReachesTheCollector(t *testing.T) {
	var mu sync.Mutex
	received := map[string][]byte{}
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read %s: %v", r.URL.Path, err)
		}
		mu.Lock()
		defer mu.Unlock()
		received[r.URL.Path] = body
	}))
	defer collector.Close()
	// The SDK and the exporters take endpoints, sampling, encoding and limits from
	// OTEL_* variables, so none of the caller's may reach them.
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "OTEL_") {
			t.Setenv(name, "") // restores the caller's value after the test
			if err := os.Unsetenv(name); err != nil {
				t.Fatalf("unset %s: %v", name, err)
			}
		}
	}
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", collector.URL)

	ctx := context.Background()
	shutdown, err := configureTelemetry(ctx)
	if err != nil {
		t.Fatalf("configureTelemetry() error = %v", err)
	}
	observer, err := newOTelObserver()
	if err != nil {
		t.Fatalf("newOTelObserver() error = %v", err)
	}
	spanCtx, span := observer.Start(ctx, "fixture.work")
	observer.Observe(spanCtx, "request-1", true, time.Millisecond)
	span.End()
	if err := shutdown(ctx); err != nil { // flushes all three signals
		t.Fatalf("shutdown() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, path := range []string{"/v1/traces", "/v1/metrics", "/v1/logs"} {
		if len(received[path]) == 0 {
			t.Errorf("nothing received on %s", path)
		}
	}
	var export collectorlogs.ExportLogsServiceRequest
	if err := proto.Unmarshal(received["/v1/logs"], &export); err != nil {
		t.Fatalf("decode logs: %v", err)
	}
	if len(export.ResourceLogs) != 1 || len(export.ResourceLogs[0].ScopeLogs) != 1 || len(export.ResourceLogs[0].ScopeLogs[0].LogRecords) != 1 {
		t.Fatalf("want one log record, got %v", &export)
	}
	record := export.ResourceLogs[0].ScopeLogs[0].LogRecords[0]
	if got := record.Body.GetStringValue(); got != "fixture request completed" {
		t.Errorf("body = %q", got)
	}
	if got := record.SeverityNumber.String(); got != "SEVERITY_NUMBER_ERROR" {
		t.Errorf("severity = %s", got)
	}
	got := map[string]string{}
	for _, kv := range record.Attributes {
		got[kv.Key] = kv.Value.GetStringValue()
	}
	sc := span.SpanContext()
	want := map[string]string{
		"request.id":      "request-1",
		"fixture.outcome": "failure",
		"trace.id":        sc.TraceID().String(),
		"span.id":         sc.SpanID().String(),
	}
	if !maps.Equal(got, want) {
		t.Errorf("attributes = %v, want %v", got, want)
	}
}
