// Package argocd implements maintainer helpers for the control-plane GitOps layer.
package argocd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sandtrap/platform/internal/ops/ghcr"
	"github.com/sandtrap/platform/internal/ops/opexec"
)

const (
	namespace       = "argocd"
	rootApplication = "sandtrap-root"
	rootManifest    = "deploy/argocd/root-application.yaml"
	defaultTimeout  = 10 * time.Minute
)

var pollInterval = 5 * time.Second

var rootSyncCooldown = 30 * time.Second

var requiredApps = []string{
	"observability-loki",
	"observability-tempo",
	"observability-prometheus",
	"observability-otel-collector",
	"observability-otel-log-gateway",
	"sandtrap-controller",
	"postgres-backup",
}

var observabilityApps = []string{
	"observability-loki",
	"observability-tempo",
	"observability-prometheus",
	"observability-otel-collector",
	"observability-otel-log-gateway",
}

type applicationResource struct {
	Kind            string `json:"kind"`
	Name            string `json:"name"`
	Namespace       string `json:"namespace"`
	RequiresPruning bool   `json:"requiresPruning"`
	Hook            bool   `json:"hook"`
	Status          string `json:"status"`
	Health          struct {
		Status string `json:"status"`
	} `json:"health"`
}

type applicationStatus struct {
	Status struct {
		Resources []applicationResource `json:"resources"`
	} `json:"status"`
}

// ApplyRootOptions configures ApplyRoot and WaitForApps.
type ApplyRootOptions struct {
	Runner    opexec.Runner
	Root      string
	Timeout   time.Duration
	Token     string
	TokenFile string
	// TokenResolve overrides how the GHCR token lookup reads the environment
	// and the home directory. Tests set it so they do not depend on the
	// machine's credentials; leave it zero in production.
	TokenResolve ghcr.TokenResolveOptions
	Stdout       io.Writer
	Stderr       io.Writer
}

// ApplyRoot applies the app-of-apps root Application manifest.
func ApplyRoot(ctx context.Context, opts ApplyRootOptions) error {
	runner, root, stdout, stderr, timeout, err := normalize(opts)
	if err != nil {
		return err
	}
	if err := opexec.RequireCommand(runner, "kubectl"); err != nil {
		return err
	}
	if err := waitForServer(ctx, runner, root, timeout, stderr); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "Ensuring ArgoCD repository credentials.")
	if err := EnsureRepositorySecret(ctx, opts); err != nil {
		return err
	}
	manifest := filepath.Join(root, rootManifest)
	fmt.Fprintln(stdout, "Applying ArgoCD root Application.")
	if err := runner.Run(ctx, opexec.Spec{
		Name: "kubectl", Args: []string{"apply", "-f", manifest}, Dir: root,
		Stdout: stdout, Stderr: stderr,
	}); err != nil {
		return fmt.Errorf("apply ArgoCD root Application: %w", err)
	}
	deadline := time.Now().Add(timeout)
	if err := waitForRootApplication(ctx, runner, stdout, stderr, deadline); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "Syncing ArgoCD root Application to create child Applications.")
	if err := syncRootApplication(ctx, runner, stdout, stderr); err != nil {
		return err
	}
	if err := waitForRequiredApplications(ctx, runner, stdout, stderr, deadline); err != nil {
		return err
	}
	if err := reconcileObservabilityDrift(ctx, runner, root, stdout, stderr); err != nil {
		return err
	}
	return waitForAppsUntil(ctx, runner, root, stdout, stderr, deadline)
}

func waitForAppsUntil(ctx context.Context, runner opexec.Runner, root string, stdout, stderr io.Writer, deadline time.Time) error {
	fmt.Fprintln(stdout, "Waiting for ArgoCD Applications to become Synced and Healthy.")
	syncAttempted := make(map[string]bool)
	for time.Now().Before(deadline) {
		ready := true
		var pending []string
		for _, app := range requiredApps {
			syncStatus, healthStatus, statusErr := appStatus(ctx, runner, app, stderr)
			if statusErr != nil {
				return statusErr
			}
			if syncStatus != "Synced" || healthStatus != "Healthy" {
				ready = false
				pending = append(pending, fmt.Sprintf("%s=%s/%s", app, syncStatus, healthStatus))
				if isObservabilityApp(app) && syncStatus == "OutOfSync" {
					if err := reconcileObservabilityApp(ctx, runner, root, app, stdout, stderr, syncAttempted); err != nil {
						return err
					}
				}
			}
		}
		if ready {
			fmt.Fprintln(stdout, "All ArgoCD Applications are Synced and Healthy.")
			fmt.Fprintln(stdout, "ArgoCD control-plane applications are ready.")
			return nil
		}
		fmt.Fprintf(stdout, "  still waiting: %s\n", strings.Join(pending, ", "))
		if err := waitForNextPoll(ctx, deadline); err != nil {
			return err
		}
	}
	return fmt.Errorf("timed out waiting for ArgoCD Applications")
}

