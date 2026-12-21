package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"time"

	"github.com/sandtrap/platform/internal/controllerclient"
	opsbootstrap "github.com/sandtrap/platform/internal/ops/bootstrap"
	opsfixture "github.com/sandtrap/platform/internal/ops/fixture"
	"github.com/sandtrap/platform/internal/ops/gate"
	"github.com/sandtrap/platform/internal/ops/host"
	opsimage "github.com/sandtrap/platform/internal/ops/image"
	"github.com/sandtrap/platform/internal/ops/opexec"
	opspostgres "github.com/sandtrap/platform/internal/ops/postgres"
	"github.com/sandtrap/platform/internal/ops/reporoot"
	"github.com/sandtrap/platform/internal/ops/secrets"
	"github.com/sandtrap/platform/internal/ops/telemetrysmoke"
	"github.com/sandtrap/platform/internal/ops/validate"
)

const usage = `sandtrap-ops runs Sandtrap maintainer operations.

Usage:
  sandtrap-ops host preflight
  sandtrap-ops host install-k3s
  sandtrap-ops host ensure-wsl-docker-mount
  sandtrap-ops secrets gen-password [length]
  sandtrap-ops image import [--image <reference>] [--namespace <name>] [--timeout <duration>] [--skip-build] [--skip-deploy]
  sandtrap-ops image publish [--tag <tag>] [--repository <name>] [--namespace <name>] [--timeout <duration>] [--ghcr-token-file <path>] [--skip-build] [--skip-push] [--skip-bump] [--skip-sync]
  sandtrap-ops image verify --tag <tag> --digest sha256:<64 hex> [--repository <name>] [--namespace <name>] [--timeout <duration>]
  sandtrap-ops collector check-endpoints [--namespace <name>] [--budget <duration>]
  sandtrap-ops fixture prepare [--kind http_api_fixture|dependency_emulator] [--tag 0.1.0] [--namespace <name>] [--timeout <duration>] [--skip-build] [--skip-import] [--skip-controller-env]
  sandtrap-ops postgres migrate --runner-id <sha256:image-id> [--image <reference>] [--namespace <name>] [--timeout <duration>]
  sandtrap-ops postgres verify-privileges [--image <reference>] [--namespace <name>] [--timeout <duration>]
  sandtrap-ops postgres backup [--namespace <name>] [--timeout <duration>]
  sandtrap-ops postgres restore-drill [--namespace <name>] [--timeout <duration>] [--evidence-dir <path>]
  sandtrap-ops telemetry smoke [--controller-url <url>] [--timeout <duration>] [--keep]
  sandtrap-ops bootstrap [--backup-confirmed] [--yes] [--skip-controller] [--skip-argocd-apps] [--ghcr-token-file <path>]

telemetry smoke drives the http-api fixture through the controller (default http://127.0.0.1:8080,
or SANDTRAP_CONTROLLER_URL), sends one request with a unique marker, and reads logs, metrics and
traces back through the controller's scoped queries. It needs kubectl access and the controller
port-forward. Logs and traces match the marker. Metrics match the sandbox ID.

image verify is the runbook's controller image gate. It proves that the running controller pods use
the pushed image: the Deployment and every pod reference the tag, and each running pod's controller
container reports a digest or image ID (never a tag) that resolves on the node (crictl) to the tag's
image, whose repo digests include <repository>@<digest>. --timeout bounds the whole check.

collector check-endpoints retries for --budget (default 30s, a bound on the whole check) until every
ready address of the otel-collector Endpoints and EndpointSlices is, by UID, a pod of a ReplicaSet of
the Deployment otel-collector, and each of the two lists at least one.

Both gates fail closed and print no API-supplied names and no command output.

Exit codes: 0 success, 1 operation failure, 2 invalid arguments.`

const (
	defaultNamespace       = "sandtrap-system"
	defaultControllerImage = "ghcr.io/sandtrapio/sandtrap-controller:0.1.0"
	defaultPostgresImage   = "ghcr.io/cloudnative-pg/postgresql:17-standard-trixie@sha256:6b7e6a1267254902840efa9936bbeb0a398a79b5b9cb2e82218e4a92b602e97c"
)

type imageImportOptions struct {
	Image      string
	Namespace  string
	Timeout    string
	SkipBuild  bool
	SkipDeploy bool
}

