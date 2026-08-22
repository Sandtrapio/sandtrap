package controller

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type logQuerierFake struct {
	query string
	body  json.RawMessage
	err   error
}

func (f *logQuerierFake) QueryLogs(_ context.Context, logQL string, _, _ time.Time, _ int) (json.RawMessage, error) {
	f.query = logQL
	if f.err != nil {
		return nil, f.err
	}
	return f.body, nil
}

func TestSandboxServiceQueryTelemetryRequiresOwnershipAndScopesLogs(t *testing.T) {
	repository := newSandboxRepositoryFake()
	service := testSandboxService(repository, &namespaceManagerFake{})
	logs := &logQuerierFake{body: json.RawMessage(`{"status":"success"}`)}
	service.Logs = logs
	if _, _, err := service.Create(context.Background(), "owner-1", "sbx-1", "", "create-1"); err != nil {
		t.Fatal(err)
	}

	result, err := service.QueryTelemetry(context.Background(), "owner-1", "sbx-1", "logs", `{app="demo"}`)
	if err != nil {
		t.Fatal(err)
	}
	if result.AppliedFilter != `telemetry.origin="sandbox", sandbox.id="sbx-1"` {
		t.Fatalf("AppliedFilter = %q", result.AppliedFilter)
	}
	if logs.query != `{telemetry_origin="sandbox", sandbox_id="sbx-1", app="demo"}` {
		t.Fatalf("backend query = %q", logs.query)
	}
	if string(result.Result) != `{"status":"success"}` {
		t.Fatalf("result = %s", result.Result)
	}

	if _, err := service.QueryTelemetry(context.Background(), "other", "sbx-1", "logs", `{app="demo"}`); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden, got %v", err)
	}
}

func TestSandboxHandlerTelemetryQueryContract(t *testing.T) {
	repository := newSandboxRepositoryFake()
	service := testSandboxService(repository, &namespaceManagerFake{})
	service.Logs = &logQuerierFake{body: json.RawMessage(`{"status":"success"}`)}
	if _, _, err := service.Create(context.Background(), "owner-1", "sbx-1", "", "create-1"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	SandboxHandler{Service: &service, Logf: func(string, ...any) {}}.Register(mux)

	request := httptest.NewRequest(http.MethodPost, "/api/v1/sandboxes/sbx-1/telemetry/query", strings.NewReader(`{"signal":"logs","query":"{app=\"demo\"}"}`))
	request.Header.Set(actorHeader, "owner-1")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"scoped_query"`) || !strings.Contains(response.Body.String(), "telemetry_origin") {
		t.Fatalf("body = %s", response.Body.String())
	}
}