// WaitForApps blocks until required Applications report Synced and Healthy.
func WaitForApps(ctx context.Context, opts ApplyRootOptions) error {
	runner, root, stdout, stderr, timeout, err := normalize(opts)
	if err != nil {
		return err
	}
	return waitForAppsUntil(ctx, runner, root, stdout, stderr, time.Now().Add(timeout))
}

func waitForRequiredApplications(ctx context.Context, runner opexec.Runner, stdout, stderr io.Writer, deadline time.Time) error {
	fmt.Fprintln(stdout, "Waiting for ArgoCD child Applications to be created.")
	var previousMissing []string
	var lastRootSync time.Time
	for time.Now().Before(deadline) {
		missing := missingApplications(ctx, runner)
		if len(missing) == 0 {
			return nil
		}
		fmt.Fprintf(stdout, "  waiting for Applications: %s\n", strings.Join(missing, ", "))
		if slices.Equal(missing, previousMissing) {
			if err := maybeNudgeRootApplication(ctx, runner, stdout, stderr, &lastRootSync); err != nil {
				return err
			}
		}
		previousMissing = missing
		if err := waitForNextPoll(ctx, deadline); err != nil {
			return err
		}
	}
	syncStatus, healthStatus, populated, statusErr := appStatusDetailed(ctx, runner, rootApplication, stderr)
	if statusErr != nil {
		return fmt.Errorf("timed out waiting for ArgoCD child Applications to be created: %w", statusErr)
	}
	if !populated {
		syncStatus, healthStatus = "Unknown", "Unknown"
	}
	missing := missingApplications(ctx, runner)
	return fmt.Errorf(
		"timed out waiting for ArgoCD child Applications to be created; sandtrap-root=%s/%s, still missing: %s",
		syncStatus, healthStatus, strings.Join(missing, ", "),
	)
}

func waitForRootApplication(ctx context.Context, runner opexec.Runner, stdout, stderr io.Writer, deadline time.Time) error {
	fmt.Fprintln(stdout, "Waiting for sandtrap-root Application to be created.")
	for time.Now().Before(deadline) {
		if applicationExists(ctx, runner, rootApplication) {
			return nil
		}
		if err := waitForNextPoll(ctx, deadline); err != nil {
			return err
		}
	}
	return fmt.Errorf("timed out waiting for sandtrap-root Application to be created")
}

func syncRootApplication(ctx context.Context, runner opexec.Runner, stdout, stderr io.Writer) error {
	if err := hardRefreshApplication(ctx, runner, rootApplication, stderr); err != nil {
		return fmt.Errorf("refresh ArgoCD root Application: %w", err)
	}
	if err := triggerApplicationSync(ctx, runner, rootApplication, stderr); err != nil {
		return fmt.Errorf("sync ArgoCD root Application: %w", err)
	}
	return logRootApplicationStatus(ctx, runner, stdout, stderr)
}

func maybeNudgeRootApplication(
	ctx context.Context,
	runner opexec.Runner,
	stdout, stderr io.Writer,
	lastRootSync *time.Time,
) error {
	if !applicationExists(ctx, runner, rootApplication) {
		fmt.Fprintln(stdout, "  sandtrap-root not created yet; waiting.")
		return nil
	}
	syncStatus, healthStatus, populated, err := appStatusDetailed(ctx, runner, rootApplication, stderr)
	if err != nil {
		return err
	}
	if !populated {
		fmt.Fprintln(stdout, "  sandtrap-root status not ready yet; waiting.")
		return nil
	}
	if !lastRootSync.IsZero() && time.Since(*lastRootSync) < rootSyncCooldown {
		fmt.Fprintf(stdout, "  sandtrap-root status: %s/%s; waiting before re-sync.\n", syncStatus, healthStatus)
		return nil
	}
	fmt.Fprintln(stdout, "  child Applications unchanged; re-syncing sandtrap-root.")
	if err := syncRootApplication(ctx, runner, stdout, stderr); err != nil {
		return err
	}
	now := time.Now()
	*lastRootSync = now
	return nil
}

func logRootApplicationStatus(ctx context.Context, runner opexec.Runner, stdout, stderr io.Writer) error {
	syncStatus, healthStatus, populated, err := appStatusDetailed(ctx, runner, rootApplication, stderr)
	if err != nil {
		return err
	}
	if !populated {
		fmt.Fprintln(stdout, "  sandtrap-root status: not ready yet")
		return nil
	}
	fmt.Fprintf(stdout, "  sandtrap-root status: %s/%s\n", syncStatus, healthStatus)
	return nil
}