type imagePublishOptions struct {
	Repository    string
	Tag           string
	Namespace     string
	Timeout       string
	GHCRTokenFile string
	SkipBuild     bool
	SkipPush      bool
	SkipBump      bool
	SkipSync      bool
}

type imageVerifyOptions struct {
	Repository string
	Tag        string
	Digest     string
	Namespace  string
	Timeout    string
}

type collectorCheckOptions struct {
	Namespace string
	Budget    string
}

type fixturePrepareOptions struct {
	Kind              string
	Tag               string
	Namespace         string
	Timeout           string
	SkipBuild         bool
	SkipImport        bool
	SkipControllerEnv bool
}

type postgresMigrateOptions struct {
	RunnerID  string
	Image     string
	Namespace string
	Timeout   string
}

type postgresVerifyOptions struct {
	Image     string
	Namespace string
	Timeout   string
}

type postgresBackupOptions struct {
	Namespace string
	Timeout   string
}

type postgresRestoreOptions struct {
	Namespace   string
	Timeout     string
	EvidenceDir string
}

type telemetrySmokeOptions struct {
	ControllerURL string
	Timeout       string
	Keep          bool
}

type bootstrapOptions struct {
	BackupConfirmed bool
	AssumeYes       bool
	SkipController  bool
	SkipArgoCDApps  bool
	GHCRTokenFile   string
	OriginalArgs    []string
}

type dependencies struct {
	ctx                      context.Context
	root                     string
	stdout                   io.Writer
	stderr                   io.Writer
	preflight                func(context.Context) error
	installK3s               func(context.Context) error
	ensureWSLDockerMount     func(context.Context) error
	generatePassword         func(int) (string, error)
	imageImport              func(context.Context, imageImportOptions) error
	imagePublish             func(context.Context, imagePublishOptions) error
	imageVerify              func(context.Context, imageVerifyOptions) error
	collectorCheckEndpoints  func(context.Context, collectorCheckOptions) error
	fixturePrepare           func(context.Context, fixturePrepareOptions) error
	postgresMigrate          func(context.Context, postgresMigrateOptions) error
	postgresVerifyPrivileges func(context.Context, postgresVerifyOptions) error
	postgresBackup           func(context.Context, postgresBackupOptions) error
	postgresRestoreDrill     func(context.Context, postgresRestoreOptions) error
	telemetrySmoke           func(context.Context, telemetrySmokeOptions) error
	bootstrap                func(context.Context, bootstrapOptions) error
}

func main() {
	os.Exit(run(os.Args[1:], liveDependencies(os.Stdout, os.Stderr)))
}

