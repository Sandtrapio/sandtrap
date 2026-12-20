package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type recordRoundTripper struct{ hosts []string }

func (r *recordRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	r.hosts = append(r.hosts, req.URL.Hostname())
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
}

// The controller registers backendProbes at startup. This runs the
// backend.otel_collector probe it returns, with the override unset, and
// records the host it actually requests, then compares it with the
// fullnameOverride in the Helm values.
func TestRegisteredCollectorProbeHostMatchesHelmFullnameOverride(t *testing.T) {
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

	probeHost := func(t *testing.T) string {
		t.Helper()
		rt := &recordRoundTripper{}
		for _, p := range backendProbes(&http.Client{Transport: rt}) {
			if p.Name != "backend.otel_collector" {
				continue
			}
			if err := p.Run(context.Background()); err != nil {
				t.Fatalf("probe run: %v", err)
			}
			if len(rt.hosts) != 1 {
				t.Fatalf("probe made %d requests, want 1", len(rt.hosts))
			}
			return rt.hosts[0]
		}
		t.Fatal("backendProbes has no backend.otel_collector probe")
		return ""
	}

	t.Setenv("OTEL_COLLECTOR_HEALTH_URL", "")
	if got := probeHost(t); got != values.FullnameOverride {
		t.Errorf("registered collector probe requests host %q, want %q", got, values.FullnameOverride)
	}

	t.Setenv("OTEL_COLLECTOR_HEALTH_URL", "http://override.example:13133/")
	if got := probeHost(t); got != "override.example" {
		t.Errorf("override ignored: probe requests host %q", got)
	}
}