func missingApplications(ctx context.Context, runner opexec.Runner) []string {
	var missing []string
	for _, app := range requiredApps {
		if !applicationExists(ctx, runner, app) {
			missing = append(missing, app)
		}
	}
	return missing
}

func applicationExists(ctx context.Context, runner opexec.Runner, name string) bool {
	out, err := runner.Output(ctx, "kubectl", []string{
		"-n", namespace, "get", "application", name, "-o", "name", "--ignore-not-found",
	})
	return err == nil && strings.TrimSpace(string(out)) != ""
}

// SyncApplication triggers a hard refresh on one Application and waits for health.
func SyncApplication(ctx context.Context, opts ApplyRootOptions, name string) error {
	runner, _, _, stderr, timeout, err := normalize(opts)
	if err != nil {
		return err
	}
	if err := hardRefreshApplication(ctx, runner, name, stderr); err != nil {
		return fmt.Errorf("refresh ArgoCD application %s: %w", name, err)
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		syncStatus, healthStatus, statusErr := appStatus(ctx, runner, name, stderr)
		if statusErr != nil {
			return statusErr
		}
		if syncStatus == "Synced" && healthStatus == "Healthy" {
			return nil
		}
		if err := waitForNextPoll(ctx, deadline); err != nil {
			return err
		}
	}
	return fmt.Errorf("timed out waiting for ArgoCD application %s", name)
}

func waitForNextPoll(ctx context.Context, deadline time.Time) error {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return nil
	}
	sleep := pollInterval
	if remaining < sleep {
		sleep = remaining
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(sleep):
		return nil
	}
}

func reconcileObservabilityDrift(ctx context.Context, runner opexec.Runner, root string, stdout, stderr io.Writer) error {
	fmt.Fprintln(stdout, "Reconciling observability drift left by chart upgrades and disabled subcharts.")
	syncAttempted := make(map[string]bool)
	for _, app := range observabilityApps {
		if err := hardRefreshApplication(ctx, runner, app, stderr); err != nil {
			return fmt.Errorf("refresh ArgoCD application %s: %w", app, err)
		}
	}
	for _, app := range observabilityApps {
		if err := reconcileObservabilityApp(ctx, runner, root, app, stdout, stderr, syncAttempted); err != nil {
			return err
		}
	}
	return nil
}

func reconcileObservabilityApp(
	ctx context.Context,
	runner opexec.Runner,
	root, app string,
	stdout, stderr io.Writer,
	syncAttempted map[string]bool,
) error {
	removed, err := pruneApplicationExtras(ctx, runner, root, app, stdout, stderr)
	if err != nil {
		return err
	}
	if removed > 0 {
		if err := hardRefreshApplication(ctx, runner, app, stderr); err != nil {
			return fmt.Errorf("refresh ArgoCD application %s: %w", app, err)
		}
	}
	if syncAttempted[app] {
		return nil
	}
	syncAttempted[app] = true
	if err := triggerApplicationSync(ctx, runner, app, stderr); err != nil {
		return fmt.Errorf("sync ArgoCD application %s: %w", app, err)
	}
	return nil
}

func pruneApplicationExtras(
	ctx context.Context,
	runner opexec.Runner,
	root, app string,
	stdout, stderr io.Writer,
) (int, error) {
	resources, err := applicationResources(ctx, runner, app)
	if err != nil {
		return 0, err
	}
	// Orphans can still serve traffic or share selectors with their
	// replacements, so delete them only once every resource the Application
	// still wants exists, is Synced and is Healthy. A requiresPruning resource
	// keeps the Application OutOfSync, so gating on the Application's own
	// Synced status would never open; gate on the remaining resources instead.
	if pending := resourcesNotReady(resources); len(pending) > 0 {
		if hasPruneCandidates(resources) {
			fmt.Fprintf(stdout, "Deferring prune for %s until its resources are Synced and Healthy: %s.\n", app, strings.Join(pending, ", "))
		}
		return 0, nil
	}
	removed := 0
	for _, resource := range resources {
		if resource.Hook || !resource.RequiresPruning {
			continue
		}
		if err := deleteApplicationResource(ctx, runner, root, resource, stdout, stderr); err != nil {
			return removed, fmt.Errorf("delete extra %s %s for %s: %w", resource.Kind, resource.Name, app, err)
		}
		removed++
	}
	if removed > 0 {
		fmt.Fprintf(stdout, "Removed %d orphaned resources reported by ArgoCD for %s.\n", removed, app)
	}
	return removed, nil
}

