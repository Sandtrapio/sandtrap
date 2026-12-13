package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sandtrap/platform/internal/telemetry"
)

// TelemetryQueryResult is returned after ownership checks and filter injection.
type TelemetryQueryResult struct {
	SandboxID     string          `json:"sandbox_id"`
	Signal        string          `json:"signal"`
	AppliedFilter string          `json:"applied_filter"`
	ScopedQuery   string          `json:"scoped_query"`
	Result        json.RawMessage `json:"result"`
}

// LogQuerier executes a sandbox-scoped logs backend query.
type LogQuerier interface {
	QueryLogs(ctx context.Context, logQL string, start, end time.Time, limit int) (json.RawMessage, error)
}

// TraceQuerier executes a sandbox-scoped traces backend query.
type TraceQuerier interface {
	QueryTraces(ctx context.Context, traceQL string, start, end time.Time, limit int) (json.RawMessage, error)
}

// MetricsQuerier executes a sandbox-scoped metrics backend query.
type MetricsQuerier interface {
	QueryMetrics(ctx context.Context, promQL string, start, end time.Time, step time.Duration) (json.RawMessage, error)
}

// LokiLogQuerier queries Loki's query_range API.
type LokiLogQuerier struct {
	BaseURL    string
	HTTPClient *http.Client
}

func (q LokiLogQuerier) QueryLogs(ctx context.Context, logQL string, start, end time.Time, limit int) (json.RawMessage, error) {
	base := strings.TrimRight(q.BaseURL, "/")
	if base == "" {
		return nil, fmt.Errorf("%w: Loki base URL is not configured", ErrInvalid)
	}
	if limit <= 0 {
		limit = 100
	}
	endpoint, err := url.Parse(base + "/loki/api/v1/query_range")
	if err != nil {
		return nil, fmt.Errorf("%w: Loki base URL is invalid", ErrInvalid)
	}
	values := endpoint.Query()
	values.Set("query", logQL)
	values.Set("limit", strconv.Itoa(limit))
	values.Set("start", strconv.FormatInt(start.UnixNano(), 10))
	values.Set("end", strconv.FormatInt(end.UnixNano(), 10))
	endpoint.RawQuery = values.Encode()
	return doTelemetryJSONGet(ctx, q.HTTPClient, endpoint.String(), "Loki")
}

// TempoTraceQuerier queries Tempo's TraceQL search API.
type TempoTraceQuerier struct {
	BaseURL    string
	HTTPClient *http.Client
}

func (q TempoTraceQuerier) QueryTraces(ctx context.Context, traceQL string, start, end time.Time, limit int) (json.RawMessage, error) {
	base := strings.TrimRight(q.BaseURL, "/")
	if base == "" {
		return nil, fmt.Errorf("%w: Tempo base URL is not configured", ErrInvalid)
	}
	if limit <= 0 {
		limit = 20
	}
	endpoint, err := url.Parse(base + "/api/search")
	if err != nil {
		return nil, fmt.Errorf("%w: Tempo base URL is invalid", ErrInvalid)
	}
	values := endpoint.Query()
	values.Set("q", traceQL)
	values.Set("limit", strconv.Itoa(limit))
	values.Set("start", strconv.FormatInt(start.Unix(), 10))
	values.Set("end", strconv.FormatInt(end.Unix(), 10))
	endpoint.RawQuery = values.Encode()
	return doTelemetryJSONGet(ctx, q.HTTPClient, endpoint.String(), "Tempo")
}

// PrometheusMetricsQuerier queries Prometheus query_range.
type PrometheusMetricsQuerier struct {
	BaseURL    string
	HTTPClient *http.Client
}

func (q PrometheusMetricsQuerier) QueryMetrics(ctx context.Context, promQL string, start, end time.Time, step time.Duration) (json.RawMessage, error) {
	base := strings.TrimRight(q.BaseURL, "/")
	if base == "" {
		return nil, fmt.Errorf("%w: Prometheus base URL is not configured", ErrInvalid)
	}
	if step <= 0 {
		step = 15 * time.Second
	}
	endpoint, err := url.Parse(base + "/api/v1/query_range")
	if err != nil {
		return nil, fmt.Errorf("%w: Prometheus base URL is invalid", ErrInvalid)
	}
	values := endpoint.Query()
	values.Set("query", promQL)
	values.Set("start", strconv.FormatInt(start.Unix(), 10))
	values.Set("end", strconv.FormatInt(end.Unix(), 10))
	values.Set("step", strconv.FormatInt(int64(step.Seconds()), 10))
	endpoint.RawQuery = values.Encode()
	return doTelemetryJSONGet(ctx, q.HTTPClient, endpoint.String(), "Prometheus")
}

