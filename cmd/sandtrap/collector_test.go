package main

import (
	"net/url"
	"os"
	"testing"

	"gopkg.in/yaml.v3"
)

// The controller probes the collector at the name the Helm chart gives the
// Service. This reads the host from the probe the controller is actually
// configured with, with the override unset, and compares it with the
// fullnameOverride in the values file.
func TestControllerCollectorProbeHostMatchesHelmFullnameOverride(t *testing.T) {
	raw, err := os.ReadFile("../../infra/values/otel-collector.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		FullnameOverride string `yaml:"fullnameOverride"`
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	if values.FullnameOverride == "" {
		t.Fatal("infra/values/otel-collector.yaml must set fullnameOverride")
	}

	t.Setenv("OTEL_COLLECTOR_HEALTH_URL", "")
	got := collectorHealthURL()
	u, err := url.Parse(got)
	if err != nil {
		t.Fatalf("parse %q: %v", got, err)
	}
	if u.Hostname() != values.FullnameOverride {
		t.Errorf("controller collector probe host = %q (url %q), want %q", u.Hostname(), got, values.FullnameOverride)
	}

	t.Setenv("OTEL_COLLECTOR_HEALTH_URL", "http://override.example:13133/")
	if got := collectorHealthURL(); got != "http://override.example:13133/" {
		t.Errorf("override ignored: got %q", got)
	}
}
