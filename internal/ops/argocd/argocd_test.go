package argocd

import (
	"context"
	"encoding/json"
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

func emptyApplicationJSON() []byte {
	return []byte(`{"status":{"resources":[]}}`)
}

func appStatusKey(app string) string {
	return "kubectl -n argocd get application " + app + " --ignore-not-found -o jsonpath={.status.sync.status} {.status.health.status}"
}

func appNameKey(app string) string {
	return "kubectl -n argocd get application " + app + " -o name --ignore-not-found"
}

func healthyAppOutputs() map[string]opexec.OutputResult {
	outputs := make(map[string]opexec.OutputResult)
	outputs[appStatusKey(rootApplication)] = opexec.OutputResult{Data: []byte("Synced Healthy")}
	outputs[appNameKey(rootApplication)] = opexec.OutputResult{Data: []byte("application.argoproj.io/" + rootApplication + "\n")}
	for _, app := range requiredApps {
		outputs[appStatusKey(app)] = opexec.OutputResult{Data: []byte("Synced Healthy")}
		outputs[appNameKey(app)] = opexec.OutputResult{Data: []byte("application.argoproj.io/" + app + "\n")}
	}
	for _, app := range observabilityApps {
		key := "kubectl -n argocd get application " + app + " -o json"
		outputs[key] = opexec.OutputResult{Data: emptyApplicationJSON()}
	}
	return outputs
}

func applicationJSON(t *testing.T, resources []applicationResource) []byte {
	t.Helper()
	status := applicationStatus{}
	status.Status.Resources = resources
	raw, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	return raw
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
			appStatusKey("observability-loki"): {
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
			appStatusKey("observability-loki"): {
				Data: []byte("Synced Progressing"),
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
		Runner: runner, Root: root, Timeout: time.Second, Token: "test-token", Stdout: &stdout,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "Ensuring ArgoCD repository credentials.") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if !strings.Contains(stdout.String(), "Applying ArgoCD root Application.") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if !strings.Contains(stdout.String(), "Waiting for sandtrap-root Application to be created.") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if !strings.Contains(stdout.String(), "Syncing ArgoCD root Application to create child Applications.") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if !strings.Contains(stdout.String(), "Waiting for ArgoCD child Applications to be created.") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if !strings.Contains(stdout.String(), "Reconciling observability drift") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	applied := false
	rootSyncPatches := 0
	syncPatches := 0
	for _, cmd := range runner.Commands {
		if cmd.Name == "kubectl" && len(cmd.Args) >= 2 && cmd.Args[0] == "apply" && cmd.Args[1] == "-f" {
			applied = true
		}
		if cmd.Name == "kubectl" && slicesContains(cmd.Args, "patch") && slicesContains(cmd.Args, "application") {
			for _, arg := range cmd.Args {
				if strings.Contains(arg, `"sync"`) {
					if slicesContains(cmd.Args, rootApplication) {
						rootSyncPatches++
					} else {
						syncPatches++
					}
					break
				}
			}
		}
	}
	if !applied {
		t.Fatalf("commands = %#v", runner.Commands)
	}
	if rootSyncPatches != 1 {
		t.Fatalf("rootSyncPatches = %d, want 1", rootSyncPatches)
	}
	if syncPatches != len(observabilityApps) {
		t.Fatalf("syncPatches = %d, want %d", syncPatches, len(observabilityApps))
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
		Runner: runner, Root: root, Timeout: time.Second, Token: "test-token", Stderr: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "apply ArgoCD root Application") {
		t.Fatalf("error = %v", err)
	}
}

func TestSyncApplicationRefreshesAndWaits(t *testing.T) {
	runner := &opexec.FakeRunner{
		Outputs: map[string]opexec.OutputResult{
			appStatusKey("sandtrap-controller"): {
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
			appStatusKey("observability-loki"): errors.New("get"),
		},
	}
	_, _, err := appStatus(context.Background(), runner, "observability-loki", io.Discard)
	if err == nil || !strings.Contains(err.Error(), "read ArgoCD application") {
		t.Fatalf("error = %v", err)
	}
}

func TestAppStatusMissingApplication(t *testing.T) {
	runner := &opexec.FakeRunner{}
	sync, health, err := appStatus(context.Background(), runner, "observability-loki", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if sync != "Unknown" || health != "Unknown" {
		t.Fatalf("status = %s/%s, want Unknown/Unknown", sync, health)
	}
}

func TestWaitForRequiredApplicationsReturnsWhenAppsExist(t *testing.T) {
	runner := &opexec.FakeRunner{Outputs: healthyAppOutputs()}
	err := waitForRequiredApplications(context.Background(), runner, io.Discard, io.Discard, time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
}

func TestWaitForRequiredApplicationsNudgesRootWhenMissingListStagnates(t *testing.T) {
	oldPollInterval := pollInterval
	oldRootSyncCooldown := rootSyncCooldown
	pollInterval = 5 * time.Millisecond
	rootSyncCooldown = 0
	t.Cleanup(func() {
		pollInterval = oldPollInterval
		rootSyncCooldown = oldRootSyncCooldown
	})

	outputs := map[string]opexec.OutputResult{
		appStatusKey(rootApplication): {Data: []byte("Synced Progressing")},
		appNameKey(rootApplication):   {Data: []byte("application.argoproj.io/" + rootApplication + "\n")},
	}
	runner := &opexec.FakeRunner{Outputs: outputs}
	var stdout strings.Builder
	err := waitForRequiredApplications(context.Background(), runner, &stdout, io.Discard, time.Now().Add(20*time.Millisecond))
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error = %v", err)
	}
	if !strings.Contains(stdout.String(), "child Applications unchanged; re-syncing sandtrap-root.") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	rootSyncPatches := 0
	for _, cmd := range runner.Commands {
		if cmd.Name != "kubectl" || !slicesContains(cmd.Args, rootApplication) {
			continue
		}
		for _, arg := range cmd.Args {
			if strings.Contains(arg, `"sync"`) {
				rootSyncPatches++
				break
			}
		}
	}
	if rootSyncPatches == 0 {
		t.Fatalf("commands = %#v", runner.Commands)
	}
}

func TestWaitForRequiredApplicationsWaitsWhenRootStatusNotReady(t *testing.T) {
	oldPollInterval := pollInterval
	pollInterval = 5 * time.Millisecond
	t.Cleanup(func() { pollInterval = oldPollInterval })

	outputs := map[string]opexec.OutputResult{
		appNameKey(rootApplication): {Data: []byte("application.argoproj.io/" + rootApplication + "\n")},
	}
	runner := &opexec.FakeRunner{Outputs: outputs}
	var stdout strings.Builder
	err := waitForRequiredApplications(context.Background(), runner, &stdout, io.Discard, time.Now().Add(20*time.Millisecond))
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error = %v", err)
	}
	if !strings.Contains(stdout.String(), "sandtrap-root status not ready yet; waiting.") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if strings.Contains(stdout.String(), "re-syncing sandtrap-root.") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	for _, cmd := range runner.Commands {
		if cmd.Name == "kubectl" && slicesContains(cmd.Args, "patch") && slicesContains(cmd.Args, rootApplication) {
			t.Fatalf("unexpected root patch during wait; commands = %#v", runner.Commands)
		}
	}
}

func readyResource(kind, name string) applicationResource {
	r := applicationResource{Kind: kind, Name: name, Namespace: "sandtrap-system", Status: "Synced"}
	r.Health.Status = "Healthy"
	return r
}

func countDeletes(cmds []opexec.Recorded) int {
	n := 0
	for _, cmd := range cmds {
		if cmd.Name == "kubectl" && slicesContains(cmd.Args, "delete") {
			n++
		}
	}
	return n
}

// The old collector objects must survive while the replacement Deployment is
// still rolling out, because both share selector labels.
func TestWaitForAppsDoesNotPruneWhileReplacementProgressing(t *testing.T) {
	app := "observability-otel-collector"
	newDep := applicationResource{Kind: "Deployment", Name: "otel-collector", Namespace: "sandtrap-system", Status: "OutOfSync"}
	newDep.Health.Status = "Progressing"
	resources := []applicationResource{
		newDep,
		{Kind: "Service", Name: "otel-collector-opentelemetry-collector", Namespace: "sandtrap-system", RequiresPruning: true},
		{Kind: "Deployment", Name: "otel-collector-opentelemetry-collector", Namespace: "sandtrap-system", RequiresPruning: true},
		{Kind: "ConfigMap", Name: "otel-collector-opentelemetry-collector", Namespace: "sandtrap-system", RequiresPruning: true},
		{Kind: "ClusterRole", Name: "otel-collector-opentelemetry-collector", RequiresPruning: true},
	}
	outputs := healthyAppOutputs()
	outputs[appStatusKey(app)] = opexec.OutputResult{Data: []byte("OutOfSync Progressing")}
	outputs["kubectl -n argocd get application "+app+" -o json"] = opexec.OutputResult{Data: applicationJSON(t, resources)}
	runner := &opexec.FakeRunner{Outputs: outputs}
	err := WaitForApps(context.Background(), ApplyRootOptions{
		Runner: runner, Root: t.TempDir(), Timeout: 50 * time.Millisecond,
		Stdout: io.Discard, Stderr: io.Discard,
	})
	if err == nil {
		t.Fatal("expected a timeout while the app stays OutOfSync/Progressing")
	}
	if n := countDeletes(runner.Commands); n != 0 {
		t.Fatalf("issued %d deletes while the app is OutOfSync/Progressing; commands = %#v", n, runner.Commands)
	}
}

func TestPruneApplicationExtrasDeletesOnceReplacementReady(t *testing.T) {
	runner := &opexec.FakeRunner{Outputs: map[string]opexec.OutputResult{
		"kubectl -n argocd get application observability-otel-collector -o json": {Data: applicationJSON(t, []applicationResource{
			readyResource("Deployment", "otel-collector"),
			{Kind: "Service", Name: "otel-collector-opentelemetry-collector", Namespace: "sandtrap-system", RequiresPruning: true},
		})},
	}}
	removed, err := pruneApplicationExtras(context.Background(), runner, t.TempDir(), "observability-otel-collector", io.Discard, io.Discard)
	if err != nil || removed != 1 || countDeletes(runner.Commands) != 1 {
		t.Fatalf("removed=%d err=%v commands=%#v", removed, err, runner.Commands)
	}
}

func TestPruneApplicationExtrasDeletesRequiresPruningResources(t *testing.T) {
	runner := &opexec.FakeRunner{
		Outputs: map[string]opexec.OutputResult{
			"kubectl -n argocd get application observability-prometheus -o json": {
				Data: applicationJSON(t, []applicationResource{
					{Kind: "Service", Name: "prometheus-prometheus-node-exporter", Namespace: "sandtrap-system", RequiresPruning: true},
					{Kind: "DaemonSet", Name: "prometheus-prometheus-node-exporter", Namespace: "sandtrap-system", RequiresPruning: true},
					readyResource("Deployment", "prometheus-server"),
				}),
			},
		},
	}
	var stdout strings.Builder
	removed, err := pruneApplicationExtras(context.Background(), runner, t.TempDir(), "observability-prometheus", &stdout, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Fatalf("removed = %d, want 2", removed)
	}
	deletes := 0
	for _, cmd := range runner.Commands {
		if cmd.Name == "kubectl" && len(cmd.Args) >= 3 && cmd.Args[2] == "delete" {
			deletes++
		}
	}
	if deletes != 2 {
		t.Fatalf("deletes = %d, want 2; commands = %#v", deletes, runner.Commands)
	}
}

func TestWaitForAppsReconcilesOutOfSyncObservabilityApp(t *testing.T) {
	promStatusKey := appStatusKey("observability-prometheus")
	outputs := healthyAppOutputs()
	outputs[promStatusKey] = opexec.OutputResult{Data: []byte("OutOfSync Healthy")}
	runner := &statusTransitionRunner{
		FakeRunner: opexec.FakeRunner{Outputs: outputs},
		afterReconcile: map[string]opexec.OutputResult{
			promStatusKey: {Data: []byte("Synced Healthy")},
		},
	}
	err := WaitForApps(context.Background(), ApplyRootOptions{
		Runner: runner, Root: t.TempDir(), Timeout: 10 * time.Second,
		Stdout: io.Discard, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	syncPatches := 0
	for _, cmd := range runner.Commands {
		if cmd.Name != "kubectl" || len(cmd.Args) < 5 || cmd.Args[2] != "patch" || cmd.Args[4] != "observability-prometheus" {
			continue
		}
		syncPatches++
	}
	if syncPatches != 1 {
		t.Fatalf("syncPatches = %d, want 1; commands = %#v", syncPatches, runner.Commands)
	}
}

type statusTransitionRunner struct {
	opexec.FakeRunner
	afterReconcile map[string]opexec.OutputResult
	reconciled     bool
}

func (r *statusTransitionRunner) Run(ctx context.Context, spec opexec.Spec) error {
	if !r.reconciled && spec.Name == "kubectl" && len(spec.Args) >= 7 && spec.Args[2] == "patch" && spec.Args[3] == "application" {
		for _, arg := range spec.Args {
			if strings.Contains(arg, `"sync"`) {
				r.reconciled = true
				for key, value := range r.afterReconcile {
					r.Outputs[key] = value
				}
				break
			}
		}
	}
	return r.FakeRunner.Run(ctx, spec)
}

func TestEveryRequiredAppHasAnApplicationManifest(t *testing.T) {
	for _, app := range requiredApps {
		path := filepath.Join("..", "..", "..", "deploy", "argocd", "apps", app+".yaml")
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s: %v", app, err)
		}
	}
}
