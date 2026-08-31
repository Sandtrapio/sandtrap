package catalog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseRejectsTagOnlyAdmission(t *testing.T) {
	t.Parallel()
	_, err := Parse([]byte(`{
  "kind": "http_api_fixture",
  "version": "0.1.0",
  "display_name": "HTTP API fixture",
  "description": "test",
  "image": {"repository": "sandtrap/http-api-fixture", "tag": "0.1.0", "digest": ""},
  "manifests": {"path": "fixtures/http-api/k8s"},
  "inputs": [],
  "limits": {"cpu_request": "25m", "cpu_limit": "100m", "memory_request": "32Mi", "memory_limit": "96Mi", "replicas": 1},
  "telemetry": {
    "origin": "sandbox",
    "resource_attributes": ["fixture.kind"],
    "spans": ["fixture.work"],
    "metrics": ["sandtrap.fixture.requests"],
    "logs": ["fixture request completed"]
  },
  "lifecycle": {"provisioner": "controller", "teardown": "namespace_delete", "ownership": "platform"},
  "admission": {"require_digest": false}
}`))
	if err == nil || !strings.Contains(err.Error(), "require_digest") {
		t.Fatalf("Parse() error = %v, want require_digest failure", err)
	}
}

func TestAdmittedImageRefRequiresDigest(t *testing.T) {
	t.Parallel()
	entry := validEntry("")
	if entry.ReadyForAdmission() {
		t.Fatal("ReadyForAdmission() = true without digest")
	}
	if _, err := entry.AdmittedImageRef(); err == nil {
		t.Fatal("AdmittedImageRef() succeeded without digest")
	}

	entry.Image.Digest = "sha256:" + strings.Repeat("a", 64)
	ref, err := entry.AdmittedImageRef()
	if err != nil {
		t.Fatalf("AdmittedImageRef() error = %v", err)
	}
	want := "sandtrap/http-api-fixture@sha256:" + strings.Repeat("a", 64)
	if ref != want {
		t.Fatalf("AdmittedImageRef() = %q, want %q", ref, want)
	}
}

func TestLoadHTTPAPIFixtureCatalog(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	entry, err := LoadFile(filepath.Join(root, "fixtures", "http-api", "catalog.json"))
	if err != nil {
		t.Fatalf("LoadFile() error = %v", err)
	}
	if entry.Kind != "http_api_fixture" {
		t.Fatalf("kind = %q", entry.Kind)
	}
	if entry.LocalDevImageRef() != "sandtrap/http-api-fixture:0.1.0" {
		t.Fatalf("LocalDevImageRef() = %q", entry.LocalDevImageRef())
	}
	if !entry.ReadyForAdmission() {
		t.Fatal("published http_api_fixture catalog must record an immutable image digest")
	}
	ref, err := entry.AdmittedImageRef()
	if err != nil {
		t.Fatalf("AdmittedImageRef() error = %v", err)
	}
	if !strings.HasPrefix(ref, "sandtrap/http-api-fixture@sha256:") {
		t.Fatalf("AdmittedImageRef() = %q, want repository@sha256:…", ref)
	}
	if strings.Contains(ref, ":0.1.0") {
		t.Fatalf("AdmittedImageRef() must not use a mutable tag, got %q", ref)
	}
	if entry.Image.Digest != "sha256:2e7bba14ada24525dcc55556ceec16eb3a5c9095f8999a4f7d5123db7c6299d4" {
		t.Fatalf("image.digest = %q, want recorded OCI digest", entry.Image.Digest)
	}
}

func TestAdmittedImageRefRejectsTagOnlyImage(t *testing.T) {
	t.Parallel()
	entry := validEntry("")
	if _, err := entry.AdmittedImageRef(); err == nil || !strings.Contains(err.Error(), "image digest required") {
		t.Fatalf("AdmittedImageRef() error = %v, want digest required", err)
	}
	// Tag-shaped digest values must not admit.
	entry.Image.Digest = "0.1.0"
	if entry.ReadyForAdmission() {
		t.Fatal("ReadyForAdmission() = true for tag-shaped digest")
	}
	if _, err := entry.AdmittedImageRef(); err == nil {
		t.Fatal("AdmittedImageRef() succeeded with tag-shaped digest")
	}
}

func validEntry(digest string) Entry {
	return Entry{
		Kind:        "http_api_fixture",
		Version:     "0.1.0",
		DisplayName: "HTTP API fixture",
		Description: "Bounded mock HTTP API with OTLP telemetry",
		Image:       Image{Repository: "sandtrap/http-api-fixture", Tag: "0.1.0", Digest: digest},
		Manifests:   Manifests{Path: "fixtures/http-api/k8s"},
		Limits:      Limits{CPURequest: "25m", CPULimit: "100m", MemoryRequest: "32Mi", MemoryLimit: "96Mi", Replicas: 1},
		Telemetry: Telemetry{
			Origin:             "sandbox",
			ResourceAttributes: []string{"fixture.kind"},
			Spans:              []string{"fixture.work"},
			Metrics:            []string{"sandtrap.fixture.requests"},
			Logs:               []string{"fixture request completed"},
		},
		Lifecycle: Lifecycle{Provisioner: "controller", Teardown: "namespace_delete", Ownership: "platform"},
		Admission: Admission{RequireDigest: true},
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			if data, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil && strings.Contains(string(data), "module github.com/sandtrap/platform") {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("repository root not found")
		}
		dir = parent
	}
}
