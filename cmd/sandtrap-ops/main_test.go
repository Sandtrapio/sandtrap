package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	opsbootstrap "github.com/sandtrap/platform/internal/ops/bootstrap"
	"github.com/sandtrap/platform/internal/ops/gate"
	opsimage "github.com/sandtrap/platform/internal/ops/image"
)

type dispatchState struct {
	command string
	options any
}

func fakeDependencies(state *dispatchState) dependencies {
	return dependencies{
		ctx:    context.Background(),
		root:   "/repo",
		stdout: io.Discard,
		stderr: io.Discard,
		preflight: func(context.Context) error {
			state.command = "host preflight"
			return nil
		},
		installK3s: func(context.Context) error {
			state.command = "host install-k3s"
			return nil
		},
		ensureWSLDockerMount: func(context.Context) error {
			state.command = "host ensure-wsl-docker-mount"
			return nil
		},
		generatePassword: func(length int) (string, error) {
			state.command = "secrets gen-password"
			state.options = length
			return strings.Repeat("x", length), nil
		},
		imageImport: func(_ context.Context, opts imageImportOptions) error {
			state.command = "image import"
			state.options = opts
			return nil
		},
		imagePublish: func(_ context.Context, opts imagePublishOptions) error {
			state.command = "image publish"
			state.options = opts
			return nil
		},
		fixturePrepare: func(_ context.Context, opts fixturePrepareOptions) error {
			state.command = "fixture prepare"
			state.options = opts
			return nil
		},
		postgresMigrate: func(_ context.Context, opts postgresMigrateOptions) error {
			state.command = "postgres migrate"
			state.options = opts
			return nil
		},
		postgresVerifyPrivileges: func(_ context.Context, opts postgresVerifyOptions) error {
			state.command = "postgres verify-privileges"
			state.options = opts
			return nil
		},
		postgresBackup: func(_ context.Context, opts postgresBackupOptions) error {
			state.command = "postgres backup"
			state.options = opts
			return nil
		},
		postgresRestoreDrill: func(_ context.Context, opts postgresRestoreOptions) error {
			state.command = "postgres restore-drill"
			state.options = opts
			return nil
		},
		imageVerify: func(_ context.Context, opts imageVerifyOptions) error {
			state.command = "image verify"
			state.options = opts
			return nil
		},
		collectorCheckEndpoints: func(_ context.Context, opts collectorCheckOptions) error {
			state.command = "collector check-endpoints"
			state.options = opts
			return nil
		},
		telemetrySmoke: func(_ context.Context, opts telemetrySmokeOptions) error {
			state.command = "telemetry smoke"
			state.options = opts
			return nil
		},
		bootstrap: func(_ context.Context, opts bootstrapOptions) error {
			state.command = "bootstrap"
			state.options = opts
			return nil
		},
	}
}

func TestRunShowsHelp(t *testing.T) {
	for _, args := range [][]string{nil, {"--help"}, {"host", "--help"}} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			var stdout bytes.Buffer
			deps := fakeDependencies(&dispatchState{})
			deps.stdout = &stdout
			if code := run(args, deps); code != 0 {
				t.Fatalf("run() = %d, want 0", code)
			}
			for _, command := range []string{
				"host preflight",
				"secrets gen-password",
				"image import",
				"image publish",
				"image verify",
				"collector check-endpoints",
				"fixture prepare",
				"postgres migrate",
				"postgres verify-privileges",
				"postgres backup",
				"postgres restore-drill",
				"telemetry smoke",
				"bootstrap",
			} {
				if !strings.Contains(stdout.String(), command) {
					t.Errorf("help does not list %q:\n%s", command, stdout.String())
				}
			}
		})
	}
}

