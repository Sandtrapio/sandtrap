package catalog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadRegistryAppliesDigestOverride(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	fixtureDir := filepath.Join(root, "http-api")
	if err := os.MkdirAll(fixtureDir, 0o755); err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("b", 64)
	raw := `{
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
  "admission": {"require_digest": true}
}`
	if err := os.WriteFile(filepath.Join(fixtureDir, "catalog.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	reg, err := LoadRegistry(root, map[string]string{"http_api_fixture": digest})
	if err != nil {
		t.Fatalf("LoadRegistry() error = %v", err)
	}
	entry, err := reg.Entry("http_api_fixture")
	if err != nil {
		t.Fatal(err)
	}
	if !entry.ReadyForAdmission() {
		t.Fatal("entry should be ready after digest override")
	}
	ref, err := entry.AdmittedImageRef()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(ref, "@"+digest) {
		t.Fatalf("AdmittedImageRef() = %q", ref)
	}
}
