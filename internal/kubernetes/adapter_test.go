package kubernetes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sandtrap/platform/internal/controller"
	"github.com/sandtrap/platform/internal/lifecycle"
)

var _ controller.NamespaceManager = (*Adapter)(nil)

func TestEnsureSandboxNamespaceAppliesIsolationContract(t *testing.T) {
	var mu sync.Mutex
	resources := map[string]map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPatch {
			t.Errorf("method = %s, want PATCH", request.Method)
		}
		if request.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("authorization = %q", request.Header.Get("Authorization"))
		}
		if request.Header.Get("Content-Type") != "application/apply-patch+yaml" {
			t.Errorf("content type = %q", request.Header.Get("Content-Type"))
		}
		if request.URL.Query().Get("fieldManager") != fieldManager || request.URL.Query().Get("force") != "true" {
			t.Errorf("apply query = %q", request.URL.RawQuery)
		}
		var resource map[string]any
		if err := json.NewDecoder(request.Body).Decode(&resource); err != nil {
			t.Errorf("decode body: %v", err)
		}
		mu.Lock()
		resources[resource["kind"].(string)+":"+request.URL.Path] = resource
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()

	adapter, err := New(server.URL, server.Client(), "test-token")
	if err != nil {
		t.Fatal(err)
	}
	sandbox := lifecycle.Sandbox{ID: "sbx-1", OwnerID: "owner@example.com", Namespace: "sbx-1"}
	if err := adapter.EnsureSandboxNamespace(context.Background(), sandbox); err != nil {
		t.Fatal(err)
	}

	if len(resources) != 5 {
		t.Fatalf("applied %d resources, want 5: %#v", len(resources), resources)
	}
	namespace := resources["Namespace:/api/v1/namespaces/sbx-1"]
	metadata := namespace["metadata"].(map[string]any)
	annotations := metadata["annotations"].(map[string]any)
	if annotations["sandtrap.dev/owner-id"] != "owner@example.com" {
		t.Fatalf("namespace annotations = %#v", annotations)
	}
	quota := resources["ResourceQuota:/api/v1/namespaces/sbx-1/resourcequotas/sandbox-default"]
	hard := quota["spec"].(map[string]any)["hard"].(map[string]any)
	if hard["pods"] != "10" || hard["requests.storage"] != "5Gi" {
		t.Fatalf("quota hard limits = %#v", hard)
	}
	egress := resources["NetworkPolicy:/apis/networking.k8s.io/v1/namespaces/sbx-1/networkpolicies/allow-dns-and-otel"]
	encoded, _ := json.Marshal(egress)
	if !strings.Contains(string(encoded), "kube-dns") || !strings.Contains(string(encoded), "4318") {
		t.Fatalf("egress policy = %s", encoded)
	}
}

func TestEnsureSandboxNamespaceIsRetrySafe(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		requests++
		if request.Method != http.MethodPatch {
			t.Fatalf("method = %s", request.Method)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	adapter, _ := New(server.URL, server.Client(), "test-token")
	sandbox := lifecycle.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1"}

	if err := adapter.EnsureSandboxNamespace(context.Background(), sandbox); err != nil {
		t.Fatal(err)
	}
	if err := adapter.EnsureSandboxNamespace(context.Background(), sandbox); err != nil {
		t.Fatal(err)
	}
	if requests != 10 {
		t.Fatalf("requests = %d, want 10 server-side apply requests", requests)
	}
}

func TestDeleteSandboxNamespaceTreatsMissingAsSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodDelete || request.URL.Path != "/api/v1/namespaces/sbx-1" {
			t.Fatalf("request = %s %s", request.Method, request.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	adapter, _ := New(server.URL, server.Client(), "test-token")

	if err := adapter.DeleteSandboxNamespace(context.Background(), lifecycle.Sandbox{ID: "sbx-1"}); err != nil {
		t.Fatalf("DeleteSandboxNamespace() error = %v", err)
	}
}

func TestEnsureSandboxNamespaceRejectsInvalidBoundary(t *testing.T) {
	adapter, _ := New("https://kubernetes.default.svc", http.DefaultClient, "test-token")
	for _, sandbox := range []lifecycle.Sandbox{
		{ID: "sbx-1", OwnerID: "owner-1", Namespace: "Invalid_Name"},
		{ID: "", OwnerID: "owner-1", Namespace: "sbx-1"},
		{ID: "sbx-1", OwnerID: "", Namespace: "sbx-1"},
	} {
		if err := adapter.EnsureSandboxNamespace(context.Background(), sandbox); err == nil {
			t.Fatalf("EnsureSandboxNamespace(%#v) succeeded", sandbox)
		}
	}
}

func TestNewRejectsBearerTokenOverRemoteHTTP(t *testing.T) {
	if _, err := New("http://kubernetes.example.test", http.DefaultClient, "test-token"); err == nil {
		t.Fatal("New() allowed a bearer token over remote HTTP")
	}
}

func TestAPIErrorUsesBoundedKubernetesMessage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"service account may not create resourcequotas"}`))
	}))
	defer server.Close()
	adapter, _ := New(server.URL, server.Client(), "test-token")

	err := adapter.EnsureSandboxNamespace(context.Background(), lifecycle.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1"})
	if err == nil || !strings.Contains(err.Error(), "status 403") || !strings.Contains(err.Error(), "may not create") {
		t.Fatalf("EnsureSandboxNamespace() error = %v", err)
	}
}