func TestRunRejectsUnknownCommand(t *testing.T) {
	var stderr bytes.Buffer
	deps := fakeDependencies(&dispatchState{})
	deps.stderr = &stderr
	if code := run([]string{"unknown"}, deps); code != 2 {
		t.Fatalf("run() = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), `unknown command "unknown"`) {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunDispatchesEverySubcommandAndPreservesFlags(t *testing.T) {
	runnerID := "sha256:" + strings.Repeat("a", 64)
	tests := []struct {
		name        string
		args        []string
		wantCommand string
		wantOptions any
	}{
		{name: "preflight", args: []string{"host", "preflight"}, wantCommand: "host preflight"},
		{name: "install k3s", args: []string{"host", "install-k3s"}, wantCommand: "host install-k3s"},
		{name: "WSL mount", args: []string{"host", "ensure-wsl-docker-mount"}, wantCommand: "host ensure-wsl-docker-mount"},
		{name: "password", args: []string{"secrets", "gen-password", "40"}, wantCommand: "secrets gen-password", wantOptions: 40},
		{
			name:        "image import",
			args:        []string{"image", "import", "--image", "example/controller:v2", "--namespace", "other-system", "--timeout", "9m", "--skip-build", "--skip-deploy"},
			wantCommand: "image import",
			wantOptions: imageImportOptions{Image: "example/controller:v2", Namespace: "other-system", Timeout: "9m", SkipBuild: true, SkipDeploy: true},
		},
		{
			name:        "image publish",
			args:        []string{"image", "publish", "--tag", "0.2.0", "--repository", "ghcr.io/example/controller", "--namespace", "other-system", "--timeout", "9m", "--skip-build", "--skip-push", "--skip-bump", "--skip-sync"},
			wantCommand: "image publish",
			wantOptions: imagePublishOptions{Repository: "ghcr.io/example/controller", Tag: "0.2.0", Namespace: "other-system", Timeout: "9m", SkipBuild: true, SkipPush: true, SkipBump: true, SkipSync: true},
		},
		{
			name:        "fixture prepare",
			args:        []string{"fixture", "prepare", "--kind", "http_api_fixture", "--tag", "0.2.0", "--namespace", "other-system", "--timeout", "3m", "--skip-build", "--skip-import", "--skip-controller-env"},
			wantCommand: "fixture prepare",
			wantOptions: fixturePrepareOptions{Kind: "http_api_fixture", Tag: "0.2.0", Namespace: "other-system", Timeout: "3m", SkipBuild: true, SkipImport: true, SkipControllerEnv: true},
		},
		{
			name:        "migrate",
			args:        []string{"postgres", "migrate", "--runner-id", runnerID, "--image", "example/runner:v2", "--namespace", "other-system", "--timeout", "8m"},
			wantCommand: "postgres migrate",
			wantOptions: postgresMigrateOptions{RunnerID: runnerID, Image: "example/runner:v2", Namespace: "other-system", Timeout: "8m"},
		},
		{
			name:        "verify privileges",
			args:        []string{"postgres", "verify-privileges", "--image", "example/postgres:17", "--namespace", "other-system", "--timeout", "7m"},
			wantCommand: "postgres verify-privileges",
			wantOptions: postgresVerifyOptions{Image: "example/postgres:17", Namespace: "other-system", Timeout: "7m"},
		},
		{
			name:        "backup",
			args:        []string{"postgres", "backup", "--namespace", "other-system", "--timeout", "20m"},
			wantCommand: "postgres backup",
			wantOptions: postgresBackupOptions{Namespace: "other-system", Timeout: "20m"},
		},
		{
			name:        "restore",
			args:        []string{"postgres", "restore-drill", "--namespace", "other-system", "--timeout", "30m", "--evidence-dir", "/tmp/evidence"},
			wantCommand: "postgres restore-drill",
			wantOptions: postgresRestoreOptions{Namespace: "other-system", Timeout: "30m", EvidenceDir: "/tmp/evidence"},
		},
		{
			name:        "image verify",
			args:        []string{"image", "verify", "--tag", "0.1.1", "--digest", "sha256:" + strings.Repeat("a", 64), "--timeout", "90s"},
			wantCommand: "image verify",
			wantOptions: imageVerifyOptions{Repository: opsimage.DefaultRepository, Tag: "0.1.1", Digest: "sha256:" + strings.Repeat("a", 64), Namespace: "sandtrap-system", Timeout: "90s"},
		},
		{
			name:        "collector check-endpoints",
			args:        []string{"collector", "check-endpoints", "--budget", "45s"},
			wantCommand: "collector check-endpoints",
			wantOptions: collectorCheckOptions{Namespace: "sandtrap-system", Budget: "45s"},
		},
		{
			name:        "telemetry smoke flags",
			args:        []string{"telemetry", "smoke", "--controller-url", "http://127.0.0.1:9999", "--timeout", "90s", "--keep"},
			wantCommand: "telemetry smoke",
			wantOptions: telemetrySmokeOptions{ControllerURL: "http://127.0.0.1:9999", Timeout: "90s", Keep: true},
		},
		{
			name:        "bootstrap",
			args:        []string{"bootstrap", "--backup-confirmed", "--yes", "--skip-controller", "--skip-argocd-apps"},
			wantCommand: "bootstrap",
			wantOptions: bootstrapOptions{
				BackupConfirmed: true, AssumeYes: true, SkipController: true, SkipArgoCDApps: true,
				OriginalArgs: []string{"--backup-confirmed", "--yes", "--skip-controller", "--skip-argocd-apps"},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			state := &dispatchState{}
			if code := run(test.args, fakeDependencies(state)); code != 0 {
				t.Fatalf("run() = %d, want 0", code)
			}
			if state.command != test.wantCommand {
				t.Fatalf("command = %q, want %q", state.command, test.wantCommand)
			}
			if !reflect.DeepEqual(state.options, test.wantOptions) {
				t.Fatalf("options = %#v, want %#v", state.options, test.wantOptions)
			}
		})
	}
}

func TestDefaultValuesMatchScripts(t *testing.T) {
	runnerID := "sha256:" + strings.Repeat("b", 64)
	tests := []struct {
		args []string
		want any
	}{
		{
			args: []string{"image", "import"},
			want: imageImportOptions{Image: defaultControllerImage, Namespace: defaultNamespace, Timeout: "2m"},
		},
		{
			args: []string{"postgres", "migrate", "--runner-id", runnerID},
			want: postgresMigrateOptions{RunnerID: runnerID, Image: defaultControllerImage, Namespace: defaultNamespace, Timeout: "3m"},
		},
		{
			args: []string{"postgres", "verify-privileges"},
			want: postgresVerifyOptions{Image: defaultPostgresImage, Namespace: defaultNamespace, Timeout: "3m"},
		},
		{
			args: []string{"postgres", "backup"},
			want: postgresBackupOptions{Namespace: defaultNamespace, Timeout: "10m"},
		},
		{
			args: []string{"telemetry", "smoke"},
			want: telemetrySmokeOptions{Timeout: "3m"},
		},
		{
			args: []string{"postgres", "restore-drill"},
			want: postgresRestoreOptions{
				Namespace: defaultNamespace, Timeout: "15m",
				EvidenceDir: "/repo/docs/operations/postgres-restore-drills",
			},
		},
	}
	for _, test := range tests {
		state := &dispatchState{}
		if code := run(test.args, fakeDependencies(state)); code != 0 {
			t.Fatalf("run(%v) = %d, want 0", test.args, code)
		}
		if !reflect.DeepEqual(state.options, test.want) {
			t.Errorf("run(%v) options = %#v, want %#v", test.args, state.options, test.want)
		}
	}
}

func TestInvalidArgumentsReturnUsageExitCode(t *testing.T) {
	runnerID := "sha256:" + strings.Repeat("c", 64)
	tests := [][]string{
		{"host"},
		{"host", "unknown"},
		{"host", "preflight", "extra"},
		{"secrets"},
		{"secrets", "unknown"},
		{"secrets", "gen-password", "zero", "extra"},
		{"secrets", "gen-password", "0"},
		{"image"},
		{"image", "unknown"},
		{"image", "import", "--image", "bad image"},
		{"image", "import", "--namespace", "Bad"},
		{"image", "import", "--timeout", "soon"},
		{"image", "import", "extra"},
		{"postgres"},
		{"postgres", "unknown"},
		{"postgres", "migrate"},
		{"postgres", "migrate", "--runner-id", "latest"},
		{"postgres", "migrate", "--runner-id", runnerID, "extra"},
		{"postgres", "verify-privileges", "extra"},
		{"postgres", "backup", "--namespace", "Bad"},
		{"postgres", "backup", "--timeout", "0m"},
		{"postgres", "restore-drill", "--evidence-dir="},
		{"image", "verify"},
		{"image", "verify", "--tag", "0.1.1"},
		{"image", "verify", "--tag", "0.1.1", "--digest", "sha256:abc"},
		{"image", "verify", "--tag", "0.1.1", "--digest", "sha256:" + strings.Repeat("a", 64), "extra"},
		{"collector"},
		{"collector", "unknown"},
		{"collector", "check-endpoints", "--budget", "soon"},
		{"collector", "check-endpoints", "extra"},
		{"telemetry"},
		{"telemetry", "unknown"},
		{"telemetry", "smoke", "extra"},
		{"telemetry", "smoke", "--timeout", "soon"},
		{"telemetry", "smoke", "--unknown"},
		{"bootstrap", "extra"},
		{"bootstrap", "--unknown"},
	}
	for _, args := range tests {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			if code := run(args, fakeDependencies(&dispatchState{})); code != 2 {
				t.Fatalf("run(%v) = %d, want 2", args, code)
			}
		})
	}
}

