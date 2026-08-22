package controllerclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sandtrap/platform/internal/controller"
	"github.com/sandtrap/platform/internal/metadata"
)

func TestClientSandboxLifecycleRoundTrip(t *testing.T) {
	mux := http.NewServeMux()
	var sawActor, sawIdempotency string
	mux.HandleFunc("POST /api/v1/sandboxes", func(w http.ResponseWriter, r *http.Request) {
		sawActor = r.Header.Get(actorHeader)
		sawIdempotency = r.Header.Get("Idempotency-Key")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(controller.SandboxView{
			Sandbox: metadata.Sandbox{ID: "sbx-1", OwnerID: "alex", Namespace: "sbx-1", State: "running"},
		})
	})
	mux.HandleFunc("GET /api/v1/sandboxes", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sandboxes": []metadata.Sandbox{{ID: "sbx-1", OwnerID: "alex", State: "running"}},
		})
	})
	mux.HandleFunc("GET /api/v1/sandboxes/{id}", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(controller.SandboxView{
			Sandbox: metadata.Sandbox{ID: r.PathValue("id"), OwnerID: "alex", State: "running"},
		})
	})
	mux.HandleFunc("DELETE /api/v1/sandboxes/{id}", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(controller.SandboxView{
			Sandbox: metadata.Sandbox{ID: r.PathValue("id"), OwnerID: "alex", State: "torn_down"},
		})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	client := &Client{BaseURL: server.URL, ActorID: "alex", HTTPClient: server.Client()}
	view, status, err := client.Create(context.Background(), "sbx-1", "", "create-1")
	if err != nil || status != http.StatusCreated || view.Sandbox.ID != "sbx-1" {
		t.Fatalf("Create() status=%d view=%#v err=%v", status, view, err)
	}
	if sawActor != "alex" || sawIdempotency != "create-1" {
		t.Fatalf("headers actor=%q idempotency=%q", sawActor, sawIdempotency)
	}
	list, err := client.List(context.Background())
	if err != nil || len(list) != 1 || list[0].ID != "sbx-1" {
		t.Fatalf("List() = %#v err=%v", list, err)
	}
	inspected, err := client.Inspect(context.Background(), "sbx-1")
	if err != nil || inspected.Sandbox.ID != "sbx-1" {
		t.Fatalf("Inspect() = %#v err=%v", inspected, err)
	}
	destroyed, err := client.Destroy(context.Background(), "sbx-1", "destroy-1")
	if err != nil || destroyed.Sandbox.State != "torn_down" {
		t.Fatalf("Destroy() = %#v err=%v", destroyed, err)
	}
}

func TestClientQueryTelemetryAndAPIError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/sandboxes/{id}/telemetry/query", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(TelemetryQueryResult{
			SandboxID:     r.PathValue("id"),
			Signal:        "logs",
			AppliedFilter: `telemetry.origin="sandbox", sandbox.id="sbx-1"`,
			ScopedQuery:   `{telemetry_origin="sandbox", sandbox_id="sbx-1"}`,
			Result:        json.RawMessage(`{"status":"success"}`),
		})
	})
	mux.HandleFunc("GET /api/v1/sandboxes/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]string{"code": "sandbox_forbidden", "message": "sandbox belongs to another owner"},
		})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	client := &Client{BaseURL: server.URL, ActorID: "alex", HTTPClient: server.Client()}
	result, err := client.QueryTelemetry(context.Background(), "sbx-1", "logs", `{app="demo"}`)
	if err != nil || result.Signal != "logs" || !strings.Contains(string(result.Result), "success") {
		t.Fatalf("QueryTelemetry() = %#v err=%v", result, err)
	}
	_, err = client.Inspect(context.Background(), "sbx-other")
	apiErr, ok := err.(*APIError)
	if !ok || apiErr.Code != "sandbox_forbidden" || apiErr.Status != http.StatusForbidden {
		t.Fatalf("Inspect() error = %#v", err)
	}
}

func TestClientRequiresActorAndBaseURL(t *testing.T) {
	client := &Client{}
	if _, _, err := client.Create(context.Background(), "sbx-1", "", "key"); err == nil || !strings.Contains(err.Error(), "controller URL is required") {
		t.Fatalf("Create() err = %v", err)
	}
	client.BaseURL = "http://127.0.0.1:9"
	if _, _, err := client.Create(context.Background(), "sbx-1", "", "key"); err == nil || !strings.Contains(err.Error(), "actor id is required") {
		t.Fatalf("Create() err = %v", err)
	}
}