func liveDependencies(stdout, stderr io.Writer) dependencies {
	runner := opexec.RealRunner{}
	fs := host.OSFS{Runner: runner}
	facts := host.SystemFactReader{FS: fs, Runner: runner}
	euid := os.Geteuid()
	sudoUser := os.Getenv("SUDO_USER")
	currentUser := ""
	if current, err := user.Current(); err == nil {
		currentUser = current.Username
	}
	root, err := reporoot.Find(".")
	if err != nil {
		root, _ = os.Getwd()
	}

	return dependencies{
		ctx:    context.Background(),
		root:   root,
		stdout: stdout,
		stderr: stderr,
		preflight: func(ctx context.Context) error {
			dataPath := host.DataPath()
			hostFacts, err := facts.Read(ctx, dataPath)
			if err != nil {
				return err
			}
			return host.Preflight(hostFacts, host.PreflightOptions{
				DataPath: dataPath,
				Stdout:   stdout,
				Stderr:   stderr,
			})
		},
		installK3s: func(ctx context.Context) error {
			return host.InstallK3s(ctx, host.InstallK3sOptions{
				Runner:      runner,
				FS:          fs,
				Facts:       facts,
				EUID:        euid,
				SudoUser:    sudoUser,
				CurrentUser: currentUser,
				Stdout:      stdout,
				Stderr:      stderr,
			})
		},
		ensureWSLDockerMount: func(ctx context.Context) error {
			return host.EnsureWSLDockerMountCompat(ctx, runner, fs, euid, stdout, stderr)
		},
		generatePassword: secrets.GeneratePassword,
		imageImport: func(ctx context.Context, opts imageImportOptions) error {
			return opsimage.Import(ctx, opsimage.ImportOptions{
				Runner: runner, Root: root, EUID: euid, Stdout: stdout, Stderr: stderr,
				Image: opts.Image, Namespace: opts.Namespace, Timeout: opts.Timeout,
				SkipBuild: opts.SkipBuild, SkipDeploy: opts.SkipDeploy,
			})
		},
		imagePublish: func(ctx context.Context, opts imagePublishOptions) error {
			return opsimage.Publish(ctx, opsimage.PublishOptions{
				Runner: runner, Root: root, Stdout: stdout, Stderr: stderr,
				Repository: opts.Repository, Tag: opts.Tag, Namespace: opts.Namespace,
				Timeout: opts.Timeout, RegistryTokenFile: opts.GHCRTokenFile,
				SkipBuild: opts.SkipBuild, SkipPush: opts.SkipPush,
				SkipBump: opts.SkipBump, SkipSync: opts.SkipSync,
			})
		},
		imageVerify: func(ctx context.Context, opts imageVerifyOptions) error {
			timeout, err := time.ParseDuration(opts.Timeout)
			if err != nil {
				return err
			}
			return gate.ControllerImage(ctx, gate.ControllerImageOptions{
				Runner: runner, EUID: euid, Namespace: opts.Namespace, Repository: opts.Repository,
				Tag: opts.Tag, Digest: opts.Digest, Timeout: timeout, Stdout: stdout,
			})
		},
		collectorCheckEndpoints: func(ctx context.Context, opts collectorCheckOptions) error {
			budget, err := time.ParseDuration(opts.Budget)
			if err != nil {
				return err
			}
			return gate.CollectorEndpoints(ctx, gate.CollectorEndpointsOptions{
				Runner: runner, Namespace: opts.Namespace, Budget: budget, Stdout: stdout,
			})
		},
		fixturePrepare: func(ctx context.Context, opts fixturePrepareOptions) error {
			return opsfixture.Prepare(ctx, opsfixture.PrepareOptions{
				Runner: runner, Root: root, EUID: euid, Stdout: stdout, Stderr: stderr,
				Kind: opts.Kind, Tag: opts.Tag, Namespace: opts.Namespace, Timeout: opts.Timeout,
				SkipBuild: opts.SkipBuild, SkipImport: opts.SkipImport, SkipControllerEnv: opts.SkipControllerEnv,
			})
		},
		postgresMigrate: func(ctx context.Context, opts postgresMigrateOptions) error {
			return opspostgres.Migrate(ctx, opspostgres.MigrateOptions{
				Runner: runner, Root: root, Stdout: stdout, Stderr: stderr,
				RunnerID: opts.RunnerID, Image: opts.Image,
				Namespace: opts.Namespace, Timeout: opts.Timeout,
			})
		},
		postgresVerifyPrivileges: func(ctx context.Context, opts postgresVerifyOptions) error {
			return opspostgres.VerifyPrivileges(ctx, opspostgres.VerifyPrivilegesOptions{
				Runner: runner, Root: root, Stdout: stdout, Stderr: stderr,
				Image: opts.Image, Namespace: opts.Namespace, Timeout: opts.Timeout,
			})
		},
		postgresBackup: func(ctx context.Context, opts postgresBackupOptions) error {
			return opspostgres.Backup(ctx, opspostgres.BackupOptions{
				Runner: runner, Root: root, Stdout: stdout, Stderr: stderr,
				Namespace: opts.Namespace, Timeout: opts.Timeout,
			})
		},
		postgresRestoreDrill: func(ctx context.Context, opts postgresRestoreOptions) error {
			return opspostgres.RestoreDrill(ctx, opspostgres.RestoreDrillOptions{
				Runner: runner, Root: root, Stdout: stdout, Stderr: stderr,
				Namespace: opts.Namespace, Timeout: opts.Timeout,
				EvidenceDir: opts.EvidenceDir, Operator: currentUser,
			})
		},
		telemetrySmoke: func(ctx context.Context, opts telemetrySmokeOptions) error {
			timeout, err := time.ParseDuration(opts.Timeout)
			if err != nil {
				return err
			}
			return telemetrysmoke.Run(ctx, telemetrysmoke.Options{
				Controller: &controllerclient.Client{
					BaseURL: controllerclient.ResolveURL(opts.ControllerURL),
					ActorID: controllerclient.LocalActor(),
				},
				ControllerFlagGiven: opts.ControllerURL != "",
				Runner:              runner, Timeout: timeout,
				Keep: opts.Keep, Stdout: stdout,
			})
		},
		bootstrap: func(ctx context.Context, opts bootstrapOptions) error {
			return opsbootstrap.Run(ctx, opsbootstrap.Options{
				Runner: runner, FS: fs, Facts: facts, Root: root,
				EUID: euid, CurrentUser: currentUser, SudoUser: sudoUser,
				OriginalArgs:    opts.OriginalArgs,
				BackupConfirmed: opts.BackupConfirmed,
				AssumeYes:       opts.AssumeYes, SkipController: opts.SkipController,
				SkipArgoCDApps: opts.SkipArgoCDApps, GHCRTokenFile: opts.GHCRTokenFile,
				GroupRefreshed: os.Getenv("SANDTRAP_K3S_GROUP_REFRESHED") == "1",
				Stdin:          os.Stdin, Stdout: stdout, Stderr: stderr,
			})
		},
	}
}

