// Package fixture implements maintainer prepare/import for catalog fixtures.
package fixture

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/sandtrap/platform/internal/ops/image"
	"github.com/sandtrap/platform/internal/ops/opexec"
	"github.com/sandtrap/platform/internal/ops/reporoot"
	"github.com/sandtrap/platform/internal/ops/validate"
)

// readOCIDigest resolves the containerd-compatible manifest digest from a
// docker-save archive. Tests may swap this for a stub.
var readOCIDigest = ociDigestFromDockerArchive

const (
	defaultKind      = "http_api_fixture"
	defaultNamespace = "sandtrap-system"
	defaultTimeout   = "2m"
)

type fixtureDefaults struct {
	Repository string
	Tag        string
	Context    string
	TraceQuery string
}

var knownFixtures = map[string]fixtureDefaults{
	"http_api_fixture": {
		Repository: "sandtrap/http-api-fixture",
		Tag:        "0.1.0",
		Context:    "fixtures/http-api",
		TraceQuery: `name="fixture.work"`,
	},
	"dependency_emulator": {
		Repository: "sandtrap/dependency-emulator",
		Tag:        "0.1.0",
		Context:    "fixtures/dependency-emulator",
		TraceQuery: `name="fixture.dependency.call"`,
	},
}

// PrepareOptions configures Prepare.
type PrepareOptions struct {
	Runner            opexec.Runner
	Root              string
	Kind              string
	Repository        string
	Tag               string
	Namespace         string
	Timeout           string
	SkipBuild         bool
	SkipImport        bool
	SkipControllerEnv bool
	EUID              int
	DockerDesktopPath string
	Stdout            io.Writer
	Stderr            io.Writer
}

