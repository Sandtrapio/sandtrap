package argocd

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/sandtrap/platform/internal/ops/opexec"
)

func TestWaitForAppsRequiresHealthyAndSynced(t *testing.T) {
	runner := &opexec.FakeRunner{
		Outputs: map[string]opexec.OutputResult{
			"kubectl -n argocd get application observability-loki -o jsonpath={.status.sync.status} {.status.health.status}": {
				Data: []byte("Synced Healthy"),
			},
			"kubectl -n argocd get application observability-tempo -o jsonpath={.status.sync.status} {.status.health.status}": {
				Data: []byte("Synced Healthy"),
			},
			"kubectl -n argocd get application observability-prometheus -o jsonpath={.status.sync.status} {.status.health.status}": {
				Data: []byte("Synced Healthy"),
			},
			"kubectl -n argocd get application observability-otel-collector -o jsonpath={.status.sync.status} {.status.health.status}": {
				Data: []byte("Synced Healthy"),
			},
			"kubectl -n argocd get application sandtrap-controller -o jsonpath={.status.sync.status} {.status.health.status}": {
				Data: []byte("Synced Healthy"),
			},
			"kubectl -n argocd get application postgres-backup -o jsonpath={.status.sync.status} {.status.health.status}": {
				Data: []byte("Synced Healthy"),
			},
		},
	}
	err := WaitForApps(context.Background(), ApplyRootOptions{
		Runner: runner, Root: t.TempDir(), Timeout: time.Second,
		Stdout: io.Discard, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWaitForAppsTimesOutWhenUnhealthy(t *testing.T) {
	runner := &opexec.FakeRunner{
		Outputs: map[string]opexec.OutputResult{
			"kubectl -n argocd get application observability-loki -o jsonpath={.status.sync.status} {.status.health.status}": {
				Data: []byte("Synced Progressing"),
			},
		},
	}
	err := WaitForApps(context.Background(), ApplyRootOptions{
		Runner: runner, Root: t.TempDir(), Timeout: 20 * time.Millisecond,
		Stdout: io.Discard, Stderr: io.Discard,
	})
	if err == nil {
		t.Fatal("expected timeout")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error = %v", err)
	}
}

func TestApplyRootWaitsForServer(t *testing.T) {
	runner := &opexec.FakeRunner{
		RunResults: map[string]error{
			"kubectl -n argocd wait --for=condition=Available deployment/argocd-server --timeout=10m0s": errors.New("missing"),
		},
	}
	err := ApplyRoot(context.Background(), ApplyRootOptions{
		Runner: runner, Root: t.TempDir(), Stdout: io.Discard, Stderr: io.Discard,
	})
	if err == nil {
		t.Fatal("expected error")
	}
}
