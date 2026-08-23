package platformstatus

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestKubernetesProbeHealthyPods(t *testing.T) {
	now := time.Date(2026, 8, 22, 4, 50, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			_, _ = w.Write([]byte(`{"gitVersion":"v1"}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/jobs") {
			_, _ = w.Write([]byte(`{"items":[{"status":{"succeeded":1,"completionTime":"2026-08-22T04:48:00Z"}}]}`))
			return
		}
		if !strings.Contains(r.URL.RawQuery, "labelSelector") {
			t.Errorf("missing selector: %s", r.URL.String())
		}
		_, _ = w.Write([]byte(`{"items":[{"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`))
	}))
	defer server.Close()
	k := &KubernetesClient{BaseURL: server.URL, Namespace: "sandtrap-system", Token: "token", HTTP: server.Client(), Now: func() time.Time { return now }}
	for _, p := range k.Probes() {
		if err := p.Run(context.Background()); err != nil {
			t.Errorf("%s: %v", p.Name, err)
		}
	}
}

func TestKubernetesProbePermissionDenied(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer server.Close()
	k := &KubernetesClient{BaseURL: server.URL, Namespace: "sandtrap-system", HTTP: server.Client()}
	if err := k.Probes()[0].Run(context.Background()); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestKubernetesBackupProbeMissing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/jobs") {
			_, _ = w.Write([]byte(`{"items":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`))
	}))
	defer server.Close()
	k := &KubernetesClient{BaseURL: server.URL, Namespace: "sandtrap-system", HTTP: server.Client()}
	backup := backupProbe(k)
	err := backup.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no successful PostgreSQL backup") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestKubernetesBackupProbeFresh(t *testing.T) {
	now := time.Date(2026, 8, 22, 4, 50, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/jobs") {
			_, _ = w.Write([]byte(`{"items":[{"status":{"succeeded":1,"completionTime":"2026-08-22T04:48:00Z"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`))
	}))
	defer server.Close()
	k := &KubernetesClient{BaseURL: server.URL, Namespace: "sandtrap-system", HTTP: server.Client(), Now: func() time.Time { return now }}
	if err := backupProbe(k).Run(context.Background()); err != nil {
		t.Fatalf("fresh backup probe failed: %v", err)
	}
}

func TestKubernetesBackupProbeIgnoresUnsuccessfulJobs(t *testing.T) {
	now := time.Date(2026, 8, 22, 4, 50, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/jobs") {
			_, _ = w.Write([]byte(`{"items":[
				{"status":{"succeeded":0,"completionTime":"2026-08-22T04:48:00Z"}},
				{"status":{"succeeded":1}}
			]}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`))
	}))
	defer server.Close()
	k := &KubernetesClient{BaseURL: server.URL, Namespace: "sandtrap-system", HTTP: server.Client(), Now: func() time.Time { return now }}
	err := backupProbe(k).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no successful PostgreSQL backup") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func backupProbe(k *KubernetesClient) Probe {
	for _, probe := range k.Probes() {
		if probe.Name == "kubernetes.postgresql_backup" {
			return probe
		}
	}
	return Probe{}
}

func TestKubernetesProbeStale(t *testing.T) {
	now := time.Date(2026, 8, 22, 4, 50, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/jobs") {
			_, _ = w.Write([]byte(`{"items":[{"status":{"succeeded":1,"completionTime":"2026-08-20T04:48:00Z"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`))
	}))
	defer server.Close()
	k := &KubernetesClient{BaseURL: server.URL, Namespace: "sandtrap-system", HTTP: server.Client(), Now: func() time.Time { return now }}
	var backup Probe
	for _, probe := range k.Probes() {
		if probe.Name == "kubernetes.postgresql_backup" {
			backup = probe
			break
		}
	}
	if backup.Run == nil {
		t.Fatal("backup probe is missing")
	}
	err := backup.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("unexpected error: %v", err)
	}
}