func run(args []string, deps dependencies) int {
	if deps.ctx == nil {
		deps.ctx = context.Background()
	}
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(deps.stdout, usage)
		return 0
	}

	switch args[0] {
	case "host":
		return runHost(args[1:], deps)
	case "secrets":
		return runSecrets(args[1:], deps)
	case "image":
		return runImage(args[1:], deps)
	case "collector":
		return runCollector(args[1:], deps)
	case "fixture":
		return runFixture(args[1:], deps)
	case "postgres":
		return runPostgres(args[1:], deps)
	case "telemetry":
		return runTelemetry(args[1:], deps)
	case "bootstrap":
		return runBootstrap(args[1:], deps)
	default:
		fmt.Fprintf(deps.stderr, "unknown command %q\n\n%s\n", args[0], usage)
		return 2
	}
}

func runHost(args []string, deps dependencies) int {
	if groupHelp(args, deps) {
		return 0
	}
	if len(args) == 0 {
		return commandError(deps, "host requires a subcommand")
	}

	switch args[0] {
	case "preflight":
		if code, done := parseNoArgs(args[1:], "sandtrap-ops host preflight", deps); done {
			return code
		}
		return operationResult("host preflight", deps.preflight(deps.ctx), deps)
	case "install-k3s":
		if code, done := parseNoArgs(args[1:], "sandtrap-ops host install-k3s", deps); done {
			return code
		}
		return operationResult("host install-k3s", deps.installK3s(deps.ctx), deps)
	case "ensure-wsl-docker-mount":
		if code, done := parseNoArgs(args[1:], "sandtrap-ops host ensure-wsl-docker-mount", deps); done {
			return code
		}
		return operationResult("host ensure-wsl-docker-mount", deps.ensureWSLDockerMount(deps.ctx), deps)
	default:
		return commandError(deps, fmt.Sprintf("unknown host subcommand %q", args[0]))
	}
}

func runSecrets(args []string, deps dependencies) int {
	if groupHelp(args, deps) {
		return 0
	}
	if len(args) == 0 {
		return commandError(deps, "secrets requires a subcommand")
	}
	if args[0] != "gen-password" {
		return commandError(deps, fmt.Sprintf("unknown secrets subcommand %q", args[0]))
	}

	flags := commandFlagSet("secrets gen-password", "sandtrap-ops secrets gen-password [length]", deps)
	if code, done := parseFlags(flags, args[1:]); done {
		return code
	}
	if flags.NArg() > 1 {
		return commandError(deps, "secrets gen-password accepts at most one length")
	}
	length := 32
	if flags.NArg() == 1 {
		parsed, err := strconv.Atoi(flags.Arg(0))
		if err != nil || parsed < 1 {
			return commandError(deps, "password length must be a positive integer")
		}
		length = parsed
	}
	password, err := deps.generatePassword(length)
	if err != nil {
		return operationResult("secrets gen-password", err, deps)
	}
	fmt.Fprintln(deps.stdout, password)
	return 0
}

func runImage(args []string, deps dependencies) int {
	if groupHelp(args, deps) {
		return 0
	}
	if len(args) == 0 {
		return commandError(deps, "image requires a subcommand")
	}
	switch args[0] {
	case "import":
		return runImageImport(args[1:], deps)
	case "publish":
		return runImagePublish(args[1:], deps)
	case "verify":
		return runImageVerify(args[1:], deps)
	default:
		return commandError(deps, fmt.Sprintf("unknown image subcommand %q", args[0]))
	}
}

