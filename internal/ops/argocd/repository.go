package argocd

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/sandtrap/platform/internal/ops/ghcr"
	"github.com/sandtrap/platform/internal/ops/opexec"
)

const (
	repositorySecretName = "sandtrap-repository"
	repositoryURL        = "https://github.com/Sandtrapio/sandtrap.git"
	repositoryUsername   = "x-access-token"
)

// EnsureRepositorySecret creates or updates the Argo CD git repository credential secret.
func EnsureRepositorySecret(ctx context.Context, opts ApplyRootOptions) error {
	runner, _, stdout, stderr, _, err := normalize(opts)
	if err != nil {
		return err
	}
	if err := opexec.RequireCommand(runner, "kubectl"); err != nil {
		return err
	}
	token, err := resolveRepositoryToken(ctx, runner, opts)
	if err != nil {
		return err
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}

	manifest := fmt.Sprintf(`apiVersion: v1
kind: Secret
metadata:
  name: %s
  namespace: %s
  labels:
    argocd.argoproj.io/secret-type: repository
stringData:
  type: git
  url: %s
  username: %s
  password: %s
`, repositorySecretName, namespace, repositoryURL, repositoryUsername, token)

	if err := runner.Run(ctx, opexec.Spec{
		Name: "kubectl", Args: []string{"apply", "-f", "-"},
		Stdin: bytes.NewReader([]byte(manifest)), Stdout: stdout, Stderr: stderr,
	}); err != nil {
		return fmt.Errorf("apply ArgoCD repository secret: %w", err)
	}
	fmt.Fprintf(stdout, "Ensured ArgoCD repository secret %s.\n", repositorySecretName)
	return nil
}

func resolveRepositoryToken(ctx context.Context, runner opexec.Runner, opts ApplyRootOptions) (string, error) {
	if token := strings.TrimSpace(opts.Token); token != "" {
		return token, nil
	}
	if token, err := ghAuthToken(ctx, runner); err == nil && token != "" {
		return token, nil
	}
	resolve := opts.TokenResolve
	resolve.TokenFile = opts.TokenFile
	token, err := ghcr.ResolveToken(resolve)
	if err != nil {
		return "", fmt.Errorf("GitHub token is required for Argo CD repository access: run gh auth login, set GITHUB_TOKEN, or pass --ghcr-token-file")
	}
	return token, nil
}

func ghAuthToken(ctx context.Context, runner opexec.Runner) (string, error) {
	if err := opexec.RequireCommand(runner, "gh"); err != nil {
		return "", err
	}
	out, err := runner.Output(ctx, "gh", []string{"auth", "token"})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
