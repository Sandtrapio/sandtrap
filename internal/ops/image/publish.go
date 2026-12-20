package image

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/sandtrap/platform/internal/ops/argocd"
	"github.com/sandtrap/platform/internal/ops/ghcr"
	"github.com/sandtrap/platform/internal/ops/opexec"
	"github.com/sandtrap/platform/internal/ops/validate"
)

// PublishOptions configures Publish.
type PublishOptions struct {
	Runner            opexec.Runner
	Root              string
	Repository        string
	Tag               string
	Namespace         string
	Timeout           string
	SkipBuild         bool
	SkipPush          bool
	SkipBump          bool
	SkipSync          bool
	RegistryToken     string
	RegistryTokenFile string
	RegistryUsername  string
	DockerDesktopPath string
	// DockerConfigDir overrides the temp directory used for an isolated Docker
	// config during build/login/push. Tests may set this to a fixed path.
	DockerConfigDir string
	Stdout          io.Writer
	Stderr          io.Writer
}

// Publish builds the controller image, pushes it to GHCR, updates Helm values, and syncs ArgoCD.
func Publish(ctx context.Context, opts PublishOptions) error {
	runner := opts.Runner
	if runner == nil {
		runner = opexec.RealRunner{}
	}
	repository := opts.Repository
	if repository == "" {
		repository = DefaultRepository
	}
	tag := opts.Tag
	if tag == "" {
		tag = DefaultTag
	}
	image := repository + ":" + tag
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

	desktopPath := opts.DockerDesktopPath
	if desktopPath == "" {
		desktopPath = defaultDesktopDocker
	}
	docker, err := SelectDocker(ctx, runner, desktopPath)
	if err != nil {
		return err
	}
	if err := opexec.RequireCommand(runner, "kubectl"); err != nil {
		return err
	}

	dockerConfigDir, cleanupDockerConfig, err := prepareIsolatedDockerConfig(opts.DockerConfigDir)
	if err != nil {
		return err
	}
	defer cleanupDockerConfig()
	dockerEnv := opexec.EnvironWith(map[string]string{"DOCKER_CONFIG": dockerConfigDir})

	if !opts.SkipBuild {
		fmt.Fprintf(stdout, "Building %s.\n", image)
		if err := runner.Run(ctx, opexec.Spec{
			Name: docker, Args: []string{"build", "--build-arg", "VERSION=" + tag, "-t", image, "."}, Dir: root,
			Stdout: stdout, Stderr: stderr, Env: dockerEnv,
		}); err != nil {
			return fmt.Errorf("build controller image: %w", err)
		}
	}
	if err := runner.Run(ctx, opexec.Spec{
		Name: docker, Args: []string{"image", "inspect", image}, Dir: root,
		Stdout: io.Discard, Stderr: io.Discard, Env: dockerEnv,
	}); err != nil {
		return fmt.Errorf("local image %s was not found; build it first or omit --skip-build: %w", image, err)
	}

	if !opts.SkipPush {
		token, err := ghcr.ResolveToken(ghcr.TokenResolveOptions{
			Token: opts.RegistryToken, TokenFile: opts.RegistryTokenFile,
		})
		if err != nil {
			return err
		}
		username := opts.RegistryUsername
		if username == "" {
			username = os.Getenv("GITHUB_USER")
		}
		if username == "" {
			username = os.Getenv("GITHUB_ACTOR")
		}
		if username == "" {
			username = "stbulmer"
		}
		if err := dockerLogin(ctx, runner, docker, username, token, stderr, dockerEnv); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Pushing %s.\n", image)
		if err := runner.Run(ctx, opexec.Spec{
			Name: docker, Args: []string{"push", image}, Dir: root,
			Stdout: stdout, Stderr: stderr, Env: dockerEnv,
		}); err != nil {
			return fmt.Errorf("push controller image: %w", err)
		}
	}

	if !opts.SkipBump {
		if err := bumpValuesTag(filepath.Join(root, valuesPath), tag); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Updated %s to image tag %s.\n", valuesPath, tag)
	}

	if opts.SkipSync {
		fmt.Fprintf(stdout, "Controller image %s is published.\n", image)
		return nil
	}

	fmt.Fprintln(stdout, "Refreshing ArgoCD application sandtrap-controller.")
	if err := argocd.SyncApplication(ctx, argocd.ApplyRootOptions{
		Runner: runner, Root: root, Stdout: stdout, Stderr: stderr,
	}, "sandtrap-controller"); err != nil {
		return fmt.Errorf("sync controller through ArgoCD: %w", err)
	}
	fmt.Fprintf(stdout, "\nController image %s is published and synced.\n", image)
	fmt.Fprintln(stdout, "Confirm backup freshness with:")
	fmt.Fprintf(stdout, "  kubectl -n %s port-forward deployment/sandtrap-controller 8080:8080\n", namespace)
	fmt.Fprintln(stdout, "  go run ./cmd/sandtrap platform status")
	return nil
}

func dockerLogin(ctx context.Context, runner opexec.Runner, docker, username, token string, stderr io.Writer, env []string) error {
	if err := runner.Run(ctx, opexec.Spec{
		Name: docker, Args: []string{"login", "ghcr.io", "-u", username, "--password-stdin"},
		Stdin: strings.NewReader(token), Stderr: stderr, Env: env,
	}); err != nil {
		return fmt.Errorf("docker login ghcr.io: %w", err)
	}
	return nil
}

func bumpValuesTag(path, tag string) error {
	content, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read Helm values: %w", err)
	}
	lines := strings.Split(string(content), "\n")
	updated := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "tag:") {
			indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			lines[i] = indent + "tag: \"" + tag + "\""
			updated = true
			break
		}
	}
	if !updated {
		return fmt.Errorf("image tag not found in %s", path)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		return fmt.Errorf("write Helm values: %w", err)
	}
	return nil
}

// Import is deprecated. Use Publish instead.
func Import(ctx context.Context, opts ImportOptions) error {
	repository, tag, _ := strings.Cut(opts.Image, ":")
	if repository == "" {
		repository = DefaultRepository
	}
	if tag == "" {
		tag = DefaultTag
	}
	return Publish(ctx, PublishOptions{
		Runner: opts.Runner, Root: opts.Root, Repository: repository, Tag: tag,
		Namespace: opts.Namespace, Timeout: opts.Timeout, SkipBuild: opts.SkipBuild,
		SkipPush: opts.SkipDeploy, SkipBump: opts.SkipDeploy, SkipSync: opts.SkipDeploy,
		DockerDesktopPath: opts.DockerDesktopPath,
		Stdout:            opts.Stdout, Stderr: opts.Stderr,
	})
}