func runImageImport(args []string, deps dependencies) int {
	flags := commandFlagSet("image import", "sandtrap-ops image import [options]", deps)
	image := flags.String("image", defaultControllerImage, "controller image reference")
	namespace := flags.String("namespace", defaultNamespace, "Kubernetes namespace")
	timeout := flags.String("timeout", "2m", "rollout timeout")
	skipBuild := flags.Bool("skip-build", false, "import the existing local image without rebuilding")
	skipDeploy := flags.Bool("skip-deploy", false, "import only; do not deploy the controller")
	if code, done := parseFlags(flags, args); done {
		return code
	}
	if flags.NArg() != 0 {
		return commandError(deps, "image import does not accept positional arguments")
	}
	if code := validateCommon(deps, *namespace, *image, *timeout); code != 0 {
		return code
	}
	return operationResult("image import", deps.imageImport(deps.ctx, imageImportOptions{
		Image: *image, Namespace: *namespace, Timeout: *timeout,
		SkipBuild: *skipBuild, SkipDeploy: *skipDeploy,
	}), deps)
}

func runImagePublish(args []string, deps dependencies) int {
	flags := commandFlagSet("image publish", "sandtrap-ops image publish [options]", deps)
	repository := flags.String("repository", opsimage.DefaultRepository, "controller image repository")
	tag := flags.String("tag", opsimage.DefaultTag, "controller image tag")
	namespace := flags.String("namespace", defaultNamespace, "Kubernetes namespace")
	timeout := flags.String("timeout", "2m", "ArgoCD sync timeout")
	skipBuild := flags.Bool("skip-build", false, "publish the existing local image without rebuilding")
	skipPush := flags.Bool("skip-push", false, "skip docker push")
	skipBump := flags.Bool("skip-bump", false, "skip updating Helm values")
	skipSync := flags.Bool("skip-sync", false, "skip ArgoCD sync")
	ghcrTokenFile := flags.String("ghcr-token-file", "", "path to a GHCR token file (default: ~/.config/sandtrap/ghcr.token when present)")
	if code, done := parseFlags(flags, args); done {
		return code
	}
	if flags.NArg() != 0 {
		return commandError(deps, "image publish does not accept positional arguments")
	}
	if code := validateNamespaceTimeout(deps, *namespace, *timeout); code != 0 {
		return code
	}
	image := *repository + ":" + *tag
	if err := validate.Image(image); err != nil {
		return commandError(deps, err.Error())
	}
	return operationResult("image publish", deps.imagePublish(deps.ctx, imagePublishOptions{
		Repository: *repository, Tag: *tag, Namespace: *namespace, Timeout: *timeout,
		GHCRTokenFile: *ghcrTokenFile, SkipBuild: *skipBuild, SkipPush: *skipPush,
		SkipBump: *skipBump, SkipSync: *skipSync,
	}), deps)
}

func runImageVerify(args []string, deps dependencies) int {
	flags := commandFlagSet("image verify", "sandtrap-ops image verify --tag <tag> --digest sha256:<64 hex> [options]", deps)
	repository := flags.String("repository", opsimage.DefaultRepository, "controller image repository")
	tag := flags.String("tag", "", "expected controller image tag, for example 0.1.1 (required)")
	digest := flags.String("digest", "", "digest that image publish reported for the push, sha256:<64 hex> (required)")
	namespace := flags.String("namespace", defaultNamespace, "Kubernetes namespace")
	timeout := flags.String("timeout", "1m", "time limit for the whole check")
	if code, done := parseFlags(flags, args); done {
		return code
	}
	if flags.NArg() != 0 {
		return commandError(deps, "image verify does not accept positional arguments")
	}
	if err := validate.Tag(*tag); err != nil {
		return commandError(deps, "--tag is required: "+err.Error())
	}
	if err := validate.Digest(*digest); err != nil {
		return commandError(deps, err.Error())
	}
	if err := validate.Image(*repository + ":" + *tag); err != nil {
		return commandError(deps, err.Error())
	}
	if code := validateNamespaceTimeout(deps, *namespace, *timeout); code != 0 {
		return code
	}
	by := gateDeadline(*timeout)
	return gateResult("image verify", deps.imageVerify(deps.ctx, imageVerifyOptions{
		Repository: *repository, Tag: *tag, Digest: *digest, Namespace: *namespace, Timeout: *timeout,
	}), deps, by)
}