// Prepare builds the fixture image, records its content digest, imports it into
// K3s, and prints the SANDTRAP_CATALOG_DIGEST_<kind> export for the controller.
func Prepare(ctx context.Context, opts PrepareOptions) error {
	runner := opts.Runner
	if runner == nil {
		runner = opexec.RealRunner{}
	}
	kind := opts.Kind
	if kind == "" {
		kind = defaultKind
	}
	defaults, ok := knownFixtures[kind]
	if !ok {
		return fmt.Errorf("unsupported fixture kind %q", kind)
	}
	repo := opts.Repository
	if repo == "" {
		repo = defaults.Repository
	}
	tag := opts.Tag
	if tag == "" {
		tag = defaults.Tag
	}
	namespace := opts.Namespace
	if namespace == "" {
		namespace = defaultNamespace
	}
	timeout := opts.Timeout
	if timeout == "" {
		timeout = defaultTimeout
	}
	imageRef := repo + ":" + tag
	if err := validate.Image(imageRef); err != nil {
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

	if err := opexec.RequireCommand(runner, "k3s"); err != nil {
		return err
	}
	if err := opexec.RequireCommand(runner, "kubectl"); err != nil {
		return err
	}
	desktopPath := opts.DockerDesktopPath
	if desktopPath == "" {
		desktopPath = "/mnt/c/Program Files/Docker/Docker/resources/bin/docker.exe"
	}
	docker, err := image.SelectDocker(ctx, runner, desktopPath)
	if err != nil {
		return err
	}
	privileged, err := opexec.PrivilegedPrefix(runner, opts.EUID)
	if err != nil {
		return err
	}

	contextDir := filepath.Join(root, defaults.Context)
	if !opts.SkipBuild {
		fmt.Fprintf(stdout, "Building %s from %s.\n", imageRef, defaults.Context)
		if err := runner.Run(ctx, opexec.Spec{
			Name: docker, Args: []string{"build", "-t", imageRef, "."}, Dir: contextDir,
			Stdout: stdout, Stderr: stderr,
		}); err != nil {
			return fmt.Errorf("build fixture image: %w", err)
		}
	}
	if err := runner.Run(ctx, opexec.Spec{
		Name: docker, Args: []string{"image", "inspect", imageRef}, Dir: root,
		Stdout: io.Discard, Stderr: io.Discard,
	}); err != nil {
		return fmt.Errorf("local image %s was not found; build it first or omit --skip-build: %w", imageRef, err)
	}

	archive, err := os.CreateTemp("", "sandtrap-fixture-*.tar")
	if err != nil {
		return fmt.Errorf("create fixture archive: %w", err)
	}
	archivePath := archive.Name()
	_ = archive.Close()
	defer func() { _ = os.Remove(archivePath) }()

	fmt.Fprintf(stdout, "Recording OCI digest for %s.\n", imageRef)
	if err := runner.Run(ctx, opexec.Spec{
		Name: docker, Args: []string{"save", "-o", archivePath, imageRef}, Dir: root,
		Stdout: stdout, Stderr: stderr,
	}); err != nil {
		return fmt.Errorf("save fixture image: %w", err)
	}
	digest, err := readOCIDigest(archivePath)
	if err != nil {
		return fmt.Errorf("inspect fixture OCI digest: %w", err)
	}

	if !opts.SkipImport {
		fmt.Fprintf(stdout, "Importing %s into local K3s containerd.\n", imageRef)
		importName, importArgs := opexec.Prefixed(privileged, "k3s", "ctr", "images", "import", archivePath)
		if err := runner.Run(ctx, opexec.Spec{
			Name: importName, Args: importArgs, Dir: root, Stdout: stdout, Stderr: stderr,
		}); err != nil {
			return fmt.Errorf("import fixture image into K3s: %w", err)
		}
		// CRI resolves digest refs only when the @sha256 name is present locally.
		tagged := "docker.io/" + repo + "@" + digest
		tagName, tagArgs := opexec.Prefixed(privileged, "k3s", "ctr", "images", "tag", "docker.io/"+imageRef, tagged)
		if err := runner.Run(ctx, opexec.Spec{
			Name: tagName, Args: tagArgs, Dir: root, Stdout: stdout, Stderr: stderr,
		}); err != nil {
			return fmt.Errorf("tag fixture image by digest: %w", err)
		}
	}

	envName := "SANDTRAP_CATALOG_DIGEST_" + kind
	if !opts.SkipControllerEnv {
		fmt.Fprintf(stdout, "Setting controller env %s and waiting for rollout.\n", envName)
		commands := [][]string{
			{"-n", namespace, "set", "env", "deployment/sandtrap-controller", envName + "=" + digest},
			{"-n", namespace, "rollout", "status", "deployment/sandtrap-controller", "--timeout=" + timeout},
		}
		for _, args := range commands {
			if err := runner.Run(ctx, opexec.Spec{
				Name: "kubectl", Args: args, Dir: root, Stdout: stdout, Stderr: stderr,
			}); err != nil {
				return fmt.Errorf("kubectl %s: %w", strings.Join(args[:2], " "), err)
			}
		}
	}

	fmt.Fprintln(stdout)
	fmt.Fprintf(stdout, "Fixture ready: %s@%s\n", repo, digest)
	fmt.Fprintf(stdout, "export %s=%s\n", envName, digest)
	fmt.Fprintln(stdout, "Host gate next steps:")
	fmt.Fprintln(stdout, "  1. go run ./cmd/sandtrap-ops image import   # controller with catalog support")
	fmt.Fprintln(stdout, "  2. kubectl -n sandtrap-system port-forward deployment/sandtrap-controller 8080:8080")
	fmt.Fprintln(stdout, "  3. go run ./cmd/sandtrap sandbox create --id sbx-fixture-gate --idempotency-key create-fixture-gate-1")
	fmt.Fprintf(stdout, "  4. go run ./cmd/sandtrap resource create --sandbox sbx-fixture-gate --kind %s --idempotency-key resource-fixture-gate-1\n", kind)
	fmt.Fprintf(stdout, "  5. go run ./cmd/sandtrap telemetry query --sandbox sbx-fixture-gate --signal traces --query '%s'\n", defaults.TraceQuery)
	fmt.Fprintln(stdout, "  6. go run ./cmd/sandtrap sandbox destroy --id sbx-fixture-gate --idempotency-key destroy-fixture-gate-1")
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
