package argocd

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sandtrap/platform/internal/ops/opexec"
)

func slicesContains(args []string, target string) bool {
	for _, arg := range args {
		if arg == target {
			return true
		}
	}
	return false
}

func healthyAppOutputs() map[string]opexec.OutputResult {
	outputs := make(map[string]opexec.OutputResult)
	for _, app := range requiredApps {
		key := "kubectl -n argocd get application " + app + " -o jsonpath={.status.sync.status} {.status.health.status}"
		outputs[key] = opexec.OutputResult{Data: []byte("Synced Healthy")}
	}
	return outputs
}

func TestWaitForAppsRequiresHealthyAndSynced(t *testing.T) {
	runner := &opexec.FakeRunner{Outputs: healthyAppOutputs()}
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
	var stdout strings.Builder
	err := WaitForApps(context.Background(), ApplyRootOptions{
		Runner: runner, Root: t.TempDir(), Timeout: 20 * time.Millisecond,
		Stdout: &stdout, Stderr: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error = %v", err)
	}
	if !strings.Contains(stdout.String(), "still waiting:") {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestWaitForAppsRespectsContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runner := &opexec.FakeRunner{
		Outputs: map[string]opexec.OutputResult{
			"kubectl -n argocd get application observability-loki -o jsonpath={.status.sync.status} {.status.health.status}": {
				Data: []byte("OutOfSync Progressing"),
			},
		},
	}
	err := WaitForApps(ctx, ApplyRootOptions{
		Runner: runner, Root: t.TempDir(), Timeout: time.Second,
		Stdout: io.Discard, Stderr: io.Discard,
	})
	if !errors.Is(err, context.Canceled) {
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

func TestApplyRootAppliesManifestAndWaits(t *testing.T) {
	root := t.TempDir()
	manifest := filepath.Join(root, rootManifest)
	if err := os.MkdirAll(filepath.Dir(manifest), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, []byte("kind: Application\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := &opexec.FakeRunner{Outputs: healthyAppOutputs()}
	var stdout strings.Builder
	err := ApplyRoot(context.Background(), ApplyRootOptions{
		Runner: runner, Root: root, Timeout: time.Second, Stdout: &stdout,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "Applying ArgoCD root Application.") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if !strings.Contains(stdout.String(), "Removing orphaned observability resources") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	applied := false
	orphanDeletes := 0
	refreshes := 0
	for _, cmd := range runner.Commands {
		if cmd.Name == "kubectl" && len(cmd.Args) >= 2 && cmd.Args[0] == "apply" && cmd.Args[1] == "-f" {
			applied = true
		}
		if cmd.Name == "kubectl" && len(cmd.Args) >= 3 && cmd.Args[0] == "-n" && cmd.Args[1] == platformNS && cmd.Args[2] == "delete" {
			orphanDeletes++
		}
		if cmd.Name == "kubectl" && len(cmd.Args) >= 4 && cmd.Args[2] == "patch" && cmd.Args[3] == "application" {
			refreshes++
		}
	}
	if !applied {
		t.Fatalf("commands = %#v", runner.Commands)
	}
	if orphanDeletes != len(observabilityOrphans) {
		t.Fatalf("orphanDeletes = %d, want %d; commands = %#v", orphanDeletes, len(observabilityOrphans), runner.Commands)
	}
	if refreshes != len(requiredApps) {
		t.Fatalf("refreshes = %d, want %d", refreshes, len(requiredApps))
	}
}

func TestApplyRootApplyFailure(t *testing.T) {
	root := t.TempDir()
	manifest := filepath.Join(root, rootManifest)
	if err := os.MkdirAll(filepath.Dir(manifest), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, []byte("kind: Application\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := &opexec.FakeRunner{
		RunResults: map[string]error{
			"kubectl apply -f " + manifest: errors.New("apply failed"),
		},
	}
	err := ApplyRoot(context.Background(), ApplyRootOptions{
		Runner: runner, Root: root, Timeout: time.Second, Stderr: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "apply ArgoCD root Application") {
		t.Fatalf("error = %v", err)
	}
}

func TestSyncApplicationRefreshesAndWaits(t *testing.T) {
	runner := &opexec.FakeRunner{
		Outputs: map[string]opexec.OutputResult{
			"kubectl -n argocd get application sandtrap-controller -o jsonpath={.status.sync.status} {.status.health.status}": {
				Data: []byte("Synced Healthy"),
			},
		},
	}
	err := SyncApplication(context.Background(), ApplyRootOptions{
		Runner: runner, Root: t.TempDir(), Timeout: time.Second, Stdout: io.Discard, Stderr: io.Discard,
	}, "sandtrap-controller")
	if err != nil {
		t.Fatal(err)
	}
	patched := false
	for _, cmd := range runner.Commands {
		if cmd.Name == "kubectl" && slicesContains(cmd.Args, "patch") {
			patched = true
		}
	}
	if !patched {
		t.Fatalf("commands = %#v", runner.Commands)
	}
}

func TestSyncApplicationPatchFailure(t *testing.T) {
	runner := &opexec.FakeRunner{
		RunResults: map[string]error{
			"kubectl -n argocd patch application sandtrap-controller --type merge -p {\"metadata\":{\"annotations\":{\"argocd.argoproj.io/refresh\":\"hard\"}}}": errors.New("patch"),
		},
	}
	err := SyncApplication(context.Background(), ApplyRootOptions{
		Runner: runner, Root: t.TempDir(), Timeout: time.Second, Stderr: io.Discard,
	}, "sandtrap-controller")
	if err == nil || !strings.Contains(err.Error(), "refresh ArgoCD application") {
		t.Fatalf("error = %v", err)
	}
}

func TestNormalizeRequiresRoot(t *testing.T) {
	_, _, _, _, _, err := normalize(ApplyRootOptions{})
	if err == nil || !strings.Contains(err.Error(), "repository root is required") {
		t.Fatalf("error = %v", err)
	}
}

func TestAppStatusReadFailure(t *testing.T) {
	runner := &opexec.FakeRunner{
		RunResults: map[string]error{
			"kubectl -n argocd get application observability-loki -o jsonpath={.status.sync.status} {.status.health.status}": errors.New("get"),
		},
	}
	_, _, err := appStatus(context.Background(), runner, "observability-loki", io.Discard)
	if err == nil || !strings.Contains(err.Error(), "read ArgoCD application") {
		t.Fatalf("error = %v", err)
	}
}