func runCollector(args []string, deps dependencies) int {
	if groupHelp(args, deps) {
		return 0
	}
	if len(args) == 0 {
		return commandError(deps, "collector requires a subcommand")
	}
	if args[0] != "check-endpoints" {
		return commandError(deps, fmt.Sprintf("unknown collector subcommand %q", args[0]))
	}
	flags := commandFlagSet("collector check-endpoints", "sandtrap-ops collector check-endpoints [options]", deps)
	namespace := flags.String("namespace", defaultNamespace, "Kubernetes namespace")
	budget := flags.String("budget", "30s", "wall-clock budget for the whole check, including every kubectl call")
	if code, done := parseFlags(flags, args[1:]); done {
		return code
	}
	if flags.NArg() != 0 {
		return commandError(deps, "collector check-endpoints does not accept positional arguments")
	}
	if code := validateNamespaceTimeout(deps, *namespace, *budget); code != 0 {
		return code
	}
	by := gateDeadline(*budget)
	return gateResult("collector check-endpoints", deps.collectorCheckEndpoints(deps.ctx, collectorCheckOptions{
		Namespace: *namespace, Budget: *budget,
	}), deps, by)
}

func runFixture(args []string, deps dependencies) int {
	if groupHelp(args, deps) {
		return 0
	}
	if len(args) == 0 {
		return commandError(deps, "fixture requires a subcommand")
	}
	if args[0] != "prepare" {
		return commandError(deps, fmt.Sprintf("unknown fixture subcommand %q", args[0]))
	}

	flags := commandFlagSet("fixture prepare", "sandtrap-ops fixture prepare [options]", deps)
	kind := flags.String("kind", "http_api_fixture", "catalog kind")
	tag := flags.String("tag", "0.1.0", "fixture image tag")
	namespace := flags.String("namespace", defaultNamespace, "Kubernetes namespace")
	timeout := flags.String("timeout", "2m", "controller rollout timeout")
	skipBuild := flags.Bool("skip-build", false, "use an existing local fixture image")
	skipImport := flags.Bool("skip-import", false, "skip K3s containerd import")
	skipControllerEnv := flags.Bool("skip-controller-env", false, "skip setting SANDTRAP_CATALOG_DIGEST_<kind> on the controller")
	if code, done := parseFlags(flags, args[1:]); done {
		return code
	}
	if flags.NArg() != 0 {
		return commandError(deps, "fixture prepare does not accept positional arguments")
	}
	if err := validate.Namespace(*namespace); err != nil {
		return commandError(deps, err.Error())
	}
	if err := validate.Timeout(*timeout); err != nil {
		return commandError(deps, err.Error())
	}
	return operationResult("fixture prepare", deps.fixturePrepare(deps.ctx, fixturePrepareOptions{
		Kind: *kind, Tag: *tag, Namespace: *namespace, Timeout: *timeout,
		SkipBuild: *skipBuild, SkipImport: *skipImport, SkipControllerEnv: *skipControllerEnv,
	}), deps)
}

func runPostgres(args []string, deps dependencies) int {
	if groupHelp(args, deps) {
		return 0
	}
	if len(args) == 0 {
		return commandError(deps, "postgres requires a subcommand")
	}

	switch args[0] {
	case "migrate":
		return runPostgresMigrate(args[1:], deps)
	case "verify-privileges":
		return runPostgresVerify(args[1:], deps)
	case "backup":
		return runPostgresBackup(args[1:], deps)
	case "restore-drill":
		return runPostgresRestore(args[1:], deps)
	default:
		return commandError(deps, fmt.Sprintf("unknown postgres subcommand %q", args[0]))
	}
}

func runPostgresMigrate(args []string, deps dependencies) int {
	flags := commandFlagSet("postgres migrate", "sandtrap-ops postgres migrate --runner-id <sha256:image-id> [options]", deps)
	runnerID := flags.String("runner-id", "", "immutable runner image identifier")
	image := flags.String("image", defaultControllerImage, "runner image reference")
	namespace := flags.String("namespace", defaultNamespace, "Kubernetes namespace")
	timeout := flags.String("timeout", "3m", "job completion timeout")
	if code, done := parseFlags(flags, args); done {
		return code
	}
	if flags.NArg() != 0 {
		return commandError(deps, "postgres migrate does not accept positional arguments")
	}
	if err := validate.RunnerID(*runnerID); err != nil {
		return commandError(deps, err.Error())
	}
	if code := validateCommon(deps, *namespace, *image, *timeout); code != 0 {
		return code
	}
	return operationResult("postgres migrate", deps.postgresMigrate(deps.ctx, postgresMigrateOptions{
		RunnerID: *runnerID, Image: *image, Namespace: *namespace, Timeout: *timeout,
	}), deps)
}

