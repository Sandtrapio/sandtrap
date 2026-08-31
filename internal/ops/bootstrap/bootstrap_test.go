package bootstrap

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sandtrap/platform/internal/ops/argocd"
	"github.com/sandtrap/platform/internal/ops/ghcr"
	"github.com/sandtrap/platform/internal/ops/host"
	opsimage "github.com/sandtrap/platform/internal/ops/image"
	"github.com/sandtrap/platform/internal/ops/opexec"
	opspostgres "github.com/sandtrap/platform/internal/ops/postgres"
)

type memoryFS struct {
	files map[string][]byte
}

type staticFacts struct {
	facts host.HostFacts
	err   error
}

func (f staticFacts) Read(context.Context, string) (host.HostFacts, error) {
	return f.facts, f.err
}

func (f *memoryFS) ReadFile(name string) ([]byte, error) {
	content, ok := f.files[name]
	if !ok {
		return nil, os.ErrNotExist
	}
	return append([]byte(nil), content...), nil
}

func (f *memoryFS) WriteFile(name string, data []byte, _ os.FileMode) error {
	if f.files == nil {
		f.files = make(map[string][]byte)
	}
	f.files[name] = append([]byte(nil), data...)
	return nil
}

func (f *memoryFS) MkdirAll(string, os.FileMode) error { return nil }
func (f *memoryFS) LookPath(file string) (string, error) {
	return "/usr/bin/" + file, nil
}

func ubuntuFS(extra map[string][]byte) *memoryFS {
	files := map[string][]byte{
		"/etc/os-release": []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\nPRETTY_NAME=\"Ubuntu 24.04 LTS\"\n"),
	}
	for path, content := range extra {
		files[path] = content
	}
	return &memoryFS{files: files}
}

func key(name string, args ...string) string {
	return strings.TrimSpace(name + " " + strings.Join(args, " "))
}

func encoded(value string) []byte {
	return []byte(base64.StdEncoding.EncodeToString([]byte(value)))
}

func TestRunRefusesWithoutBackupConfirmation(t *testing.T) {
	var stderr bytes.Buffer
	err := Run(context.Background(), Options{
		Root: t.TempDir(), Stderr: &stderr,
	})
	if err == nil {
		t.Fatal("Run() succeeded without backup confirmation")
	}
	want := "Refusing to continue until host backups for /var/lib/rancher/k3s are confirmed.\n" +
		"Re-run with --backup-confirmed after verifying the host backup configuration.\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestRunRejectsUnsupportedHosts(t *testing.T) {
	tests := []struct {
		name string
		fs   host.FS
		want string
	}{
		{
			name: "missing os release",
			fs:   &memoryFS{files: map[string][]byte{}},
			want: "dedicated Ubuntu 24.04 host",
		},
		{
			name: "wrong distribution",
			fs: &memoryFS{files: map[string][]byte{
				"/etc/os-release": []byte("ID=debian\nVERSION_ID=13\nPRETTY_NAME=\"Debian 13\"\n"),
			}},
			want: "Detected: Debian 13.",
		},
		{
			name: "wrong Ubuntu version without pretty name",
			fs: &memoryFS{files: map[string][]byte{
				"/etc/os-release": []byte("ID=ubuntu\nVERSION_ID=22.04\n"),
			}},
			want: "Detected: unknown.",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stderr bytes.Buffer
			err := Run(context.Background(), Options{
				Root: t.TempDir(), FS: test.fs, BackupConfirmed: true,
				Stderr: &stderr,
			})
			if err == nil {
				t.Fatal("Run() succeeded on unsupported host")
			}
			if !strings.Contains(stderr.String(), test.want) {
				t.Fatalf("stderr = %q, want containing %q", stderr.String(), test.want)
			}
		})
	}
}

