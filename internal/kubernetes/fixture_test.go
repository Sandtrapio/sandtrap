package kubernetes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sandtrap/platform/internal/catalog"
	"github.com/sandtrap/platform/internal/lifecycle"
)

func TestEnsureCatalogWorkloadAppliesDigestPinnedFixture(t *testing.T) {
	digest := "sha256:" + strings.Repeat("d", 64)
	imageRef := "sandtrap/http-api-fixture@" + digest
	var mu sync.Mutex
	resources := map[string]map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPatch {
			t.Errorf("method = %s", request.Method)
		}
		var resource map[string]any
		if err := json.NewDecoder(request.Body).Decode(&resource); err != nil {
			t.Errorf("decode: %v", err)
		}
		mu.Lock()
		resources[resource["kind"].(string)] = resource
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()

	adapter, err := New(server.URL, server.Client(), "test-token")
	if err != nil {
		t.Fatal(err)
	}
	entry := catalog.Entry{
		Kind:   "http_api_fixture",
		Limits: catalog.Limits{CPURequest: "25m", CPULimit: "100m", MemoryRequest: "32Mi", MemoryLimit: "96Mi", Replicas: 1},
	}
	sandbox := lifecycle.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1"}
	if err := adapter.EnsureCatalogWorkload(context.Background(), sandbox, entry, imageRef); err != nil {
		t.Fatal(err)
	}
	deployment := resources["Deployment"]
	container := deployment["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	if container["image"] != imageRef {
		t.Fatalf("image = %v, want digest-pinned ref", container["image"])
	}
	if container["imagePullPolicy"] != "IfNotPresent" {
		t.Fatalf("imagePullPolicy = %v", container["imagePullPolicy"])
	}
	podSpec := deployment["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	sec := podSpec["securityContext"].(map[string]any)
	if sec["runAsUser"] != 65532 && sec["runAsUser"] != float64(65532) {
		t.Fatalf("runAsUser = %v, want 65532", sec["runAsUser"])
	}
	if _, ok := resources["Service"]; !ok {
		t.Fatal("service was not applied")
	}
}

func TestEnsureCatalogWorkloadAppliesDependencyEmulator(t *testing.T) {
	digest := "sha256:" + strings.Repeat("c", 64)
	imageRef := "sandtrap/dependency-emulator@" + digest
	var mu sync.Mutex
	resources := map[string]map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		var resource map[string]any
		if err := json.NewDecoder(request.Body).Decode(&resource); err != nil {
			t.Errorf("decode: %v", err)
		}
		mu.Lock()
		resources[resource["kind"].(string)] = resource
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()

	adapter, err := New(server.URL, server.Client(), "test-token")
	if err != nil {
		t.Fatal(err)
	}
	entry := catalog.Entry{
		Kind:   "dependency_emulator",
		Limits: catalog.Limits{CPURequest: "25m", CPULimit: "100m", MemoryRequest: "32Mi", MemoryLimit: "96Mi", Replicas: 1},
	}
	sandbox := lifecycle.Sandbox{ID: "sbx-2", OwnerID: "owner-1", Namespace: "sbx-2"}
	if err := adapter.EnsureCatalogWorkload(context.Background(), sandbox, entry, imageRef); err != nil {
		t.Fatal(err)
	}
	deployment := resources["Deployment"]
	meta := deployment["metadata"].(map[string]any)
	labels := meta["labels"].(map[string]any)
	if labels["sandtrap.dev/catalog-kind"] != "dependency_emulator" {
		t.Fatalf("catalog-kind label = %v", labels["sandtrap.dev/catalog-kind"])
	}
	container := deployment["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	if container["image"] != imageRef {
		t.Fatalf("image = %v", container["image"])
	}
	if container["name"] != "dependency-emulator" {
		t.Fatalf("container name = %v", container["name"])
	}
	if _, ok := resources["Service"]; !ok {
		t.Fatal("service was not applied")
	}
}

func TestEnsureCatalogWorkloadRejectsUnknownKind(t *testing.T) {
	adapter, err := New("http://127.0.0.1:1", http.DefaultClient, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	err = adapter.EnsureCatalogWorkload(
		context.Background(),
		lifecycle.Sandbox{ID: "sbx-1", OwnerID: "o", Namespace: "sbx-1"},
		catalog.Entry{Kind: "unknown_kind"},
		"sandtrap/unknown@"+digest,
	)
	if err == nil || !strings.Contains(err.Error(), "no Kubernetes provisioner") {
		t.Fatalf("error = %v", err)
	}
}

func TestValidateAdmittedImageRejectsTagOnlyAcceptsDigest(t *testing.T) {
	t.Parallel()
	for _, tagOnly := range []string{
		"sandtrap/http-api-fixture:0.1.0",
		"sandtrap/http-api-fixture",
		"sandtrap/http-api-fixture@0.1.0",
		"sandtrap/http-api-fixture@sha256:deadbeef",
	} {
		if err := validateAdmittedImage(tagOnly); err == nil {
			t.Fatalf("validateAdmittedImage(%q) succeeded, want rejection", tagOnly)
		}
	}
	digest := "sha256:" + strings.Repeat("ab", 32)
	ref := "sandtrap/http-api-fixture@" + digest
	if err := validateAdmittedImage(ref); err != nil {
		t.Fatalf("validateAdmittedImage(%q) error = %v", ref, err)
	}
}
