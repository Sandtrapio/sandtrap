// Package argocd implements maintainer helpers for the control-plane GitOps layer.
package argocd

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/sandtrap/platform/internal/ops/opexec"
)

const (
	namespace       = "argocd"
	platformNS      = "sandtrap-system"
	rootManifest    = "deploy/argocd/root-application.yaml"
	defaultTimeout  = 10 * time.Minute
	pollInterval    = 5 * time.Second
)

var requiredApps = []string{
	"observability-loki",
	"observability-tempo",
	"observability-prometheus",
	"observability-otel-collector",
	"sandtrap-controller",
	"postgres-backup",
}

// ApplyRootOptions configures ApplyRoot and WaitForApps.
type ApplyRootOptions struct {
	Runner  opexec.Runner
	Root    string
	Timeout time.Duration
	Stdout  io.Writer
	Stderr  io.Writer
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
	manifest := filepath.Join(root, rootManifest)
	fmt.Fprintln(stdout, "Applying ArgoCD root Application.")
	if err := runner.Run(ctx, opexec.Spec{
		Name: "kubectl", Args: []string{"apply", "-f", manifest}, Dir: root,
		Stdout: stdout, Stderr: stderr,
	}); err != nil {
		return fmt.Errorf("apply ArgoCD root Application: %w", err)
	}
	return WaitForApps(ctx, ApplyRootOptions{
		Runner: runner, Root: root, Timeout: timeout, Stdout: stdout, Stderr: stderr,
	})
}

// WaitForApps blocks until required Applications report Synced and Healthy.
func WaitForApps(ctx context.Context, opts ApplyRootOptions) error {
	runner, _, stdout, stderr, timeout, err := normalize(opts)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	fmt.Fprintln(stdout, "Waiting for ArgoCD Applications to become Synced and Healthy.")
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
			}
		}
		if ready {
			fmt.Fprintln(stdout, "All ArgoCD Applications are Synced and Healthy.")
			fmt.Fprintln(stdout, "ArgoCD control-plane applications are ready.")
			return nil
		}
		fmt.Fprintf(stdout, "  still waiting: %s\n", strings.Join(pending, ", "))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
	return fmt.Errorf("timed out waiting for ArgoCD Applications after %s", timeout)
}

// SyncApplication triggers a hard refresh on one Application and waits for health.
func SyncApplication(ctx context.Context, opts ApplyRootOptions, name string) error {
	runner, _, stdout, stderr, timeout, err := normalize(opts)
	if err != nil {
		return err
	}
	patch := fmt.Sprintf(
		`{"metadata":{"annotations":{"argocd.argoproj.io/refresh":"%s"}}}`,
		"hard",
	)
	if err := runner.Run(ctx, opexec.Spec{
		Name: "kubectl",
		Args: []string{
			"-n", namespace, "patch", "application", name,
			"--type", "merge", "-p", patch,
		},
		Stdout: stdout, Stderr: stderr,
	}); err != nil {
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
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
	return fmt.Errorf("timed out waiting for ArgoCD application %s", name)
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
	var stdout strings.Builder
	err := runner.Run(ctx, opexec.Spec{
		Name: "kubectl",
		Args: []string{
			"-n", namespace, "get", "application", name,
			"-o", "jsonpath={.status.sync.status} {.status.health.status}",
		},
		Stdout: &stdout, Stderr: stderr,
	})
	if err != nil {
		return "", "", fmt.Errorf("read ArgoCD application %s status: %w", name, err)
	}
	fields := strings.Fields(stdout.String())
	if len(fields) < 2 {
		return "Unknown", "Unknown", nil
	}
	return fields[0], fields[1], nil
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