func TestRunCancellationStopsBeforePreflight(t *testing.T) {
	var stdout bytes.Buffer
	preflightCalled := false
	err := Run(context.Background(), Options{
		Runner: &opexec.FakeRunner{}, Root: t.TempDir(), FS: ubuntuFS(nil),
		BackupConfirmed: true, Stdin: strings.NewReader("n\n"), Stdout: &stdout,
		Preflight: func(context.Context) error {
			preflightCalled = true
			return nil
		},
	})
	if !errors.Is(err, ErrCancelled) {
		t.Fatalf("Run() error = %v, want ErrCancelled", err)
	}
	if preflightCalled {
		t.Fatal("preflight ran after cancellation")
	}
	if !strings.Contains(stdout.String(), "Cancelled.") {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestRunAssumeYesHappyPath(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "infra"), 0o755); err != nil {
		t.Fatal(err)
	}
	roleSQLPath := filepath.Join(root, "deploy", "postgres", "role-contract.sql")
	fs := ubuntuFS(map[string][]byte{roleSQLPath: []byte("SELECT 'role contract';\n")})
	if err := os.WriteFile(filepath.Join(root, "infra", planFile), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	roleSecrets := []string{migratorSecret, controllerRoleSecret, backupSecret}
	runResults := map[string]error{
		key("kubectl", "get", "namespace", namespace): errors.New("not found"),
	}
	outputs := map[string]opexec.OutputResult{
		key("kubectl", "-n", namespace, "get", "pods",
			"-l", primaryInstanceLabels,
			"--field-selector=status.phase=Running",
			"-o", `jsonpath={range .items[*]}{.metadata.name}{"\t"}{.status.containerStatuses[0].ready}{"\n"}{end}`): {
			Data: []byte("postgres-primary-1\ttrue\n"),
		},
		key("kubectl", "-n", namespace, "get", "secret", emergencySecret,
			"-o", "jsonpath={.data.username}"): {Data: encoded("postgres")},
		key("kubectl", "-n", namespace, "get", "secret", emergencySecret,
			"-o", "jsonpath={.data.password}"): {Data: encoded(`emergency:pass\word`)},
		key("kubectl", "-n", namespace, "get", "secret", controllerRoleSecret,
			"-o", "jsonpath={.data.password}"): {Data: encoded(strings.Repeat("c", 32))},
		key("docker", "image", "inspect", "--format", "{{.Id}}", controllerImage): {
			Data: []byte("sha256:" + strings.Repeat("a", 64) + "\n"),
		},
		key("kubectl", "-n", namespace, "create", "secret", "generic", controllerSecret,
			"--from-file=url="+filepath.Join(root, "work", "controller.url"),
			"--dry-run=client", "-o", "yaml"): {Data: []byte("kind: Secret\n")},
	}
	runResults[key("kubectl", "-n", namespace, "get", "secret", otelPlatformSecret)] = errors.New("not found")
	outputs[key("kubectl", "-n", namespace, "create", "secret", "generic", otelPlatformSecret,
		"--from-file=token="+filepath.Join(root, "work", otelPlatformSecret+".token"),
		"--dry-run=client", "-o", "yaml")] = opexec.OutputResult{Data: []byte("kind: Secret\n")}
	for _, secretName := range roleSecrets {
		runResults[key("kubectl", "-n", namespace, "get", "secret", secretName)] = errors.New("not found")
		outputs[key("kubectl", "-n", namespace, "create", "secret", "generic", secretName,
			"--type=kubernetes.io/basic-auth",
			"--from-literal=username="+map[string]string{
				migratorSecret: migratorRole, controllerRoleSecret: controllerRole, backupSecret: backupRole,
			}[secretName],
			"--from-file=password="+filepath.Join(root, "work", secretName+".password"),
			"--dry-run=client", "-o", "yaml")] = opexec.OutputResult{Data: []byte("kind: Secret\n")}
	}
	runner := &opexec.FakeRunner{
		RunResults: runResults, Outputs: outputs, StdinCapture: true,
	}

	var steps []string
	var publishOptions []opsimage.PublishOptions
	mkdirTemp := func(_ string, pattern string) (string, error) {
		path := filepath.Join(root, "tofu")
		if strings.HasPrefix(pattern, "sandtrap-db-secrets") {
			path = filepath.Join(root, "work")
		}
		return path, os.Mkdir(path, 0o700)
	}
	var stdout bytes.Buffer
	err := Run(context.Background(), Options{
		Runner: runner, Root: root, FS: fs, BackupConfirmed: true, AssumeYes: true,
		Stdout: &stdout, Stderr: io.Discard, IsReadable: func(string) bool { return true },
		MkdirTemp: mkdirTemp,
		GeneratePassword: func(length int) (string, error) {
			if length != 32 {
				t.Fatalf("GeneratePassword length = %d", length)
			}
			return strings.Repeat("p", length), nil
		},
		Preflight: func(context.Context) error {
			steps = append(steps, "preflight")
			return nil
		},
		InstallK3s: func(context.Context) error {
			steps = append(steps, "install")
			return nil
		},
		Publish: func(_ context.Context, opts opsimage.PublishOptions) error {
			steps = append(steps, "publish")
			publishOptions = append(publishOptions, opts)
			return nil
		},
		EnsureGHCRSecret: func(context.Context, ghcr.EnsurePullSecretOptions) error {
			steps = append(steps, "ghcr-secret")
			return nil
		},
		ApplyArgoCD: func(context.Context, argocd.ApplyRootOptions) error {
			steps = append(steps, "argocd")
			return nil
		},
		Migrate: func(_ context.Context, opts opspostgres.MigrateOptions) error {
			steps = append(steps, "migrate")
			if opts.RunnerID != "sha256:"+strings.Repeat("a", 64) {
				t.Fatalf("RunnerID = %q", opts.RunnerID)
			}
			return nil
		},
		VerifyPrivileges: func(context.Context, opspostgres.VerifyPrivilegesOptions) error {
			steps = append(steps, "verify")
			return nil
		},
		Backup: func(context.Context, opspostgres.BackupOptions) error {
			steps = append(steps, "backup")
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"preflight", "ghcr-secret", "publish", "migrate", "verify", "backup", "argocd"}; !reflect.DeepEqual(steps, want) {
		t.Fatalf("steps = %v, want %v", steps, want)
	}
	if len(publishOptions) != 1 || !publishOptions[0].SkipSync || !publishOptions[0].SkipBump {
		t.Fatalf("publish options = %#v", publishOptions)
	}
	if !strings.Contains(stdout.String(), "Sandtrap foundation is deployed.") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	for _, path := range []string{
		filepath.Join(root, "tofu"),
		filepath.Join(root, "work"),
		filepath.Join(root, "infra", planFile),
	} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("cleanup left %s: %v", path, err)
		}
	}
	var sawRoleSQL, sawEscapedPGPass, sawControllerURL bool
	for _, command := range runner.Commands {
		if strings.Contains(command.Stdin, "SELECT 'role contract'") {
			sawRoleSQL = true
		}
		if strings.Contains(command.Stdin, `postgres:emergency\:pass\\word`) {
			sawEscapedPGPass = true
		}
		if command.Name == "kubectl" && reflect.DeepEqual(command.Args, []string{"apply", "-f", "-"}) &&
			strings.Contains(command.Stdin, "kind: Secret") {
			sawControllerURL = true
		}
	}
	if !sawRoleSQL || !sawEscapedPGPass || !sawControllerURL {
		t.Fatalf("captured commands missing SQL=%t pgpass=%t applied secret=%t", sawRoleSQL, sawEscapedPGPass, sawControllerURL)
	}
}

func TestRunKubeconfigReexecsWithUpdatedGroup(t *testing.T) {
	runner := &opexec.FakeRunner{Look: map[string]string{"sudo": "/usr/bin/sudo"}}
	var gotRoot string
	var gotArgs []string
	err := Run(context.Background(), Options{
		Runner: runner, Root: t.TempDir(), FS: ubuntuFS(nil),
		EUID: 1000, CurrentUser: "operator", BackupConfirmed: true, AssumeYes: true,
		OriginalArgs: []string{"--backup-confirmed", "--yes"},
		Preflight:    func(context.Context) error { return nil },
		IsReadable:   func(string) bool { return false },
		Reexec: func(_ context.Context, root string, args []string) error {
			gotRoot = root
			gotArgs = append([]string(nil), args...)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotRoot == "" || !reflect.DeepEqual(gotArgs, []string{"--backup-confirmed", "--yes"}) {
		t.Fatalf("reexec root=%q args=%v", gotRoot, gotArgs)
	}
	for _, args := range [][]string{
		{"groupadd", "--force", "--system", "k3s"},
		{"usermod", "-aG", "k3s", "operator"},
		{"chgrp", "k3s", kubeconfigPath},
		{"chmod", "640", kubeconfigPath},
	} {
		found := false
		for _, command := range runner.Commands {
			if command.Name == "sudo" && reflect.DeepEqual(command.Args, args) {
				found = true
			}
		}
		if !found {
			t.Errorf("missing sudo %v in %#v", args, runner.Commands)
		}
	}
}

func TestRunRejectsUnreadableKubeconfigAfterRefresh(t *testing.T) {
	var stderr bytes.Buffer
	err := Run(context.Background(), Options{
		Runner: &opexec.FakeRunner{}, Root: t.TempDir(), FS: ubuntuFS(nil),
		BackupConfirmed: true, AssumeYes: true, GroupRefreshed: true,
		Preflight:  func(context.Context) error { return nil },
		IsReadable: func(string) bool { return false }, Stderr: &stderr,
	})
	if err == nil || !strings.Contains(stderr.String(), "Cannot read "+kubeconfigPath) {
		t.Fatalf("error = %v, stderr = %q", err, stderr.String())
	}
}

func TestEnsureRoleSecretReusesValidSecret(t *testing.T) {
	password := strings.Repeat("A", 24)
	runner := &opexec.FakeRunner{Outputs: map[string]opexec.OutputResult{
		key("kubectl", "-n", namespace, "get", "secret", migratorSecret,
			"-o", "jsonpath={.data.username}"): {Data: encoded(migratorRole)},
		key("kubectl", "-n", namespace, "get", "secret", migratorSecret,
			"-o", "jsonpath={.type}"): {Data: []byte("kubernetes.io/basic-auth")},
		key("kubectl", "-n", namespace, "get", "secret", migratorSecret,
			"-o", "jsonpath={.data.password}"): {Data: encoded(password)},
	}}
	generated := false
	w, err := newWorkflow(Options{
		Runner: runner, Root: t.TempDir(), FS: ubuntuFS(nil),
		GeneratePassword: func(int) (string, error) {
			generated = true
			return "", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.ensureRoleSecret(context.Background(), migratorSecret, migratorRole); err != nil {
		t.Fatal(err)
	}
	if generated {
		t.Fatal("valid existing Secret was rotated")
	}
	last := runner.Commands[len(runner.Commands)-1]
	if last.Name != "kubectl" || !reflect.DeepEqual(last.Args, []string{
		"-n", namespace, "label", "secret", migratorSecret, "cnpg.io/reload=true", "--overwrite",
	}) {
		t.Fatalf("last command = %#v", last)
	}
}

func TestEnsureRoleSecretCreatesMissingSecret(t *testing.T) {
	workDir := t.TempDir()
	runner := &opexec.FakeRunner{
		RunResults: map[string]error{
			key("kubectl", "-n", namespace, "get", "secret", backupSecret): errors.New("not found"),
		},
		Outputs: map[string]opexec.OutputResult{
			key("kubectl", "-n", namespace, "create", "secret", "generic", backupSecret,
				"--type=kubernetes.io/basic-auth",
				"--from-literal=username="+backupRole,
				"--from-file=password="+filepath.Join(workDir, backupSecret+".password"),
				"--dry-run=client", "-o", "yaml"): {Data: []byte("kind: Secret\n")},
		},
		StdinCapture: true,
	}
	w, err := newWorkflow(Options{
		Runner: runner, Root: t.TempDir(), FS: ubuntuFS(nil),
		GeneratePassword: func(length int) (string, error) {
			return strings.Repeat("z", length), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	w.secretWorkDir = workDir
	if err := w.ensureRoleSecret(context.Background(), backupSecret, backupRole); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(workDir, backupSecret+".password")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("password file remains: %v", err)
	}
	foundManifest := false
	for _, command := range runner.Commands {
		if command.Name == "kubectl" && reflect.DeepEqual(command.Args, []string{"apply", "-f", "-"}) {
			foundManifest = command.Stdin == "kind: Secret\n"
		}
	}
	if !foundManifest {
		t.Fatalf("Secret manifest was not piped to apply: %#v", runner.Commands)
	}
}

func TestEnsureOTelPlatformAuthSecretReusesValidSecret(t *testing.T) {
	token := strings.Repeat("v", 32)
	runner := &opexec.FakeRunner{Outputs: map[string]opexec.OutputResult{
		key("kubectl", "-n", namespace, "get", "secret", otelPlatformSecret,
			"-o", "jsonpath={.data.token}"): {Data: encoded(token)},
	}}
	generated := false
	w, err := newWorkflow(Options{
		Runner: runner, Root: t.TempDir(), FS: ubuntuFS(nil),
		GeneratePassword: func(int) (string, error) {
			generated = true
			return "", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.ensureOTelPlatformAuthSecret(context.Background()); err != nil {
		t.Fatal(err)
	}
	if generated {
		t.Fatal("valid existing Secret was rotated")
	}
}

func TestEnsureOTelPlatformAuthSecretRejectsInvalidToken(t *testing.T) {
	runner := &opexec.FakeRunner{Outputs: map[string]opexec.OutputResult{
		key("kubectl", "-n", namespace, "get", "secret", otelPlatformSecret,
			"-o", "jsonpath={.data.token}"): {Data: encoded("short")},
	}}
	w, err := newWorkflow(Options{
		Runner: runner, Root: t.TempDir(), FS: ubuntuFS(nil), Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = w.ensureOTelPlatformAuthSecret(context.Background())
	if err == nil || !strings.Contains(err.Error(), "platform auth contract") {
		t.Fatalf("error = %v, want platform auth contract failure", err)
	}
}

func TestEnsureOTelPlatformAuthSecretGeneratePasswordError(t *testing.T) {
	runner := &opexec.FakeRunner{
		RunResults: map[string]error{
			key("kubectl", "-n", namespace, "get", "secret", otelPlatformSecret): errors.New("not found"),
		},
	}
	w, err := newWorkflow(Options{
		Runner: runner, Root: t.TempDir(), FS: ubuntuFS(nil),
		GeneratePassword: func(int) (string, error) {
			return "", errors.New("entropy exhausted")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = w.ensureOTelPlatformAuthSecret(context.Background())
	if err == nil || !strings.Contains(err.Error(), "generate token") {
		t.Fatalf("error = %v, want generate token failure", err)
	}
}

func TestHostReachableIP(t *testing.T) {
	tests := []struct {
		name   string
		output opexec.OutputResult
		want   string
	}{
		{
			name:   "command error",
			output: opexec.OutputResult{Err: errors.New("hostname failed")},
			want:   "<host-ip>",
		},
		{
			name:   "empty output",
			output: opexec.OutputResult{Data: []byte("  \n")},
			want:   "<host-ip>",
		},
		{
			name:   "first address",
			output: opexec.OutputResult{Data: []byte("192.0.2.10 192.0.2.11\n")},
			want:   "192.0.2.10",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := &opexec.FakeRunner{Outputs: map[string]opexec.OutputResult{
				key("hostname", "-I"): test.output,
			}}
			w, err := newWorkflow(Options{
				Runner: runner, Root: t.TempDir(), FS: ubuntuFS(nil),
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := w.hostReachableIP(context.Background()); got != test.want {
				t.Fatalf("hostReachableIP() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestEnsureOTelPlatformAuthSecretCreatesMissingSecret(t *testing.T) {
	workDir := t.TempDir()
	runner := &opexec.FakeRunner{
		RunResults: map[string]error{
			key("kubectl", "-n", namespace, "get", "secret", otelPlatformSecret): errors.New("not found"),
		},
		Outputs: map[string]opexec.OutputResult{
			key("kubectl", "-n", namespace, "create", "secret", "generic", otelPlatformSecret,
				"--from-file=token="+filepath.Join(workDir, otelPlatformSecret+".token"),
				"--dry-run=client", "-o", "yaml"): {Data: []byte("kind: Secret\n")},
		},
		StdinCapture: true,
	}
	w, err := newWorkflow(Options{
		Runner: runner, Root: t.TempDir(), FS: ubuntuFS(nil),
		GeneratePassword: func(length int) (string, error) {
			return strings.Repeat("t", length), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	w.secretWorkDir = workDir
	if err := w.ensureOTelPlatformAuthSecret(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureRoleSecretRejectsInvalidExistingSecrets(t *testing.T) {
	tests := []struct {
		name     string
		username string
		kind     string
		password string
		want     string
	}{
		{
			name: "username", username: controllerRole, kind: "kubernetes.io/basic-auth",
			password: strings.Repeat("a", 24), want: "username mismatch",
		},
		{
			name: "type", username: migratorRole, kind: "Opaque",
			password: strings.Repeat("a", 24), want: "credential contract",
		},
		{
			name: "password", username: migratorRole, kind: "kubernetes.io/basic-auth",
			password: "short", want: "credential contract",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := &opexec.FakeRunner{Outputs: map[string]opexec.OutputResult{
				key("kubectl", "-n", namespace, "get", "secret", migratorSecret,
					"-o", "jsonpath={.data.username}"): {Data: encoded(test.username)},
				key("kubectl", "-n", namespace, "get", "secret", migratorSecret,
					"-o", "jsonpath={.type}"): {Data: []byte(test.kind)},
				key("kubectl", "-n", namespace, "get", "secret", migratorSecret,
					"-o", "jsonpath={.data.password}"): {Data: encoded(test.password)},
			}}
			w, err := newWorkflow(Options{
				Runner: runner, Root: t.TempDir(), FS: ubuntuFS(nil), Stderr: io.Discard,
			})
			if err != nil {
				t.Fatal(err)
			}
			err = w.ensureRoleSecret(context.Background(), migratorSecret, migratorRole)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want containing %q", err, test.want)
			}
		})
	}
}

func TestHelpers(t *testing.T) {
	if got := escapePGPass(`a:b\c`); got != `a\:b\\c` {
		t.Fatalf("escapePGPass() = %q", got)
	}
	if got := shellQuote("it's"); got != `'it'"'"'s'` {
		t.Fatalf("shellQuote() = %q", got)
	}
	release := parseOSRelease("# comment\nID = ignored\nID=ubuntu\nVERSION_ID='24.04'\nmalformed\n")
	if release["ID"] != "ubuntu" || release["VERSION_ID"] != "24.04" {
		t.Fatalf("parseOSRelease() = %#v", release)
	}

	path := filepath.Join(t.TempDir(), "readable")
	if isReadable(path) {
		t.Fatal("missing path is readable")
	}
	if err := os.WriteFile(path, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !isReadable(path) {
		t.Fatal("regular file is not readable")
	}

	t.Setenv("BOOTSTRAP_TEST_ENV", "before")
	restore, err := setEnvironment("BOOTSTRAP_TEST_ENV", "during")
	if err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("BOOTSTRAP_TEST_ENV"); got != "during" {
		t.Fatalf("environment = %q", got)
	}
	restore()
	if got := os.Getenv("BOOTSTRAP_TEST_ENV"); got != "before" {
		t.Fatalf("restored environment = %q", got)
	}
}

func TestDefaultStepFunctions(t *testing.T) {
	t.Run("preflight", func(t *testing.T) {
		w, err := newWorkflow(Options{
			Runner: &opexec.FakeRunner{}, Root: t.TempDir(), FS: ubuntuFS(nil),
			Facts: staticFacts{facts: host.HostFacts{
				OSRelease: map[string]string{"ID": "ubuntu", "VERSION_ID": "24.04"},
				Nproc:     4, MemTotal: 16 * 1024 * 1024, DiskFree: 250 * 1024 * 1024,
				DataPath: "/data", HasCurl: true,
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := w.opts.Preflight(context.Background()); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("privileged install", func(t *testing.T) {
		runner := &opexec.FakeRunner{}
		w, err := newWorkflow(Options{
			Runner: runner, Root: t.TempDir(), FS: ubuntuFS(nil), EUID: 1000,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := w.opts.InstallK3s(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(runner.Commands) != 1 || runner.Commands[0].Name != "sudo" ||
			!reflect.DeepEqual(runner.Commands[0].Args[1:], []string{"host", "install-k3s"}) {
			t.Fatalf("commands = %#v", runner.Commands)
		}
	})
}

func TestAdoptNamespace(t *testing.T) {
	tests := []struct {
		name       string
		state      []byte
		stateErr   error
		wantImport bool
	}{
		{
			name:  "already in state",
			state: []byte("helm_release.cloudnative_pg\nkubernetes_namespace_v1.platform\n"),
		},
		{
			name:       "missing from state",
			state:      []byte("helm_release.cloudnative_pg\n"),
			wantImport: true,
		},
		{
			name:       "state command fails",
			stateErr:   errors.New("state unavailable"),
			wantImport: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := &opexec.FakeRunner{Outputs: map[string]opexec.OutputResult{
				key("tofu", "state", "list"): {Data: test.state},
			}, RunResults: map[string]error{
				key("tofu", "state", "list"): test.stateErr,
			}}
			w, err := newWorkflow(Options{
				Runner: runner, Root: t.TempDir(), FS: ubuntuFS(nil), Stdout: io.Discard,
			})
			if err != nil {
				t.Fatal(err)
			}
			w.tofuConfigDir = t.TempDir()
			if err := w.adoptNamespace(context.Background()); err != nil {
				t.Fatal(err)
			}
			imported := false
			for _, command := range runner.Commands {
				if command.Name == "tofu" && reflect.DeepEqual(command.Args, []string{
					"import", "kubernetes_namespace_v1.platform", namespace,
				}) {
					imported = true
				}
			}
			if imported != test.wantImport {
				t.Fatalf("imported = %t, want %t; commands %#v", imported, test.wantImport, runner.Commands)
			}
		})
	}
}

func TestDefaultReexecBuildsGroupUpdatedCommand(t *testing.T) {
	runner := &opexec.FakeRunner{}
	w, err := newWorkflow(Options{
		Runner: runner, Root: filepath.Join(t.TempDir(), "repo with space"), FS: ubuntuFS(nil),
		Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.reexec(context.Background(), w.root, []string{"--backup-confirmed", "quote'value"}); err != nil {
		t.Fatal(err)
	}
	if len(runner.Commands) != 1 {
		t.Fatalf("commands = %#v", runner.Commands)
	}
	command := runner.Commands[0]
	if command.Name != "sg" || len(command.Args) != 3 || command.Args[0] != "k3s" || command.Args[1] != "-c" {
		t.Fatalf("command = %#v", command)
	}
	for _, fragment := range []string{"SANDTRAP_K3S_GROUP_REFRESHED=1", "bootstrap", "--backup-confirmed", `'quote'"'"'value'`} {
		if !strings.Contains(command.Args[2], fragment) {
			t.Errorf("shell command %q does not contain %q", command.Args[2], fragment)
		}
	}
}

func TestRunReportsPrerequisiteAndStepFailures(t *testing.T) {
	tests := []struct {
		name string
		opts func() Options
		want string
	}{
		{
			name: "sudo missing",
			opts: func() Options {
				return Options{EUID: 1000, Runner: &opexec.FakeRunner{Look: map[string]string{"sudo": ""}}}
			},
			want: "install sudo",
		},
		{
			name: "required command",
			opts: func() Options {
				return Options{Runner: &opexec.FakeRunner{Look: map[string]string{"tofu": ""}}}
			},
			want: "required command",
		},
		{
			name: "docker",
			opts: func() Options {
				return Options{Runner: &opexec.FakeRunner{
					Look: map[string]string{"docker": "", dockerDesktopPath: ""},
				}}
			},
			want: "no Docker daemon",
		},
		{
			name: "preflight",
			opts: func() Options {
				return Options{
					Runner:    &opexec.FakeRunner{},
					Preflight: func(context.Context) error { return errors.New("capacity") },
				}
			},
			want: "host preflight",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			opts := test.opts()
			opts.Root = t.TempDir()
			opts.FS = ubuntuFS(nil)
			opts.BackupConfirmed = true
			opts.AssumeYes = true
			err := Run(context.Background(), opts)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want containing %q", err, test.want)
			}
		})
	}
}

func TestRunInstallsK3sWhenMissing(t *testing.T) {
	runner := &opexec.FakeRunner{Look: map[string]string{"k3s": ""}}
	installed := false
	reexec := errors.New("stop after install")
	err := Run(context.Background(), Options{
		Runner: runner, Root: t.TempDir(), FS: ubuntuFS(nil),
		BackupConfirmed: true, AssumeYes: true,
		Preflight: func(context.Context) error { return nil },
		InstallK3s: func(context.Context) error {
			installed = true
			return nil
		},
		IsReadable: func(string) bool { return false },
		Reexec:     func(context.Context, string, []string) error { return reexec },
	})
	if !installed {
		t.Fatal("InstallK3s was not called")
	}
	if err == nil || !strings.Contains(err.Error(), "continue in k3s group") {
		t.Fatalf("error = %v", err)
	}
}

func TestWaitForReadyPrimaryPollsUntilReady(t *testing.T) {
	probeKey := key("kubectl", "-n", namespace, "get", "pods",
		"-l", primaryInstanceLabels,
		"--field-selector=status.phase=Running",
		"-o", `jsonpath={range .items[*]}{.metadata.name}{"\t"}{.status.containerStatuses[0].ready}{"\n"}{end}`)
	responses := []opexec.OutputResult{
		{Data: []byte("")},
		{Data: []byte("sandtrap-postgresql-1\tfalse\n")},
		{Data: []byte("sandtrap-postgresql-1\ttrue\n")},
	}
	var calls int
	runner := &probeRunner{
		FakeRunner: opexec.FakeRunner{},
		handle: func(name string, args []string) (opexec.OutputResult, bool) {
			if key(name, args...) != probeKey {
				return opexec.OutputResult{}, false
			}
			if calls >= len(responses) {
				t.Fatalf("unexpected extra probe call %d", calls)
			}
			out := responses[calls]
			calls++
			return out, true
		},
	}
	var sleeps int
	w, err := newWorkflow(Options{
		Runner: runner, Root: t.TempDir(), FS: ubuntuFS(nil),
		Stdout: io.Discard, Stderr: io.Discard,
		After: func(time.Duration) <-chan time.Time {
			sleeps++
			ch := make(chan time.Time, 1)
			ch <- time.Time{}
			return ch
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	pod, err := w.waitForReadyPrimary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if pod != "sandtrap-postgresql-1" {
		t.Fatalf("pod = %q", pod)
	}
	if calls != 3 {
		t.Fatalf("probe calls = %d, want 3", calls)
	}
	if sleeps != 2 {
		t.Fatalf("sleeps = %d, want 2", sleeps)
	}
}

func TestApplyRoleContractRetriesTransientExecFailure(t *testing.T) {
	root := t.TempDir()
	roleSQLPath := filepath.Join(root, "deploy", "postgres", "role-contract.sql")
	fs := ubuntuFS(map[string][]byte{roleSQLPath: []byte("SELECT 1;\n")})
	probeKey := key("kubectl", "-n", namespace, "get", "pods",
		"-l", primaryInstanceLabels,
		"--field-selector=status.phase=Running",
		"-o", `jsonpath={range .items[*]}{.metadata.name}{"\t"}{.status.containerStatuses[0].ready}{"\n"}{end}`)
	pgpassArgs := []string{
		"-n", namespace, "exec", "-i", "sandtrap-postgresql-1", "--",
		"sh", "-c", `umask 077; cat > "$1"`, "sh",
	}
	var pgpassAttempts int
	runner := &probeRunner{
		FakeRunner: opexec.FakeRunner{
			Outputs: map[string]opexec.OutputResult{
				probeKey: {Data: []byte("sandtrap-postgresql-1\ttrue\n")},
				key("kubectl", "-n", namespace, "get", "secret", emergencySecret,
					"-o", "jsonpath={.data.username}"): {Data: encoded("postgres")},
				key("kubectl", "-n", namespace, "get", "secret", emergencySecret,
					"-o", "jsonpath={.data.password}"): {Data: encoded("secret")},
			},
			StdinCapture: true,
		},
		handleRun: func(spec opexec.Spec) (error, bool) {
			if spec.Name != "kubectl" || len(spec.Args) < len(pgpassArgs) {
				return nil, false
			}
			for i, arg := range pgpassArgs {
				if spec.Args[i] != arg {
					return nil, false
				}
			}
			pgpassAttempts++
			if pgpassAttempts == 1 {
				return errors.New("cannot exec into a container in a completed pod; current phase is Succeeded"), true
			}
			return nil, true
		},
	}
	w, err := newWorkflow(Options{
		Runner: runner, Root: root, FS: fs,
		Stdout: io.Discard, Stderr: io.Discard,
		After: func(time.Duration) <-chan time.Time {
			ch := make(chan time.Time, 1)
			ch <- time.Time{}
			return ch
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.applyRoleContract(context.Background()); err != nil {
		t.Fatal(err)
	}
	if pgpassAttempts != 2 {
		t.Fatalf("pgpass attempts = %d, want 2", pgpassAttempts)
	}
}

func TestTransientPodExecErr(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errors.New("install temporary pgpass: exit status 1"), false},
		{errors.New("cannot exec into a container in a completed pod; current phase is Succeeded"), true},
		{errors.New(`pods "sandtrap-postgresql-1" not found`), true},
		{errors.New("error: container not found"), true},
	}
	for _, tc := range cases {
		if got := transientPodExecErr(tc.err); got != tc.want {
			t.Fatalf("transientPodExecErr(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

// probeRunner lets tests script readiness probes and selective Run failures.
type probeRunner struct {
	opexec.FakeRunner
	handle    func(name string, args []string) (opexec.OutputResult, bool)
	handleRun func(spec opexec.Spec) (error, bool)
}

func (r *probeRunner) Run(ctx context.Context, spec opexec.Spec) error {
	if r.handleRun != nil {
		if err, ok := r.handleRun(spec); ok {
			rec := opexec.Recorded{Name: spec.Name, Args: append([]string(nil), spec.Args...)}
			if r.StdinCapture && spec.Stdin != nil {
				data, _ := io.ReadAll(spec.Stdin)
				rec.Stdin = string(data)
			} else if spec.Stdin != nil {
				_, _ = io.Copy(io.Discard, spec.Stdin)
			}
			r.Commands = append(r.Commands, rec)
			return err
		}
	}
	if r.handle != nil && spec.Stdout != nil {
		if out, ok := r.handle(spec.Name, spec.Args); ok {
			rec := opexec.Recorded{Name: spec.Name, Args: append([]string(nil), spec.Args...)}
			r.Commands = append(r.Commands, rec)
			if len(out.Data) > 0 {
				_, _ = spec.Stdout.Write(out.Data)
			}
			return out.Err
		}
	}
	return r.FakeRunner.Run(ctx, spec)
}

func (r *probeRunner) Output(ctx context.Context, name string, args []string) ([]byte, error) {
	if r.handle != nil {
		if out, ok := r.handle(name, args); ok {
			r.Commands = append(r.Commands, opexec.Recorded{Name: name, Args: append([]string(nil), args...)})
			return append([]byte(nil), out.Data...), out.Err
		}
	}
	return r.FakeRunner.Output(ctx, name, args)
}
