package kubernetes

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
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
