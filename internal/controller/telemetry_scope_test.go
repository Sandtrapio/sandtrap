package controller

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// Two owners with custom namespaces, where A's logical ID equals B's namespace.
// The collector stamps sandbox.id from the namespace, so each selector must carry
// the owning sandbox's namespace and never the caller-supplied ID.
func TestSandboxServiceQueryTelemetryScopesByNamespaceNotID(t *testing.T) {
	repository := newSandboxRepositoryFake()
	service := testSandboxService(repository, &namespaceManagerFake{})
	logs := &logQuerierFake{body: json.RawMessage(`{"status":"success"}`)}
	traces := &traceQuerierFake{body: json.RawMessage(`{"traces":[]}`)}
	metrics := &metricsQuerierFake{body: json.RawMessage(`{"status":"success"}`)}
	service.Logs, service.Traces, service.Metrics = logs, traces, metrics
	// A: id "sbx-b" in namespace "ns-a". B: id "sbx-c" in namespace "sbx-b" (A.id == B.namespace).
	if _, _, err := service.Create(context.Background(), "owner-a", "sbx-b", "ns-a", "create-a"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.Create(context.Background(), "owner-b", "sbx-c", "sbx-b", "create-b"); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	cases := []struct {
		actor, id, namespace string
	}{
		{"owner-a", "sbx-b", "ns-a"},
		{"owner-b", "sbx-c", "sbx-b"},
	}
	for _, tc := range cases {
		logResult, err := service.QueryTelemetry(ctx, tc.actor, tc.id, "logs", `{app="demo"}`)
		if err != nil {
			t.Fatal(err)
		}
		wantLog := `{telemetry_origin="sandbox", sandbox_id="` + tc.namespace + `", app="demo"}`
		if logs.query != wantLog || logResult.ScopedQuery != wantLog {
			t.Fatalf("%s logs query = %q, want %q", tc.id, logs.query, wantLog)
		}
		if logResult.AppliedFilter != `telemetry.origin="sandbox", sandbox.id="`+tc.namespace+`"` {
			t.Fatalf("%s AppliedFilter = %q", tc.id, logResult.AppliedFilter)
		}
		if _, err := service.QueryTelemetry(ctx, tc.actor, tc.id, "traces", `{ status=error }`); err != nil {
			t.Fatal(err)
		}
		wantTrace := `{ resource.telemetry.origin="sandbox" && resource.sandbox.id="` + tc.namespace + `" && (status=error) }`
		if traces.query != wantTrace {
			t.Fatalf("%s trace query = %q, want %q", tc.id, traces.query, wantTrace)
		}
		if _, err := service.QueryTelemetry(ctx, tc.actor, tc.id, "metrics", `up`); err != nil {
			t.Fatal(err)
		}
		wantMetric := `up{telemetry_origin="sandbox", sandbox_id="` + tc.namespace + `"}`
		if metrics.query != wantMetric {
			t.Fatalf("%s metric query = %q, want %q", tc.id, metrics.query, wantMetric)
		}
	}

	// A's selector carries ns-a only. It never selects sandbox_id="sbx-b" (A's own ID),
	// which is B's namespace, so A cannot receive B's data.
	if _, err := service.QueryTelemetry(ctx, "owner-a", "sbx-b", "logs", `|= "x"`); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.query, `sandbox_id="sbx-b"`) {
		t.Fatalf("A's query selects B's namespace: %q", logs.query)
	}
	// Cross-owner requests are refused before any backend call.
	logs.query = ""
	if _, err := service.QueryTelemetry(ctx, "owner-a", "sbx-c", "logs", `{app="demo"}`); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden, got %v", err)
	}
	if logs.query != "" {
		t.Fatalf("backend was queried for a forbidden request: %q", logs.query)
	}
}

func TestSandboxServiceQueryTelemetryFailsClosedOnEmptyNamespace(t *testing.T) {
	repository := newSandboxRepositoryFake()
	service := testSandboxService(repository, &namespaceManagerFake{})
	logs := &logQuerierFake{body: json.RawMessage(`{"status":"success"}`)}
	service.Logs = logs
	if _, _, err := service.Create(context.Background(), "owner-1", "sbx-1", "", "create-1"); err != nil {
		t.Fatal(err)
	}
	record := repository.sandboxes["sbx-1"]
	record.Namespace = ""
	repository.sandboxes["sbx-1"] = record

	if _, err := service.QueryTelemetry(context.Background(), "owner-1", "sbx-1", "logs", `{app="demo"}`); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
	if logs.query != "" {
		t.Fatalf("backend was queried with %q", logs.query)
	}
}
