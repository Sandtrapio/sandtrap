// Package image implements the local controller image import workflow.
package image

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/sandtrap/platform/internal/ops/opexec"
	"github.com/sandtrap/platform/internal/ops/reporoot"
	"github.com/sandtrap/platform/internal/ops/validate"
)

const (
	defaultImage         = "sandtrap-controller:0.1.0"
	defaultNamespace     = "sandtrap-system"
	defaultTimeout       = "2m"
	defaultDesktopDocker = "/mnt/c/Program Files/Docker/Docker/resources/bin/docker.exe"
)

// ImportOptions configures Import.
type ImportOptions struct {
	Runner            opexec.Runner
	Root              string
	Image             string
	Namespace         string
	Timeout           string
	SkipBuild         bool
	SkipDeploy        bool
	EUID              int
	DockerDesktopPath string
	Stdout            io.Writer
	Stderr            io.Writer
}

// Import optionally builds a controller image, imports it into K3s, and rolls
// out the controller Deployment.
func Import(ctx context.Context, opts ImportOptions) error {
	runner := opts.Runner
	if runner == nil {
		runner = opexec.RealRunner{}
	}
	image := opts.Image
	if image == "" {
		image = defaultImage
	}
	namespace := opts.Namespace
	if namespace == "" {
		namespace = defaultNamespace
	}
	timeout := opts.Timeout
	if timeout == "" {
		timeout = defaultTimeout
	}
	if err := validate.Image(image); err != nil {
		return err
	}
	if err := validate.Namespace(namespace); err != nil {
		return err
	}
	if err := validate.Timeout(timeout); err != nil {
		return err
	}
	root, err := resolveRoot(opts.Root)
	if err != nil {
		return err
	}
	stdout := opts.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = io.Discard
	}

	privileged, err := opexec.PrivilegedPrefix(runner, opts.EUID)
	if err != nil {
		return err
	}
	if err := opexec.RequireCommand(runner, "k3s"); err != nil {
		return err
	}
	if err := opexec.RequireCommand(runner, "kubectl"); err != nil {
		return err
	}
	desktopPath := opts.DockerDesktopPath
	if desktopPath == "" {
		desktopPath = defaultDesktopDocker
	}
	docker, err := SelectDocker(ctx, runner, desktopPath)
	if err != nil {
		return err
	}

	if !opts.SkipBuild {
		fmt.Fprintf(stdout, "Building %s.\n", image)
		if err := runner.Run(ctx, opexec.Spec{
			Name: docker, Args: []string{"build", "-t", image, "."}, Dir: root,
			Stdout: stdout, Stderr: stderr,
		}); err != nil {
			return fmt.Errorf("build controller image: %w", err)
		}
	}
	if err := runner.Run(ctx, opexec.Spec{
		Name: docker, Args: []string{"image", "inspect", image}, Dir: root,
		Stdout: io.Discard, Stderr: io.Discard,
	}); err != nil {
		return fmt.Errorf("local image %s was not found; build it first or omit --skip-build: %w", image, err)
	}

	fmt.Fprintf(stdout, "Importing %s into local K3s containerd.\n", image)
	importName, importArgs := opexec.Prefixed(privileged, "k3s", "ctr", "images", "import", "-")
	if err := opexec.Pipe(ctx, runner,
		opexec.Spec{
			Name: docker, Args: []string{"save", image}, Dir: root, Stderr: stderr,
		},
		opexec.Spec{
			Name: importName, Args: importArgs, Dir: root, Stdout: stdout, Stderr: stderr,
		},
	); err != nil {
		return fmt.Errorf("import controller image into K3s: %w", err)
	}

	if opts.SkipDeploy {
		fmt.Fprintln(stdout, "Image imported. Skipped controller deploy (--skip-deploy).")
		return nil
	}
	fmt.Fprintln(stdout, "Applying controller manifests and restarting the Deployment.")
	commands := [][]string{
		{"apply", "-k", "deploy/controller"},
		{"-n", namespace, "rollout", "restart", "deployment/sandtrap-controller"},
		{"-n", namespace, "rollout", "status", "deployment/sandtrap-controller", "--timeout=" + timeout},
	}
	for _, args := range commands {
		if err := runner.Run(ctx, opexec.Spec{
			Name: "kubectl", Args: args, Dir: root, Stdout: stdout, Stderr: stderr,
		}); err != nil {
			return fmt.Errorf("kubectl %s: %w", args[0], err)
		}
	}
	fmt.Fprintf(stdout, "\nController image %s is imported and rolled out.\n", image)
	fmt.Fprintln(stdout, "Confirm backup freshness with:")
	fmt.Fprintf(stdout, "  kubectl -n %s port-forward deployment/sandtrap-controller 8080:8080\n", namespace)
	fmt.Fprintln(stdout, "  go run ./cmd/sandtrap platform status")
	fmt.Fprintln(stdout, "Expect kubernetes.postgresql_backup healthy after a successful labeled backup Job.")
	return nil
}

func resolveRoot(root string) (string, error) {
	if root == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		root, err = reporoot.Find(wd)
		if err != nil {
			return "", err
		}
	}
	return filepath.Abs(root)
}

// SelectDocker returns a reachable native Docker CLI or Docker Desktop CLI.
func SelectDocker(ctx context.Context, runner opexec.Runner, desktopPath string) (string, error) {
	if _, err := runner.LookPath("docker"); err == nil {
		if err := runner.Run(ctx, opexec.Spec{
			Name: "docker", Args: []string{"info"}, Stdout: io.Discard, Stderr: io.Discard,
		}); err == nil {
			return "docker", nil
		}
	}
	if _, err := runner.LookPath(desktopPath); err == nil {
		if err := runner.Run(ctx, opexec.Spec{
			Name: desktopPath, Args: []string{"info"}, Stdout: io.Discard, Stderr: io.Discard,
		}); err == nil {
			return desktopPath, nil
		}
	}
	return "", fmt.Errorf("Docker is installed, but no Docker daemon is reachable; start the native Docker service or Docker Desktop, then retry")
}
