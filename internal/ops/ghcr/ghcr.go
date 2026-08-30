// Package ghcr implements GHCR pull-secret helpers for the control plane.
package ghcr

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/sandtrap/platform/internal/ops/opexec"
)

const (
	registryName       = "ghcr.io"
	secretName         = "ghcr-pull"
	defaultUser        = "stbulmer"
	platformNamespace  = "sandtrap-system"
)

// EnsurePullSecretOptions configures EnsurePullSecret.
type EnsurePullSecretOptions struct {
	Runner    opexec.Runner
	Namespace string
	Username  string
	Token     string
	Stdout    io.Writer
	Stderr    io.Writer
}

// EnsurePullSecret creates or updates the GHCR imagePullSecret in the platform namespace.
func EnsurePullSecret(ctx context.Context, opts EnsurePullSecretOptions) error {
	runner := opts.Runner
	if runner == nil {
		runner = opexec.RealRunner{}
	}
	ns := opts.Namespace
	if ns == "" {
		ns = platformNamespace
	}
	token := opts.Token
	if token == "" {
		token = os.Getenv("GHCR_TOKEN")
	}
	if token == "" {
		token = os.Getenv("GITHUB_TOKEN")
	}
	if token == "" {
		return fmt.Errorf("GHCR_TOKEN or GITHUB_TOKEN is required to create %s", secretName)
	}
	username := opts.Username
	if username == "" {
		username = os.Getenv("GITHUB_USER")
	}
	if username == "" {
		username = os.Getenv("GITHUB_ACTOR")
	}
	if username == "" {
		username = defaultUser
	}
	if err := opexec.RequireCommand(runner, "kubectl"); err != nil {
		return err
	}

	auth := base64.StdEncoding.EncodeToString([]byte(username + ":" + token))
	config := map[string]any{
		"auths": map[string]any{
			registryName: map[string]string{
				"username": username,
				"password": token,
				"auth":     auth,
			},
		},
	}
	raw, err := json.Marshal(config)
	if err != nil {
		return fmt.Errorf("marshal docker config: %w", err)
	}
	encoded := base64.StdEncoding.EncodeToString(raw)

	manifest := fmt.Sprintf(`apiVersion: v1
kind: Secret
metadata:
  name: %s
  namespace: %s
type: kubernetes.io/dockerconfigjson
data:
  .dockerconfigjson: %s
`, secretName, ns, encoded)

	stdout := opts.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	if err := runner.Run(ctx, opexec.Spec{
		Name: "kubectl", Args: []string{"apply", "-f", "-"},
		Stdin: bytes.NewReader([]byte(manifest)), Stdout: stdout, Stderr: stderr,
	}); err != nil {
		return fmt.Errorf("apply %s Secret: %w", secretName, err)
	}
	fmt.Fprintf(stdout, "Ensured imagePullSecret %s in namespace %s.\n", secretName, ns)
	return nil
}
