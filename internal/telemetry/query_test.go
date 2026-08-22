package telemetry

import "testing"

func TestQueryRequiresKnownSignal(t *testing.T) {
	if _, err := NewQueryRequest("alex", "sbx-1", "profiles", "{}"); err == nil {
		t.Fatal("expected unsupported signal error")
	}
}

func TestQueryHasPlatformOwnedFilter(t *testing.T) {
	request, err := NewQueryRequest("alex", "sbx-1", "logs", `{level="error"}`)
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
	request, err := NewQueryRequest("alex", "sbx-1", "logs", `|= "boom"`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := request.ScopedLogQL(), `{telemetry_origin="sandbox", sandbox_id="sbx-1"} |= "boom"`; got != want {
		t.Fatalf("scoped = %q, want %q", got, want)
	}
}
