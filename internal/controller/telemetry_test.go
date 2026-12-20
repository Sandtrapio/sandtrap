package controller

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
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

type traceQuerierFake struct {
	query string
	body  json.RawMessage
	err   error
}

func (f *traceQuerierFake) QueryTraces(_ context.Context, traceQL string, _, _ time.Time, _ int) (json.RawMessage, error) {
	f.query = traceQL
	if f.err != nil {
		return nil, f.err
	}
	return f.body, nil
}

type metricsQuerierFake struct {
	query string
	body  json.RawMessage
	err   error
}

func (f *metricsQuerierFake) QueryMetrics(_ context.Context, promQL string, _, _ time.Time, _ time.Duration) (json.RawMessage, error) {
	f.query = promQL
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

func TestSandboxServiceQueryTelemetryScopesTracesAndMetrics(t *testing.T) {
	repository := newSandboxRepositoryFake()
	service := testSandboxService(repository, &namespaceManagerFake{})
	traces := &traceQuerierFake{body: json.RawMessage(`{"traces":[]}`)}
	metrics := &metricsQuerierFake{body: json.RawMessage(`{"status":"success"}`)}
	service.Traces = traces
	service.Metrics = metrics
	if _, _, err := service.Create(context.Background(), "owner-1", "sbx-1", "", "create-1"); err != nil {
		t.Fatal(err)
	}

	traceResult, err := service.QueryTelemetry(context.Background(), "owner-1", "sbx-1", "traces", `{ status=error }`)
	if err != nil {
		t.Fatal(err)
	}
	wantTrace := `{ resource.telemetry.origin="sandbox" && resource.sandbox.id="sbx-1" && (status=error) }`
	if traces.query != wantTrace || traceResult.ScopedQuery != wantTrace {
		t.Fatalf("trace query = %q scoped=%q", traces.query, traceResult.ScopedQuery)
	}

	metricResult, err := service.QueryTelemetry(context.Background(), "owner-1", "sbx-1", "metrics", `up{job="api"}`)
	if err != nil {
		t.Fatal(err)
	}
	wantMetric := `up{telemetry_origin="sandbox", sandbox_id="sbx-1", job="api"}`
	if metrics.query != wantMetric || metricResult.ScopedQuery != wantMetric {
		t.Fatalf("metric query = %q scoped=%q", metrics.query, metricResult.ScopedQuery)
	}

	if _, err := service.QueryTelemetry(context.Background(), "other", "sbx-1", "traces", `{ status=error }`); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for traces, got %v", err)
	}
	if _, err := service.QueryTelemetry(context.Background(), "other", "sbx-1", "metrics", `up`); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for metrics, got %v", err)
	}
}

func TestLokiLogQuerierQueryLogsBuildsRequestAndReturnsJSON(t *testing.T) {
	start := time.Date(2026, 8, 22, 4, 0, 0, 0, time.UTC)
	end := start.Add(15 * time.Minute)
	var sawQuery, sawLimit string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/loki/api/v1/query_range" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		sawQuery = r.URL.Query().Get("query")
		sawLimit = r.URL.Query().Get("limit")
		_, _ = w.Write([]byte(`{"status":"success"}`))
	}))
	t.Cleanup(server.Close)

	querier := LokiLogQuerier{BaseURL: server.URL, HTTPClient: server.Client()}
	body, err := querier.QueryLogs(context.Background(), `{app="demo"}`, start, end, 0)
	if err != nil {
		t.Fatal(err)
	}
	if sawQuery != `{app="demo"}` || sawLimit != "100" || string(body) != `{"status":"success"}` {
		t.Fatalf("query=%q limit=%q body=%s", sawQuery, sawLimit, body)
	}
}

func TestTempoTraceQuerierQueryTracesBuildsRequestAndReturnsJSON(t *testing.T) {
	start := time.Date(2026, 8, 22, 4, 0, 0, 0, time.UTC)
	end := start.Add(15 * time.Minute)
	var sawQuery, sawStart, sawLimit string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/search" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		sawQuery = r.URL.Query().Get("q")
		sawStart = r.URL.Query().Get("start")
		sawLimit = r.URL.Query().Get("limit")
		_, _ = w.Write([]byte(`{"traces":[]}`))
	}))
	t.Cleanup(server.Close)

	body, err := TempoTraceQuerier{BaseURL: server.URL, HTTPClient: server.Client()}.QueryTraces(
		context.Background(), `{ resource.sandbox.id="sbx-1" }`, start, end, 0,
	)
	if err != nil {
		t.Fatal(err)
	}
	if sawQuery == "" || sawStart != strconv.FormatInt(start.Unix(), 10) || sawLimit != "20" || string(body) != `{"traces":[]}` {
		t.Fatalf("q=%q start=%q limit=%q body=%s", sawQuery, sawStart, sawLimit, body)
	}
}

