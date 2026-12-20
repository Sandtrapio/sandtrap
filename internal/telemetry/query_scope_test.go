package telemetry

import (
	"strings"
	"testing"
)

func TestNewQueryRequestFailsClosedWithoutNamespace(t *testing.T) {
	for _, namespace := range []string{"", "  "} {
		if _, err := NewQueryRequest("alex", "sbx-1", namespace, "logs", `{a="b"}`); err == nil {
			t.Fatalf("namespace %q: expected an error, never a fallback to the sandbox ID", namespace)
		}
	}
}

func TestFiltersUseNamespaceNotSandboxID(t *testing.T) {
	request, err := NewQueryRequest("alex", "sbx-c", "custom-sbx-c", "logs", `{a="b"}`)
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]string{
		"required":   request.RequiredFilter(),
		"loki":       request.LokiLabelFilter(),
		"prometheus": request.PrometheusLabelFilter(),
		"traceql":    request.TraceQLResourceFilter(),
	} {
		if !strings.Contains(got, "custom-sbx-c") || strings.Contains(got, `"sbx-c"`) {
			t.Fatalf("%s filter = %q, want the namespace only", name, got)
		}
	}
}
