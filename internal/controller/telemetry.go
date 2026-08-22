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

	client := q.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Loki query failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, fmt.Errorf("Loki response could not be read")
	}
	if resp.StatusCode >= 300 {
		message := strings.TrimSpace(string(body))
		if message == "" {
			message = resp.Status
		}
		return nil, fmt.Errorf("Loki query returned HTTP %d: %s", resp.StatusCode, message)
	}
	if !json.Valid(body) {
		return nil, fmt.Errorf("Loki returned a non-JSON response")
	}
	return json.RawMessage(body), nil
}

// QueryTelemetry authorizes the actor, injects the platform filter, and queries the backend.
func (s SandboxService) QueryTelemetry(ctx context.Context, actorID, sandboxID, signal, query string) (TelemetryQueryResult, error) {
	request, err := telemetry.NewQueryRequest(actorID, sandboxID, signal, query)
	if err != nil {
		return TelemetryQueryResult{}, fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	if _, err := s.Inspect(ctx, actorID, sandboxID); err != nil {
		return TelemetryQueryResult{}, err
	}

	result := TelemetryQueryResult{
		SandboxID:     sandboxID,
		Signal:        signal,
		AppliedFilter: request.RequiredFilter(),
	}
	switch signal {
	case "logs":
		if s.Logs == nil {
			return TelemetryQueryResult{}, fmt.Errorf("%w: logs backend is not configured", ErrInvalid)
		}
		scoped := request.ScopedLogQL()
		result.ScopedQuery = scoped
		end := s.now()
		start := end.Add(-15 * time.Minute)
		payload, err := s.Logs.QueryLogs(ctx, scoped, start, end, 100)
		if err != nil {
			return TelemetryQueryResult{}, err
		}
		result.Result = payload
		return result, nil
	case "traces", "metrics":
		return TelemetryQueryResult{}, fmt.Errorf("%w: %s queries are not configured yet", ErrInvalid, signal)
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
