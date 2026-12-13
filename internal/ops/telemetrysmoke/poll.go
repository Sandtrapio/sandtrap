package telemetrysmoke

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sandtrap/platform/internal/controllerclient"
	"github.com/sandtrap/platform/internal/ops/opexec"
)

const maxErrorLength = 120

// metricQuery selects only the series that the marked (failing) request creates.
const metricQuery = `sandtrap_fixture_requests_total{fixture_outcome="failure"}`

type signalSpec struct {
	signal string
	path   string // OTLP HTTP path the workload sends this signal to
	query  string
	count  func(json.RawMessage) (int, error)
	unit   string
}

// specs returns the three checks. Logs and traces match the per-request marker.
//
// Metrics cannot carry the marker, because a per-request label would be a
// cardinality problem, and the fixture also sends itself a request every 30s
// that counts under the same sandbox ID. The check therefore sends its marked
// request as the fixture's controlled failure (fail=true), which counts under
// fixture.outcome="failure". The background requests never fail, so in a fresh
// sandbox only the marked request can produce that series.
func specs(marker string) []signalSpec {
	return []signalSpec{
		{
			signal: SignalLogs, path: "/v1/logs", unit: "streams",
			// Loki stores the log attribute request.id as structured metadata request_id.
			query: `| request_id="` + marker + `"`,
			count: countLoki,
		},
		{
			signal: SignalMetrics, path: "/v1/metrics", unit: "series",
			// The prometheusremotewrite exporter turns the monotonic counter
			// sandtrap.fixture.requests into sandtrap_fixture_requests_total and
			// the attribute fixture.outcome into the label fixture_outcome.
			query: metricQuery,
			count: countPrometheus,
		},
		{
			signal: SignalTraces, path: "/v1/traces", unit: "traces",
			query: `{ span.request.id = "` + marker + `" }`,
			count: countTempo,
		},
	}
}

// poll checks every signal on its own goroutine against one shared deadline, so
// a query that stalls on one signal cannot use up the time the others need.
func poll(ctx context.Context, opts Options, sandboxID, marker string, endpoints map[string]string) []SignalResult {
	all := specs(marker)
	results := make([]SignalResult, len(all))
	pollCtx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()

	var wg sync.WaitGroup
	for i, s := range all {
		results[i] = SignalResult{Signal: s.signal, Endpoint: endpoints[s.signal]}
		wg.Add(1)
		go func() {
			defer wg.Done()
			pollSignal(pollCtx, opts, sandboxID, s, &results[i])
		}()
	}
	wg.Wait()
	return results
}

// pollSignal polls one signal until it passes or ctx ends. It writes only to
// result, which no other goroutine touches.
func pollSignal(ctx context.Context, opts Options, sandboxID string, s signalSpec, result *SignalResult) {
	result.SubmittedQuery = s.query
	// lastDiag is the diagnostic of the last query that completed. A query cut
	// short by the deadline does not replace it.
	lastDiag := ""
	for {
		res, err := opts.Controller.QueryTelemetry(ctx, sandboxID, s.signal, s.query)
		if res.ScopedQuery != "" {
			result.ScopedQuery = res.ScopedQuery
		}
		switch {
		case err != nil:
			if ctx.Err() != nil {
				lastDiag = keepDiagnostic(lastDiag, "no response before the deadline")
			} else {
				lastDiag = "query error: " + describe(err)
			}
		default:
			n, countErr := s.count(res.Result)
			switch {
			case countErr != nil:
				lastDiag = "unreadable response"
			case n > 0:
				result.Pass = true
				result.Detail = fmt.Sprintf("found=%d %s", n, s.unit)
				return
			default:
				lastDiag = ""
			}
		}
		select {
		case <-ctx.Done():
			result.Detail = "not found within " + opts.Timeout.String()
			if lastDiag != "" {
				result.Detail += "; last: " + lastDiag
			}
			return
		case <-time.After(opts.PollInterval):
		}
	}
}

// keepDiagnostic returns the earlier diagnostic when there is one, else fallback.
func keepDiagnostic(previous, fallback string) string {
	if previous != "" {
		return previous
	}
	return fallback
}

// otlpEndpoints reads the OTLP endpoint injected into the fixture Deployment
// and returns the per-signal URL. The host is never hard-coded.
func otlpEndpoints(ctx context.Context, runner opexec.Runner, namespace string) map[string]string {
	endpoints := map[string]string{}
	data, err := runner.Output(ctx, "kubectl", []string{
		"-n", namespace, "get", "deployment/" + fixtureName, "-o",
		`jsonpath={.spec.template.spec.containers[0].env[?(@.name=="OTEL_EXPORTER_OTLP_ENDPOINT")].value}`,
	})
	base := strings.TrimRight(strings.TrimSpace(string(data)), "/")
	for _, s := range specs("") {
		switch {
		case err != nil:
			endpoints[s.signal] = "unknown (could not read the fixture Deployment)"
		case base == "":
			endpoints[s.signal] = "unknown (OTEL_EXPORTER_OTLP_ENDPOINT is not set)"
		default:
			endpoints[s.signal] = base + s.path
		}
	}
	return endpoints
}

func countLoki(raw json.RawMessage) (int, error) {
	var body struct {
		Data struct {
			Result []json.RawMessage `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return 0, err
	}
	return len(body.Data.Result), nil
}

func countTempo(raw json.RawMessage) (int, error) {
	var body struct {
		Traces []json.RawMessage `json:"traces"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return 0, err
	}
	return len(body.Traces), nil
}

// countPrometheus counts series that have at least one sample >= 1. It accepts
// range results (values) and instant results (value).
func countPrometheus(raw json.RawMessage) (int, error) {
	var body struct {
		Data struct {
			Result []struct {
				Value  []json.RawMessage   `json:"value"`
				Values [][]json.RawMessage `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return 0, err
	}
	series := 0
	for _, r := range body.Data.Result {
		samples := r.Values
		if len(r.Value) > 0 {
			samples = append(samples, r.Value)
		}
		for _, sample := range samples {
			if sampleAtLeastOne(sample) {
				series++
				break
			}
		}
	}
	return series, nil
}

func sampleAtLeastOne(sample []json.RawMessage) bool {
	if len(sample) != 2 {
		return false
	}
	var text string
	if err := json.Unmarshal(sample[1], &text); err != nil {
		return false
	}
	value, err := strconv.ParseFloat(text, 64)
	return err == nil && value >= 1
}

// describe returns a short, body-free description of a controller error. API
// errors keep only status and code, because their message can echo a backend
// response.
func describe(err error) string {
	var api *controllerclient.APIError
	if errors.As(err, &api) {
		if api.Code != "" {
			return fmt.Sprintf("controller HTTP %d (%s)", api.Status, sanitizeToken(api.Code))
		}
		return fmt.Sprintf("controller HTTP %d", api.Status)
	}
	return sanitize(err)
}

func sanitizeToken(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// sanitize collapses whitespace and truncates an error string.
func sanitize(err error) string {
	text := strings.Join(strings.Fields(controllerclient.RedactURLs(err.Error())), " ")
	if len(text) > maxErrorLength {
		text = text[:maxErrorLength] + "..."
	}
	return text
}