// resourcesNotReady lists the desired (not pruned, not hook) resources that are
// not yet Synced, or that report a health other than Healthy. A resource with
// no health status, such as a ConfigMap, only has to be Synced.
func resourcesNotReady(resources []applicationResource) []string {
	var pending []string
	for _, r := range resources {
		if r.Hook || r.RequiresPruning {
			continue
		}
		if r.Status != "Synced" || (r.Health.Status != "" && r.Health.Status != "Healthy") {
			pending = append(pending, fmt.Sprintf("%s/%s=%s/%s", r.Kind, r.Name, r.Status, r.Health.Status))
		}
	}
	return pending
}

func hasPruneCandidates(resources []applicationResource) bool {
	for _, r := range resources {
		if !r.Hook && r.RequiresPruning {
			return true
		}
	}
	return false
}

func applicationResources(ctx context.Context, runner opexec.Runner, app string) ([]applicationResource, error) {
	raw, err := runner.Output(ctx, "kubectl", []string{
		"-n", namespace, "get", "application", app, "-o", "json",
	})
	if err != nil {
		return nil, fmt.Errorf("read ArgoCD application %s resources: %w", app, err)
	}
	var status applicationStatus
	if err := json.Unmarshal(raw, &status); err != nil {
		return nil, fmt.Errorf("decode ArgoCD application %s status: %w", app, err)
	}
	return status.Status.Resources, nil
}

func deleteApplicationResource(
	ctx context.Context,
	runner opexec.Runner,
	root string,
	resource applicationResource,
	stdout, stderr io.Writer,
) error {
	args := []string{"delete", strings.ToLower(resource.Kind), resource.Name, "--ignore-not-found"}
	if resource.Namespace != "" {
		args = append([]string{"-n", resource.Namespace}, args...)
	}
	return runner.Run(ctx, opexec.Spec{
		Name: "kubectl", Args: args, Dir: root, Stdout: stdout, Stderr: stderr,
	})
}

func triggerApplicationSync(ctx context.Context, runner opexec.Runner, name string, stderr io.Writer) error {
	patch := `{"operation":{"initiatedBy":{"username":"sandtrap-ops"},"sync":{}}}`
	return runner.Run(ctx, opexec.Spec{
		Name: "kubectl",
		Args: []string{
			"-n", namespace, "patch", "application", name,
			"--type", "merge", "-p", patch,
		},
		Stderr: stderr,
	})
}

func hardRefreshApplication(ctx context.Context, runner opexec.Runner, name string, stderr io.Writer) error {
	patch := `{"metadata":{"annotations":{"argocd.argoproj.io/refresh":"hard"}}}`
	return runner.Run(ctx, opexec.Spec{
		Name: "kubectl",
		Args: []string{
			"-n", namespace, "patch", "application", name,
			"--type", "merge", "-p", patch,
		},
		Stderr: stderr,
	})
}

func waitForServer(ctx context.Context, runner opexec.Runner, root string, timeout time.Duration, stderr io.Writer) error {
	return runner.Run(ctx, opexec.Spec{
		Name: "kubectl",
		Args: []string{
			"-n", namespace, "wait", "--for=condition=Available",
			"deployment/argocd-server", "--timeout=" + timeout.String(),
		},
		Dir: root, Stderr: stderr,
	})
}

func appStatus(ctx context.Context, runner opexec.Runner, name string, stderr io.Writer) (string, string, error) {
	syncStatus, healthStatus, _, err := appStatusDetailed(ctx, runner, name, stderr)
	if err != nil {
		return "", "", err
	}
	return syncStatus, healthStatus, nil
}

func appStatusDetailed(ctx context.Context, runner opexec.Runner, name string, stderr io.Writer) (string, string, bool, error) {
	var stdout strings.Builder
	err := runner.Run(ctx, opexec.Spec{
		Name: "kubectl",
		Args: []string{
			"-n", namespace, "get", "application", name,
			"--ignore-not-found",
			"-o", "jsonpath={.status.sync.status} {.status.health.status}",
		},
		Stdout: &stdout, Stderr: stderr,
	})
	if err != nil {
		return "", "", false, fmt.Errorf("read ArgoCD application %s status: %w", name, err)
	}
	fields := strings.Fields(stdout.String())
	if len(fields) < 2 {
		return "Unknown", "Unknown", false, nil
	}
	return fields[0], fields[1], true, nil
}

func isObservabilityApp(name string) bool {
	for _, app := range observabilityApps {
		if app == name {
			return true
		}
	}
	return false
}

func normalize(opts ApplyRootOptions) (opexec.Runner, string, io.Writer, io.Writer, time.Duration, error) {
	runner := opts.Runner
	if runner == nil {
		runner = opexec.RealRunner{}
	}
	if opts.Root == "" {
		return nil, "", nil, nil, 0, fmt.Errorf("repository root is required")
	}
	stdout := opts.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}
	return runner, opts.Root, stdout, stderr, timeout, nil
}
