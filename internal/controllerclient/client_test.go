package controllerclient

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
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

func TestTransportErrorOmitsURLUserinfo(t *testing.T) {
	client := &Client{BaseURL: "http://dummy-user:dummy-pass@127.0.0.1:1", ActorID: "alex"}
	_, err := client.List(context.Background())
	if err == nil {
		t.Fatal("expected a connection error")
	}
	for _, secret := range []string{"dummy-user", "dummy-pass"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error leaks %q: %v", secret, err)
		}
	}
	if !strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Errorf("error lost the host: %v", err)
	}
	var netErr *net.OpError
	if !errors.As(err, &netErr) {
		t.Errorf("cause chain was lost: %v", err)
	}
}

func TestRedactURLs(t *testing.T) {
	got := RedactURLs(`Get "https://tok@host:1/x?a=b": dial https://u:p@h/y failed; mail a@b.c`)
	if strings.Contains(got, "tok") || strings.Contains(got, "u:p") || !strings.Contains(got, "a@b.c") {
		t.Errorf("RedactURLs = %q", got)
	}
}

func TestTransportErrorOmitsQueryAndFragmentFromRedirects(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close() // the redirect target now refuses connections
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, deadURL+"/next?token=dummy-query-token&x=1#dummy-fragment", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)

	client := &Client{BaseURL: redirector.URL + "?token=dummy-base-token", ActorID: "alex"}
	_, err := client.List(context.Background())
	if err == nil {
		t.Fatal("expected a connection error")
	}
	for _, secret := range []string{"dummy-query-token", "dummy-fragment", "dummy-base-token", "token="} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error leaks %q: %v", secret, err)
		}
	}
	if !strings.Contains(err.Error(), "/next") {
		t.Errorf("error lost the redirect path: %v", err)
	}
}

func TestRedactURLsDropsQueryAndFragment(t *testing.T) {
	got := RedactURLs(`Get "http://u:p@h:1/a/b?token=SECRET#frag": dial http://h/c?k=SECRET2: refused; see https://x/y`)
	for _, secret := range []string{"SECRET", "frag", "u:p", "k="} {
		if strings.Contains(got, secret) {
			t.Errorf("RedactURLs leaks %q: %s", secret, got)
		}
	}
	for _, keep := range []string{"http://h:1/a/b", "http://h/c", "https://x/y"} {
		if !strings.Contains(got, keep) {
			t.Errorf("RedactURLs lost %q: %s", keep, got)
		}
	}
}

func TestMalformedRedirectLocationDoesNotLeakToken(t *testing.T) {
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// An invalid path escape and an apostrophe before the token.
		w.Header().Set("Location", "http://127.0.0.1:1/bad%zz/path?note='x&token=dummy-malformed-token")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)
	client := &Client{BaseURL: redirector.URL, ActorID: "alex"}
	_, err := client.List(context.Background())
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, leak := range []string{"dummy-malformed-token", "token=", "note=", "bad%zz"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("error leaks %q: %v", leak, err)
		}
	}
	if !strings.Contains(err.Error(), "redirect location could not be parsed") {
		t.Errorf("error = %v", err)
	}
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		t.Errorf("original *url.Error is not reachable: %v", err)
	}
}

func TestRedactURLsConsumesTokenThroughQuotes(t *testing.T) {
	got := RedactURLs(`bad http://h/p?a='x"&token=SECRET more text`)
	if strings.Contains(got, "SECRET") || strings.Contains(got, "token") || !strings.HasSuffix(got, "more text") {
		t.Errorf("RedactURLs = %q", got)
	}
}
