package telemetry

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var allowedSignals = map[string]bool{"logs": true, "traces": true, "metrics": true}

var (
	promMetricBeforeRange = regexp.MustCompile(`([a-zA-Z_:][a-zA-Z0-9_:]*)(\s*\[)`)
	promBareMetric        = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)
)

type QueryRequest struct {
	ActorID   string
	SandboxID string
	// Namespace is the stored Kubernetes namespace of the sandbox. The collector stamps it
	// as sandbox.id on every signal (infra/values/otel-collector.yaml), so it is the only
	// value the backend filters may use. SandboxID is the logical ID the caller addressed.
	Namespace string
	Signal    string
	Query     string
}

// NewQueryRequest builds a scoped request. namespace must come from the stored sandbox
// record after the ownership check, never from caller input. An empty namespace fails
// closed: the filters never fall back to the logical sandbox ID.
func NewQueryRequest(actorID, sandboxID, namespace, signal, query string) (QueryRequest, error) {
	if strings.TrimSpace(actorID) == "" || strings.TrimSpace(sandboxID) == "" {
		return QueryRequest{}, fmt.Errorf("actor and sandbox identifiers are required")
	}
	if strings.TrimSpace(namespace) == "" {
		return QueryRequest{}, fmt.Errorf("sandbox has no namespace to scope telemetry by")
	}
	if !allowedSignals[signal] {
		return QueryRequest{}, fmt.Errorf("unsupported telemetry signal %q", signal)
	}
	if strings.TrimSpace(query) == "" {
		return QueryRequest{}, fmt.Errorf("telemetry query is required")
	}
	return QueryRequest{ActorID: actorID, SandboxID: sandboxID, Namespace: namespace, Signal: signal, Query: query}, nil
}

// RequiredFilter is owned by the platform and must be conjoined with every backend query.
func (q QueryRequest) RequiredFilter() string {
	return fmt.Sprintf(`telemetry.origin="sandbox", sandbox.id="%s"`, q.Namespace)
}

// LokiLabelFilter is the Loki-friendly form of RequiredFilter (dots become underscores).
func (q QueryRequest) LokiLabelFilter() string {
	// strconv.Quote escapes quotes and backslashes so an ID cannot close the string.
	return "telemetry_origin=\"sandbox\", sandbox_id=" + strconv.Quote(q.Namespace)
}

// PrometheusLabelFilter is the Prometheus label form of RequiredFilter.
func (q QueryRequest) PrometheusLabelFilter() string {
	return fmt.Sprintf(`telemetry_origin="sandbox", sandbox_id="%s"`, q.Namespace)
}

// TraceQLResourceFilter is the TraceQL resource-attribute form of RequiredFilter.
func (q QueryRequest) TraceQLResourceFilter() string {
	return fmt.Sprintf(`resource.telemetry.origin="sandbox" && resource.sandbox.id="%s"`, q.Namespace)
}

// ScopedLogQL conjoins the platform-owned Loki label filter with the caller query.
// If query begins with `{`, required labels are inserted into the stream selector.
// Otherwise the query is treated as a pipeline expression after the scoped selector.
func (q QueryRequest) ScopedLogQL() string {
	required := q.LokiLabelFilter()
	user := strings.TrimSpace(q.Query)
	if strings.HasPrefix(user, "{") {
		return "{" + required + ", " + strings.TrimPrefix(user, "{")
	}
	return "{" + required + "} " + user
}

// ScopedTraceQL wraps the caller TraceQL (or inner expression) with required resource attributes.
func (q QueryRequest) ScopedTraceQL() string {
	required := q.TraceQLResourceFilter()
	inner := strings.TrimSpace(q.Query)
	if strings.HasPrefix(inner, "{") && strings.HasSuffix(inner, "}") {
		inner = strings.TrimSpace(inner[1 : len(inner)-1])
	}
	if inner == "" {
		return "{ " + required + " }"
	}
	return "{ " + required + " && (" + inner + ") }"
}

// ScopedPromQL injects required sandbox labels into every PromQL label selector.
// Bare metric names become name{required}. Queries with range vectors but no selectors
// get {required} inserted before each [range] after a metric identifier.
func (q QueryRequest) ScopedPromQL() string {
	required := q.PrometheusLabelFilter()
	user := strings.TrimSpace(q.Query)
	if strings.Contains(user, "{") {
		return injectPromLabelSelectors(user, required)
	}
	if promBareMetric.MatchString(user) {
		return user + "{" + required + "}"
	}
	return promMetricBeforeRange.ReplaceAllString(user, "${1}{"+required+"}${2}")
}

func injectPromLabelSelectors(query, required string) string {
	var builder strings.Builder
	for i := 0; i < len(query); {
		if query[i] != '{' {
			builder.WriteByte(query[i])
			i++
			continue
		}
		end := strings.IndexByte(query[i+1:], '}')
		if end < 0 {
			builder.WriteString(query[i:])
			break
		}
		end = i + 1 + end
		inner := strings.TrimSpace(query[i+1 : end])
		builder.WriteByte('{')
		builder.WriteString(required)
		if inner != "" {
			builder.WriteString(", ")
			builder.WriteString(inner)
		}
		builder.WriteByte('}')
		i = end + 1
	}
	return builder.String()
}