func runPostgresVerify(args []string, deps dependencies) int {
	flags := commandFlagSet("postgres verify-privileges", "sandtrap-ops postgres verify-privileges [options]", deps)
	image := flags.String("image", defaultPostgresImage, "PostgreSQL client image")
	namespace := flags.String("namespace", defaultNamespace, "Kubernetes namespace")
	timeout := flags.String("timeout", "3m", "job completion timeout")
	if code, done := parseFlags(flags, args); done {
		return code
	}
	if flags.NArg() != 0 {
		return commandError(deps, "postgres verify-privileges does not accept positional arguments")
	}
	if code := validateCommon(deps, *namespace, *image, *timeout); code != 0 {
		return code
	}
	return operationResult("postgres verify-privileges", deps.postgresVerifyPrivileges(deps.ctx, postgresVerifyOptions{
		Image: *image, Namespace: *namespace, Timeout: *timeout,
	}), deps)
}

func runPostgresBackup(args []string, deps dependencies) int {
	flags := commandFlagSet("postgres backup", "sandtrap-ops postgres backup [options]", deps)
	namespace := flags.String("namespace", defaultNamespace, "Kubernetes namespace")
	timeout := flags.String("timeout", "10m", "backup completion timeout")
	if code, done := parseFlags(flags, args); done {
		return code
	}
	if flags.NArg() != 0 {
		return commandError(deps, "postgres backup does not accept positional arguments")
	}
	if code := validateNamespaceTimeout(deps, *namespace, *timeout); code != 0 {
		return code
	}
	return operationResult("postgres backup", deps.postgresBackup(deps.ctx, postgresBackupOptions{
		Namespace: *namespace, Timeout: *timeout,
	}), deps)
}

func runPostgresRestore(args []string, deps dependencies) int {
	flags := commandFlagSet("postgres restore-drill", "sandtrap-ops postgres restore-drill [options]", deps)
	namespace := flags.String("namespace", defaultNamespace, "Kubernetes namespace")
	timeout := flags.String("timeout", "15m", "restore completion timeout")
	defaultEvidenceDir := filepath.Join(deps.root, "docs", "operations", "postgres-restore-drills")
	evidenceDir := flags.String("evidence-dir", defaultEvidenceDir, "evidence output directory")
	if code, done := parseFlags(flags, args); done {
		return code
	}
	if flags.NArg() != 0 {
		return commandError(deps, "postgres restore-drill does not accept positional arguments")
	}
	if *evidenceDir == "" {
		return commandError(deps, "--evidence-dir must not be empty")
	}
	if code := validateNamespaceTimeout(deps, *namespace, *timeout); code != 0 {
		return code
	}
	return operationResult("postgres restore-drill", deps.postgresRestoreDrill(deps.ctx, postgresRestoreOptions{
		Namespace: *namespace, Timeout: *timeout, EvidenceDir: *evidenceDir,
	}), deps)
}

func runTelemetry(args []string, deps dependencies) int {
	if groupHelp(args, deps) {
		return 0
	}
	if len(args) == 0 {
		return commandError(deps, "telemetry requires a subcommand")
	}
	if args[0] != "smoke" {
		return commandError(deps, fmt.Sprintf("unknown telemetry subcommand %q", args[0]))
	}

	flags := commandFlagSet("telemetry smoke", "sandtrap-ops telemetry smoke [options]", deps)
	controllerURL := flags.String("controller-url", "", "controller URL (default: SANDTRAP_CONTROLLER_URL, else "+controllerclient.DefaultURL+")")
	timeout := flags.String("timeout", "3m", "timeout for the fixture rollout wait and, separately, for telemetry polling (each may take this long)")
	keep := flags.Bool("keep", false, "keep the sandbox instead of destroying it")
	if code, done := parseFlags(flags, args[1:]); done {
		return code
	}
	if flags.NArg() != 0 {
		return commandError(deps, "telemetry smoke does not accept positional arguments")
	}
	if err := validate.Timeout(*timeout); err != nil {
		return commandError(deps, err.Error())
	}
	return operationResult("telemetry smoke", deps.telemetrySmoke(deps.ctx, telemetrySmokeOptions{
		ControllerURL: *controllerURL, Timeout: *timeout, Keep: *keep,
	}), deps)
}

