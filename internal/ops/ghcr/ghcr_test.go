package ghcr

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/sandtrap/platform/internal/ops/opexec"
)

func TestEnsurePullSecretRequiresToken(t *testing.T) {
	isolateGHCRTokenSources(t)
	err := EnsurePullSecret(context.Background(), EnsurePullSecretOptions{
		Runner: &opexec.FakeRunner{},
	})
	if err == nil || !strings.Contains(err.Error(), "GHCR token is required") {
		t.Fatalf("error = %v", err)
	}
}

func TestEnsurePullSecretRequiresKubectl(t *testing.T) {
	err := EnsurePullSecret(context.Background(), EnsurePullSecretOptions{
		Runner: &opexec.FakeRunner{Look: map[string]string{"kubectl": ""}},
		Token:  "secret",
	})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestEnsurePullSecretAppliesManifest(t *testing.T) {
	runner := &opexec.FakeRunner{StdinCapture: true}
	var stdout strings.Builder
	err := EnsurePullSecret(context.Background(), EnsurePullSecretOptions{
		Runner: runner, Token: "secret-token", Username: "operator", Namespace: "custom-ns",
		Stdout: &stdout,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(runner.Commands) != 1 {
		t.Fatalf("commands = %#v", runner.Commands)
	}
	cmd := runner.Commands[0]
	if cmd.Name != "kubectl" || cmd.Args[0] != "apply" {
		t.Fatalf("unexpected command: %#v", cmd)
	}
	if !strings.Contains(cmd.Stdin, "name: ghcr-pull") || !strings.Contains(cmd.Stdin, "namespace: custom-ns") {
		t.Fatalf("stdin = %q", cmd.Stdin)
	}
	if !strings.Contains(stdout.String(), "Ensured imagePullSecret ghcr-pull in namespace custom-ns") {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestEnsurePullSecretUsesEnvironmentFallbacks(t *testing.T) {
	isolateGHCRTokenSources(t)
	t.Setenv("GITHUB_TOKEN", "env-token")
	t.Setenv("GITHUB_ACTOR", "env-user")
	runner := &opexec.FakeRunner{StdinCapture: true}
	err := EnsurePullSecret(context.Background(), EnsurePullSecretOptions{
		Runner: runner, Stdout: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Auths map[string]struct {
			Username string `json:"username"`
		} `json:"auths"`
	}
	raw, err := base64.StdEncoding.DecodeString(extractDockerConfigJSON(runner.Commands[0].Stdin))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Auths["ghcr.io"].Username != "env-user" {
		t.Fatalf("username = %#v", payload.Auths["ghcr.io"])
	}
}

func extractDockerConfigJSON(manifest string) string {
	for _, line := range strings.Split(manifest, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), ".dockerconfigjson:") {
			return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), ".dockerconfigjson:"))
		}
	}
	return ""
}

func TestEnsurePullSecretApplyFailure(t *testing.T) {
	runner := &opexec.FakeRunner{
		RunResults: map[string]error{
			"kubectl apply -f -": errors.New("apply failed"),
		},
	}
	err := EnsurePullSecret(context.Background(), EnsurePullSecretOptions{
		Runner: runner, Token: "secret", Stdout: io.Discard, Stderr: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "apply ghcr-pull") {
		t.Fatalf("error = %v", err)
	}
}

// isolateGHCRTokenSources clears ambient token env and points HOME at an empty
// temp dir so ~/.config/sandtrap/ghcr.token on the developer host cannot leak in.
func isolateGHCRTokenSources(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GHCR_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv(TokenFileEnvVar, "")
}