func TestPrometheusMetricsQuerierQueryMetricsBuildsRequestAndReturnsJSON(t *testing.T) {
	start := time.Date(2026, 8, 22, 4, 0, 0, 0, time.UTC)
	end := start.Add(15 * time.Minute)
	var sawQuery, sawStep string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query_range" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		sawQuery = r.URL.Query().Get("query")
		sawStep = r.URL.Query().Get("step")
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[]}}`))
	}))
	t.Cleanup(server.Close)

	body, err := PrometheusMetricsQuerier{BaseURL: server.URL, HTTPClient: server.Client()}.QueryMetrics(
		context.Background(), `up{sandbox_id="sbx-1"}`, start, end, 0,
	)
	if err != nil {
		t.Fatal(err)
	}
	if sawQuery != `up{sandbox_id="sbx-1"}` || sawStep != "15" || !strings.Contains(string(body), `"status":"success"`) {
		t.Fatalf("query=%q step=%q body=%s", sawQuery, sawStep, body)
	}
}

func TestLokiLogQuerierRejectsMissingBaseURL(t *testing.T) {
	_, err := LokiLogQuerier{}.QueryLogs(context.Background(), "{}", time.Now(), time.Now(), 10)
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("error = %v, want ErrInvalid", err)
	}
}

func TestTempoAndPrometheusRejectMissingBaseURL(t *testing.T) {
	_, err := TempoTraceQuerier{}.QueryTraces(context.Background(), "{}", time.Now(), time.Now(), 10)
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("tempo error = %v, want ErrInvalid", err)
	}
	_, err = PrometheusMetricsQuerier{}.QueryMetrics(context.Background(), "up", time.Now(), time.Now(), time.Second)
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("prometheus error = %v, want ErrInvalid", err)
	}
}

func TestLokiLogQuerierSurfacesHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad query", http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)

	_, err := LokiLogQuerier{BaseURL: server.URL, HTTPClient: server.Client()}.QueryLogs(
		context.Background(), "{}", time.Now(), time.Now(), 10,
	)
	if err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("error = %v", err)
	}
}

func TestLokiLogQuerierRejectsNonJSONResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	t.Cleanup(server.Close)

	_, err := LokiLogQuerier{BaseURL: server.URL, HTTPClient: server.Client()}.QueryLogs(
		context.Background(), "{}", time.Now(), time.Now(), 10,
	)
	if err == nil || !strings.Contains(err.Error(), "non-JSON") {
		t.Fatalf("error = %v", err)
	}
}

func TestSandboxServiceQueryTelemetryRejectsUnconfiguredSignals(t *testing.T) {
	repository := newSandboxRepositoryFake()
	service := testSandboxService(repository, &namespaceManagerFake{})
	if _, _, err := service.Create(context.Background(), "owner-1", "sbx-1", "", "create-1"); err != nil {
		t.Fatal(err)
	}

	for _, signal := range []string{"logs", "traces", "metrics"} {
		_, err := service.QueryTelemetry(context.Background(), "owner-1", "sbx-1", signal, `up`)
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s error = %v, want ErrInvalid", signal, err)
		}
	}
}

func TestSandboxHandlerTelemetryQueryContract(t *testing.T) {
	repository := newSandboxRepositoryFake()
	service := testSandboxService(repository, &namespaceManagerFake{})
	service.Logs = &logQuerierFake{body: json.RawMessage(`{"status":"success"}`)}
	service.Traces = &traceQuerierFake{body: json.RawMessage(`{"traces":[]}`)}
	service.Metrics = &metricsQuerierFake{body: json.RawMessage(`{"status":"success"}`)}
	if _, _, err := service.Create(context.Background(), "owner-1", "sbx-1", "", "create-1"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	SandboxHandler{Service: &service, Logf: func(string, ...any) {}}.Register(mux)

	for _, tc := range []struct {
		signal string
		query  string
		needle string
	}{
		{signal: "logs", query: `{app="demo"}`, needle: "telemetry_origin"},
		{signal: "traces", query: `{ status=error }`, needle: "resource.sandbox.id"},
		{signal: "metrics", query: `up`, needle: "sandbox_id"},
	} {
		bodyBytes, _ := json.Marshal(map[string]string{"signal": tc.signal, "query": tc.query})
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/sandboxes/sbx-1/telemetry/query", strings.NewReader(string(bodyBytes)))
		request.Header.Set(actorHeader, "owner-1")
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s status = %d body=%s", tc.signal, response.Code, response.Body.String())
		}
		if !strings.Contains(response.Body.String(), `"scoped_query"`) || !strings.Contains(response.Body.String(), tc.needle) {
			t.Fatalf("%s body = %s", tc.signal, response.Body.String())
		}
	}
}