func doTelemetryJSONGet(ctx context.Context, client *http.Client, endpoint, backend string) (json.RawMessage, error) {
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s query failed: %w", backend, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, fmt.Errorf("%s response could not be read", backend)
	}
	if resp.StatusCode >= 300 {
		message := strings.TrimSpace(string(body))
		if message == "" {
			message = resp.Status
		}
		return nil, fmt.Errorf("%s query returned HTTP %d: %s", backend, resp.StatusCode, message)
	}
	if !json.Valid(body) {
		return nil, fmt.Errorf("%s returned a non-JSON response", backend)
	}
	return json.RawMessage(body), nil
}

// QueryTelemetry authorizes the actor, injects the platform filter, and queries the backend.
func (s SandboxService) QueryTelemetry(ctx context.Context, actorID, sandboxID, signal, query string) (TelemetryQueryResult, error) {
	view, err := s.Inspect(ctx, actorID, sandboxID)
	if err != nil {
		return TelemetryQueryResult{}, err
	}
	// The collector stamps sandbox.id from k8s.namespace.name, so scope by the namespace of
	// the sandbox the caller owns, not by the caller-supplied ID.
	request, err := telemetry.NewQueryRequest(actorID, sandboxID, view.Sandbox.Namespace, signal, query)
	if err != nil {
		return TelemetryQueryResult{}, fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}

	result := TelemetryQueryResult{
		SandboxID:     sandboxID,
		Signal:        signal,
		AppliedFilter: request.RequiredFilter(),
	}
	end := s.now()
	start := end.Add(-15 * time.Minute)
	switch signal {
	case "logs":
		if s.Logs == nil {
			return TelemetryQueryResult{}, fmt.Errorf("%w: logs backend is not configured", ErrInvalid)
		}
		scoped := request.ScopedLogQL()
		result.ScopedQuery = scoped
		payload, err := s.Logs.QueryLogs(ctx, scoped, start, end, 100)
		if err != nil {
			return TelemetryQueryResult{}, err
		}
		result.Result = payload
		return result, nil
	case "traces":
		if s.Traces == nil {
			return TelemetryQueryResult{}, fmt.Errorf("%w: traces backend is not configured", ErrInvalid)
		}
		scoped := request.ScopedTraceQL()
		result.ScopedQuery = scoped
		payload, err := s.Traces.QueryTraces(ctx, scoped, start, end, 20)
		if err != nil {
			return TelemetryQueryResult{}, err
		}
		result.Result = payload
		return result, nil
	case "metrics":
		if s.Metrics == nil {
			return TelemetryQueryResult{}, fmt.Errorf("%w: metrics backend is not configured", ErrInvalid)
		}
		scoped := request.ScopedPromQL()
		result.ScopedQuery = scoped
		payload, err := s.Metrics.QueryMetrics(ctx, scoped, start, end, 15*time.Second)
		if err != nil {
			return TelemetryQueryResult{}, err
		}
		result.Result = payload
		return result, nil
	default:
		return TelemetryQueryResult{}, fmt.Errorf("%w: unsupported telemetry signal %q", ErrInvalid, signal)
	}
}

func (h SandboxHandler) queryTelemetry(w http.ResponseWriter, request *http.Request) {
	if h.Service == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "controller_unavailable", "sandbox lifecycle dependencies are unavailable")
		return
	}
	actorID, ok := requestActor(w, request)
	if !ok {
		return
	}
	var input struct {
		Signal string `json:"signal"`
		Query  string `json:"query"`
	}
	if err := decodeRequest(w, request, &input); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	result, err := h.Service.QueryTelemetry(request.Context(), actorID, request.PathValue("id"), input.Signal, input.Query)
	if err != nil {
		h.handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
