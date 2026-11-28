package controllertest

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func do(t *testing.T, server *httptest.Server, method, path, actor, key, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(context.Background(), method, server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Sandtrap-Actor-ID", actor)
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	data, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(data)
}

func TestHandlerServesRealLifecycle(t *testing.T) {
	server := httptest.NewServer(Handler())
	defer server.Close()

	if status, body := do(t, server, "POST", "/api/v1/sandboxes", "a", "k1", `{"id":"sbx-1","namespace":"sbx-1","spec":{}}`); status != 400 {
		t.Fatalf("unknown fields: status %d %s", status, body)
	}
	if status, body := do(t, server, "POST", "/api/v1/sandboxes", "a", "k1", `{"id":"sbx-1","namespace":"sbx-1"}`); status != 201 {
		t.Fatalf("create: status %d %s", status, body)
	}
	if status, body := do(t, server, "POST", "/api/v1/sandboxes/sbx-1/resources", "a", "k1:http_api_fixture", `{"kind":"http_api_fixture"}`); status != 201 || !strings.Contains(body, "http_api_fixture") {
		t.Fatalf("provision: status %d %s", status, body)
	}
	if status, body := do(t, server, "POST", "/api/v1/sandboxes/sbx-1/telemetry/query", "a", "", `{"signal":"logs","query":"|= \"line\""}`); status != 200 {
		t.Fatalf("telemetry: status %d %s", status, body)
	}
	if status, _ := do(t, server, "GET", "/api/v1/sandboxes/sbx-1", "b", "", ""); status != 403 {
		t.Fatalf("other actor: status %d", status)
	}
	if status, _ := do(t, server, "GET", "/v1/sandboxes", "a", "", ""); status != 404 {
		t.Fatalf("unversioned path should 404, got %d", status)
	}
	if status, body := do(t, server, "DELETE", "/api/v1/sandboxes/sbx-1", "a", "d1", ""); status != 200 || !strings.Contains(body, "torn_down") {
		t.Fatalf("destroy: status %d %s", status, body)
	}
}
