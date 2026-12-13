package kubernetes

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sandtrap/platform/internal/catalog"
	"github.com/sandtrap/platform/internal/lifecycle"
)

const repoRoot = "../.."

func hostOf(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return u.Hostname()
}

func readRepoFile(t *testing.T, rel string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return data
}

// The generated fixture Deployments must inject the collector host that the
// Helm values name. This reads the env the real fixtureDeployment builds, not
// the constant.
func TestFixtureDeploymentCollectorHostMatchesHelmFullnameOverride(t *testing.T) {
	var values struct {
		FullnameOverride string `yaml:"fullnameOverride"`
	}
	if err := yaml.Unmarshal(readRepoFile(t, "infra/values/otel-collector.yaml"), &values); err != nil {
		t.Fatalf("parse values: %v", err)
	}
	if values.FullnameOverride == "" {
		t.Fatal("infra/values/otel-collector.yaml must set fullnameOverride")
	}
	want := values.FullnameOverride + "." + CollectorNamespace + ".svc.cluster.local"

	entry := catalog.Entry{Limits: catalog.Limits{CPURequest: "25m", CPULimit: "100m", MemoryRequest: "32Mi", MemoryLimit: "96Mi", Replicas: 1}}
	sandbox := lifecycle.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1"}
	imageRef := "sandtrap/fixture@sha256:" + strings.Repeat("d", 64)
	for name, spec := range map[string]fixtureWorkloadSpec{
		"http_api_fixture":    httpAPIFixtureSpec(),
		"dependency_emulator": dependencyEmulatorFixtureSpec(),
	} {
		dep := fixtureDeployment("sbx-1", sandbox, entry, imageRef, spec)
		containers := dep["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)
		found := false
		for _, c := range containers {
			for _, e := range c.(map[string]any)["env"].([]any) {
				env := e.(map[string]any)
				if env["name"] == "OTEL_EXPORTER_OTLP_ENDPOINT" {
					found = true
					if got := hostOf(t, env["value"].(string)); got != want {
						t.Errorf("%s: generated Deployment endpoint host = %q, want %q", name, got, want)
					}
				}
			}
		}
		if !found {
			t.Errorf("%s: generated Deployment has no OTEL_EXPORTER_OTLP_ENDPOINT env", name)
		}
	}
}

func TestCollectorNameMatchesHelmFullnameOverride(t *testing.T) {
	var values struct {
		FullnameOverride string `yaml:"fullnameOverride"`
	}
	if err := yaml.Unmarshal(readRepoFile(t, "infra/values/otel-collector.yaml"), &values); err != nil {
		t.Fatalf("parse values: %v", err)
	}
	name := values.FullnameOverride
	if name == "" {
		t.Fatal("infra/values/otel-collector.yaml must set fullnameOverride")
	}
	if CollectorServiceName != name {
		t.Errorf("CollectorServiceName = %q, fullnameOverride = %q", CollectorServiceName, name)
	}
	wantSandboxHost := name + "." + CollectorNamespace + ".svc.cluster.local"
	if got := hostOf(t, CollectorSandboxEndpoint); got != wantSandboxHost {
		t.Errorf("injected endpoint host = %q, want %q", got, wantSandboxHost)
	}
	if got := hostOf(t, CollectorHealthURL); got != name {
		t.Errorf("health probe host = %q, want %q", got, name)
	}

	// Fixture catalogs and manifests carry the same endpoint as a literal.
	for _, rel := range []string{"fixtures/http-api/catalog.json", "fixtures/dependency-emulator/catalog.json"} {
		var cat struct {
			Inputs []struct {
				Name    string `json:"name"`
				Default string `json:"default"`
			} `json:"inputs"`
		}
		if err := json.Unmarshal(readRepoFile(t, rel), &cat); err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		found := false
		for _, e := range cat.Inputs {
			if e.Name == "OTEL_EXPORTER_OTLP_ENDPOINT" {
				found = true
				if got := hostOf(t, e.Default); got != wantSandboxHost {
					t.Errorf("%s default host = %q, want %q", rel, got, wantSandboxHost)
				}
			}
		}
		if !found {
			t.Errorf("%s has no OTEL_EXPORTER_OTLP_ENDPOINT entry", rel)
		}
	}
	for _, rel := range []string{"fixtures/http-api/k8s/deployment.yaml", "fixtures/dependency-emulator/k8s/deployment.yaml"} {
		var dep struct {
			Spec struct {
				Template struct {
					Spec struct {
						Containers []struct {
							Env []struct {
								Name  string `yaml:"name"`
								Value string `yaml:"value"`
							} `yaml:"env"`
						} `yaml:"containers"`
					} `yaml:"spec"`
				} `yaml:"template"`
			} `yaml:"spec"`
		}
		if err := yaml.Unmarshal(readRepoFile(t, rel), &dep); err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		found := false
		for _, c := range dep.Spec.Template.Spec.Containers {
			for _, e := range c.Env {
				if e.Name == "OTEL_EXPORTER_OTLP_ENDPOINT" {
					found = true
					if got := hostOf(t, e.Value); got != wantSandboxHost {
						t.Errorf("%s endpoint host = %q, want %q", rel, got, wantSandboxHost)
					}
				}
			}
		}
		if !found {
			t.Errorf("%s has no OTEL_EXPORTER_OTLP_ENDPOINT env", rel)
		}
	}
}
