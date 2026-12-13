package telemetrysmoke

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sandtrap/platform/internal/controllerclient"
	"github.com/sandtrap/platform/internal/ops/opexec"
)

const maxErrorLength = 120

type signalSpec struct {
	signal string
	path   string // OTLP HTTP path the workload sends this signal to
	query  string
	count  func(json.RawMessage) (int, error)
	unit   string
}

// specs returns the three checks. Logs and traces match the per-request marker.
// Metrics match the sandbox ID, which the controller injects into the scope.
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
			// sandtrap.fixture.requests into sandtrap_fixture_requests_total.
			query: "sandtrap_fixture_requests_total",
			count: countPrometheus,
		},
		{
			signal: SignalTraces, path: "/v1/traces", unit: "traces",
			query: `{ span.request.id = "` + marker + `" }`,
			count: countTempo,
		},
	}
}

func poll(ctx context.Context, opts Options, sandboxID, marker string, endpoints map[string]string) []SignalResult {
	all := specs(marker)
	results := make([]SignalResult, len(all))
	lastErr := make([]string, len(all))
	for i, s := range all {
		results[i] = SignalResult{Signal: s.signal, Endpoint: endpoints[s.signal]}
	}

	pollCtx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	for {
		pending := 0
		for i, s := range all {
			if results[i].Pass {
				continue
			}
			res, err := opts.Controller.QueryTelemetry(pollCtx, sandboxID, s.signal, s.query)
			if res.ScopedQuery != "" {
				results[i].ScopedQuery = res.ScopedQuery
			}
			if err != nil {
				lastErr[i] = "query error: " + describe(err)
				pending++
				continue
			}
			n, err := s.count(res.Result)
			switch {
			case err != nil:
				lastErr[i] = "unreadable response"
				pending++
			case n > 0:
				results[i].Pass = true
				results[i].Detail = fmt.Sprintf("found=%d %s", n, s.unit)
			default:
				lastErr[i] = ""
				pending++
			}
		}
		if pending == 0 {
			return results
		}
		select {
		case <-pollCtx.Done():
			for i := range results {
				if !results[i].Pass {
					results[i].Detail = "not found within " + opts.Timeout.String()
					if lastErr[i] != "" {
						results[i].Detail += "; last: " + lastErr[i]
					}
				}
			}
			return results
		case <-time.After(opts.PollInterval):
		}
	}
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
