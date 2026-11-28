// Package image implements the controller image publish workflow.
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

// ImportOptions configures the deprecated Import alias for Publish.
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
	return "", fmt.Errorf("no Docker daemon is reachable, although Docker is installed; start the native Docker service or Docker Desktop, then retry")
}

// ValidateImageReference checks a full image reference.
func ValidateImageReference(image string) error {
	return validate.Image(image)
}
