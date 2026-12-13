package telemetry

import "testing"

func TestQueryRequiresKnownSignal(t *testing.T) {
	if _, err := NewQueryRequest("alex", "sbx-1", "sbx-1", "profiles", "{}"); err == nil {
		t.Fatal("expected unsupported signal error")
	}
}

func TestQueryHasPlatformOwnedFilter(t *testing.T) {
	request, err := NewQueryRequest("alex", "sbx-1", "sbx-1", "logs", `{level="error"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := request.RequiredFilter(), `telemetry.origin="sandbox", sandbox.id="sbx-1"`; got != want {
		t.Fatalf("filter = %q, want %q", got, want)
	}
	if got, want := request.ScopedLogQL(), `{telemetry_origin="sandbox", sandbox_id="sbx-1", level="error"}`; got != want {
		t.Fatalf("scoped = %q, want %q", got, want)
	}
}

func TestScopedLogQLTreatsBareQueryAsPipeline(t *testing.T) {
	request, err := NewQueryRequest("alex", "sbx-1", "sbx-1", "logs", `|= "boom"`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := request.ScopedLogQL(), `{telemetry_origin="sandbox", sandbox_id="sbx-1"} |= "boom"`; got != want {
		t.Fatalf("scoped = %q, want %q", got, want)
	}
}

func TestScopedTraceQLWrapsInnerExpression(t *testing.T) {
	request, err := NewQueryRequest("alex", "sbx-1", "sbx-1", "traces", `{ status=error }`)
	if err != nil {
		t.Fatal(err)
	}
	want := `{ resource.telemetry.origin="sandbox" && resource.sandbox.id="sbx-1" && (status=error) }`
	if got := request.ScopedTraceQL(); got != want {
		t.Fatalf("scoped = %q, want %q", got, want)
	}
	if got, want := request.TraceQLResourceFilter(), `resource.telemetry.origin="sandbox" && resource.sandbox.id="sbx-1"`; got != want {
		t.Fatalf("resource filter = %q, want %q", got, want)
	}
}

func TestScopedTraceQLBareExpression(t *testing.T) {
	request, err := NewQueryRequest("alex", "sbx-1", "sbx-1", "traces", `name="fixture.work"`)
	if err != nil {
		t.Fatal(err)
	}
	want := `{ resource.telemetry.origin="sandbox" && resource.sandbox.id="sbx-1" && (name="fixture.work") }`
	if got := request.ScopedTraceQL(); got != want {
		t.Fatalf("scoped = %q, want %q", got, want)
	}
}

func TestScopedPromQLInjectsLabels(t *testing.T) {
	request, err := NewQueryRequest("alex", "sbx-1", "sbx-1", "metrics", `up{job="api"}`)
	if err != nil {
		t.Fatal(err)
	}
	want := `up{telemetry_origin="sandbox", sandbox_id="sbx-1", job="api"}`
	if got := request.ScopedPromQL(); got != want {
		t.Fatalf("scoped = %q, want %q", got, want)
	}
}

func TestScopedPromQLBareMetricAndRange(t *testing.T) {
	bare, err := NewQueryRequest("alex", "sbx-1", "sbx-1", "metrics", `up`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := bare.ScopedPromQL(), `up{telemetry_origin="sandbox", sandbox_id="sbx-1"}`; got != want {
		t.Fatalf("bare = %q, want %q", got, want)
	}
	ranged, err := NewQueryRequest("alex", "sbx-1", "sbx-1", "metrics", `rate(http_requests_total[5m])`)
	if err != nil {
		t.Fatal(err)
	}
	want := `rate(http_requests_total{telemetry_origin="sandbox", sandbox_id="sbx-1"}[5m])`
	if got := ranged.ScopedPromQL(); got != want {
		t.Fatalf("ranged = %q, want %q", got, want)
	}
}

func TestScopedLogQLKeepsRequiredLabelsAheadOfCallerLabels(t *testing.T) {
	request, err := NewQueryRequest("actor", "sbx-1", "sbx-1", "logs", `{sandbox_id="sbx-2"} |= "boom"`)
	if err != nil {
		t.Fatal(err)
	}
	// Both matchers sit in one selector, so Loki intersects them and the other sandbox matches nothing.
	want := `{telemetry_origin="sandbox", sandbox_id="sbx-1", sandbox_id="sbx-2"} |= "boom"`
	if got := request.ScopedLogQL(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestScopedLogQLRegexCallerSelectorStaysInsideScope(t *testing.T) {
	request, err := NewQueryRequest("actor", "sbx-1", "sbx-1", "logs", `{sandbox_id=~".+"}`)
	if err != nil {
		t.Fatal(err)
	}
	want := `{telemetry_origin="sandbox", sandbox_id="sbx-1", sandbox_id=~".+"}`
	if got := request.ScopedLogQL(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestScopedLogQLEscapesSandboxID(t *testing.T) {
	request, err := NewQueryRequest("actor", "sbx-1", `sbx", sandbox_id=~".*`, "logs", `|= "x"`)
	if err != nil {
		t.Fatal(err)
	}
	want := `{telemetry_origin="sandbox", sandbox_id="sbx\", sandbox_id=~\".*"} |= "x"`
	if got := request.ScopedLogQL(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