func TestCommandHelpReturnsSuccessWithoutDispatch(t *testing.T) {
	tests := [][]string{
		{"host", "preflight", "--help"},
		{"secrets", "gen-password", "--help"},
		{"image", "import", "--help"},
		{"postgres", "migrate", "--help"},
		{"postgres", "verify-privileges", "--help"},
		{"postgres", "backup", "--help"},
		{"postgres", "restore-drill", "--help"},
		{"telemetry", "smoke", "--help"},
		{"telemetry", "--help"},
		{"bootstrap", "--help"},
	}
	for _, args := range tests {
		state := &dispatchState{}
		if code := run(args, fakeDependencies(state)); code != 0 {
			t.Errorf("run(%v) = %d, want 0", args, code)
		}
		if state.command != "" {
			t.Errorf("run(%v) dispatched %q", args, state.command)
		}
	}
}

func TestOperationFailureReturnsOne(t *testing.T) {
	deps := fakeDependencies(&dispatchState{})
	deps.preflight = func(context.Context) error { return errors.New("host unavailable") }
	var stderr bytes.Buffer
	deps.stderr = &stderr

	if code := run([]string{"host", "preflight"}, deps); code != 1 {
		t.Fatalf("run() = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "host unavailable") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestPasswordGenerationFailureReturnsOne(t *testing.T) {
	deps := fakeDependencies(&dispatchState{})
	deps.generatePassword = func(int) (string, error) { return "", errors.New("random source failed") }
	if code := run([]string{"secrets", "gen-password"}, deps); code != 1 {
		t.Fatalf("run() = %d, want 1", code)
	}
}

func TestBootstrapCancellationReturnsSuccessWithoutFailure(t *testing.T) {
	deps := fakeDependencies(&dispatchState{})
	deps.bootstrap = func(context.Context, bootstrapOptions) error {
		return opsbootstrap.ErrCancelled
	}
	var stderr bytes.Buffer
	deps.stderr = &stderr
	if code := run([]string{"bootstrap", "--backup-confirmed"}, deps); code != 0 {
		t.Fatalf("run() = %d, want 0", code)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestLiveDependenciesWireRequiredBoundaries(t *testing.T) {
	deps := liveDependencies(io.Discard, io.Discard)
	values := []any{
		deps.preflight,
		deps.installK3s,
		deps.ensureWSLDockerMount,
		deps.generatePassword,
		deps.imageImport,
		deps.postgresMigrate,
		deps.postgresVerifyPrivileges,
		deps.postgresBackup,
		deps.postgresRestoreDrill,
		deps.telemetrySmoke,
		deps.bootstrap,
	}
	for i, value := range values {
		if value == nil {
			t.Fatalf("dependency %d is nil", i)
		}
	}
	if deps.root == "" {
		t.Fatal("repository root is empty")
	}
}

func TestTelemetrySmokeFailureReturnsOne(t *testing.T) {
	deps := fakeDependencies(&dispatchState{})
	deps.telemetrySmoke = func(context.Context, telemetrySmokeOptions) error { return errors.New("one or more signals failed") }
	var stderr bytes.Buffer
	deps.stderr = &stderr
	if code := run([]string{"telemetry", "smoke"}, deps); code != 1 {
		t.Fatalf("run() = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "telemetry smoke failed") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

// A gate that does not pass exits 1. A bad argument exits 2 and runs nothing.
func TestGateCommandsExitCodes(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	for _, args := range [][]string{
		{"image", "verify", "--tag", "0.1.1", "--digest", digest},
		{"collector", "check-endpoints"},
	} {
		deps := fakeDependencies(&dispatchState{})
		deps.imageVerify = func(context.Context, imageVerifyOptions) error { return gate.ErrGateFailed }
		deps.collectorCheckEndpoints = func(context.Context, collectorCheckOptions) error { return gate.ErrBudgetExhausted }
		if code := run(args, deps); code != 1 {
			t.Errorf("run(%v) with a failing gate = %d, want 1", args, code)
		}
		state := &dispatchState{}
		if code := run(append(args, "--help"), fakeDependencies(state)); code != 0 || state.command != "" {
			t.Errorf("run(%v --help) = %d, dispatched %q", args, code, state.command)
		}
	}
	for _, args := range [][]string{
		{"image", "verify", "--tag", "0.1.1", "--digest", "sha256:PASTE_THE_64_HEX_CHARACTERS"},
		{"image", "verify", "--tag", "0.1.1", "--digest", digest, "--timeout", "0s"},
		{"collector", "check-endpoints", "--budget", "0s"},
		{"collector", "check-endpoints", "--namespace", "Bad"},
	} {
		state := &dispatchState{}
		if code := run(args, fakeDependencies(state)); code != 2 || state.command != "" {
			t.Errorf("run(%v) = %d, dispatched %q; want 2 and nothing", args, code, state.command)
		}
	}
}