func runBootstrap(args []string, deps dependencies) int {
	originalArgs := append([]string(nil), args...)
	flags := commandFlagSet("bootstrap", "sandtrap-ops bootstrap [options]", deps)
	backupConfirmed := flags.Bool("backup-confirmed", false, "confirm host backup coverage for /var/lib/rancher/k3s")
	assumeYes := flags.Bool("yes", false, "apply without the final confirmation prompt")
	skipController := flags.Bool("skip-controller", false, "deploy infrastructure and metadata only")
	skipArgoCDApps := flags.Bool("skip-argocd-apps", false, "skip applying ArgoCD control-plane Applications")
	ghcrTokenFile := flags.String("ghcr-token-file", "", "path to a GHCR token file (default: ~/.config/sandtrap/ghcr.token when present)")
	if code, done := parseFlags(flags, args); done {
		return code
	}
	if flags.NArg() != 0 {
		return commandError(deps, "bootstrap does not accept positional arguments")
	}
	err := deps.bootstrap(deps.ctx, bootstrapOptions{
		BackupConfirmed: *backupConfirmed,
		AssumeYes:       *assumeYes,
		SkipController:  *skipController,
		SkipArgoCDApps:  *skipArgoCDApps,
		GHCRTokenFile:   *ghcrTokenFile,
		OriginalArgs:    originalArgs,
	})
	if errors.Is(err, opsbootstrap.ErrCancelled) {
		return 0
	}
	return operationResult("bootstrap", err, deps)
}

func groupHelp(args []string, deps dependencies) bool {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(deps.stdout, usage)
		return true
	}
	return false
}

func parseNoArgs(args []string, synopsis string, deps dependencies) (int, bool) {
	flags := commandFlagSet(synopsis, synopsis, deps)
	if code, done := parseFlags(flags, args); done {
		return code, true
	}
	if flags.NArg() != 0 {
		return commandError(deps, synopsis+" does not accept arguments"), true
	}
	return 0, false
}

func commandFlagSet(name, synopsis string, deps dependencies) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(deps.stderr)
	flags.Usage = func() {
		fmt.Fprintf(deps.stdout, "Usage: %s\n", synopsis)
		flags.SetOutput(deps.stdout)
		flags.PrintDefaults()
		flags.SetOutput(deps.stderr)
	}
	return flags
}

func parseFlags(flags *flag.FlagSet, args []string) (int, bool) {
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, true
		}
		return 2, true
	}
	return 0, false
}

func validateCommon(deps dependencies, namespace, image, timeout string) int {
	if err := validate.Image(image); err != nil {
		return commandError(deps, err.Error())
	}
	return validateNamespaceTimeout(deps, namespace, timeout)
}

func validateNamespaceTimeout(deps dependencies, namespace, timeout string) int {
	if err := validate.Namespace(namespace); err != nil {
		return commandError(deps, err.Error())
	}
	if err := validate.Timeout(timeout); err != nil {
		return commandError(deps, err.Error())
	}
	return 0
}

func commandError(deps dependencies, message string) int {
	fmt.Fprintln(deps.stderr, message)
	return 2
}

// gateDeadline is when a gate command stops waiting for its diagnostic, counted
// from now.
func gateDeadline(budget string) time.Time {
	d, _ := time.ParseDuration(budget) // validated; an overflow counts as no time
	return gate.ReportBy(time.Now(), d)
}

// gateResult is operationResult for a gate command. Its diagnostic must not hold
// the process past its budget when nothing is reading stderr.
func gateResult(name string, err error, deps dependencies, by time.Time) int {
	if err == nil {
		return 0
	}
	written := make(chan struct{})
	go func() {
		defer close(written)
		operationResult(name, err, deps)
	}()
	select {
	case <-written:
	case <-time.After(max(time.Until(by), minDiagnosticWait)):
	}
	return 1
}

// minDiagnosticWait lets a writable stderr take the diagnostic when the gate
// used all of its time. It is well inside gate.SchedulingAllowance.
const minDiagnosticWait = 20 * time.Millisecond

func operationResult(name string, err error, deps dependencies) int {
	if err == nil {
		return 0
	}
	fmt.Fprintf(deps.stderr, "%s failed: %v\n", name, err)
	return 1
}
