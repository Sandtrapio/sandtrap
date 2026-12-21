package argocd

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/sandtrap/platform/internal/ops/ghcr"
	"github.com/sandtrap/platform/internal/ops/opexec"
)

func TestEnsureRepositorySecretRequiresRoot(t *testing.T) {
	err := EnsureRepositorySecret(context.Background(), ApplyRootOptions{Token: "token"})
	if err == nil || !strings.Contains(err.Error(), "repository root is required") {
		t.Fatalf("error = %v", err)
	}
}

func TestEnsureRepositorySecretRequiresKubectl(t *testing.T) {
	err := EnsureRepositorySecret(context.Background(), ApplyRootOptions{
		Runner: &opexec.FakeRunner{Look: map[string]string{"kubectl": ""}},
		Root:   t.TempDir(), Token: "token",
	})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestEnsureRepositorySecretApplyFailure(t *testing.T) {
	runner := &opexec.FakeRunner{
		RunResults: map[string]error{
			"kubectl apply -f -": errors.New("apply failed"),
		},
	}
	err := EnsureRepositorySecret(context.Background(), ApplyRootOptions{
		Runner: runner, Root: t.TempDir(), Token: "token", Stderr: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "apply ArgoCD repository secret") {
		t.Fatalf("error = %v", err)
	}
}

func TestEnsureRepositorySecretAppliesLabeledSecret(t *testing.T) {
	runner := &opexec.FakeRunner{StdinCapture: true}
	var stdout strings.Builder
	err := EnsureRepositorySecret(context.Background(), ApplyRootOptions{
		Runner: runner, Root: t.TempDir(), Token: "repo-token",
		Stdout: &stdout, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "Ensured ArgoCD repository secret sandtrap-repository.") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if len(runner.Commands) != 1 {
		t.Fatalf("commands = %#v", runner.Commands)
	}
	cmd := runner.Commands[0]
	if cmd.Name != "kubectl" || len(cmd.Args) < 2 || cmd.Args[0] != "apply" || cmd.Args[1] != "-f" {
		t.Fatalf("command = %#v", cmd)
	}
	manifest := cmd.Stdin
	for _, fragment := range []string{
		"name: sandtrap-repository",
		"namespace: argocd",
		"argocd.argoproj.io/secret-type: repository",
		"url: https://github.com/Sandtrapio/sandtrap.git",
		"username: x-access-token",
		"password: repo-token",
	} {
		if !strings.Contains(manifest, fragment) {
			t.Fatalf("manifest missing %q:\n%s", fragment, manifest)
		}
	}
}

func TestResolveRepositoryTokenPrefersExplicitToken(t *testing.T) {
	token, err := resolveRepositoryToken(context.Background(), &opexec.FakeRunner{}, ApplyRootOptions{Token: "explicit"})
	if err != nil {
		t.Fatal(err)
	}
	if token != "explicit" {
		t.Fatalf("token = %q", token)
	}
}

func TestResolveRepositoryTokenUsesGHAuthToken(t *testing.T) {
	runner := &opexec.FakeRunner{
		Outputs: map[string]opexec.OutputResult{
			"gh auth token": {Data: []byte("gh-token\n")},
		},
	}
	token, err := resolveRepositoryToken(context.Background(), runner, ApplyRootOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if token != "gh-token" {
		t.Fatalf("token = %q", token)
	}
}

// noMachineCredentials makes the token lookup see an empty environment and an
// empty home directory, whatever the machine running the test has.
func noMachineCredentials(t *testing.T) ghcr.TokenResolveOptions {
	t.Helper()
	home := t.TempDir()
	return ghcr.TokenResolveOptions{
		Getenv:  func(string) string { return "" },
		HomeDir: func() (string, error) { return home, nil },
	}
}

func TestResolveRepositoryTokenRequiresCredential(t *testing.T) {
	_, err := resolveRepositoryToken(context.Background(), &opexec.FakeRunner{}, ApplyRootOptions{TokenResolve: noMachineCredentials(t)})
	if err == nil || !strings.Contains(err.Error(), "GitHub token is required for Argo CD repository access") {
		t.Fatalf("error = %v", err)
	}
}

func TestResolveRepositoryTokenUsesTokenFile(t *testing.T) {
	path := writeTestTokenFile(t, "file-token")
	token, err := resolveRepositoryToken(context.Background(), &opexec.FakeRunner{}, ApplyRootOptions{
		TokenFile: path,
	})
	if err != nil {
		t.Fatal(err)
	}
	if token != "file-token" {
		t.Fatalf("token = %q", token)
	}
}

func writeTestTokenFile(t *testing.T, token string) string {
	t.Helper()
	path := t.TempDir() + "/ghcr.token"
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
