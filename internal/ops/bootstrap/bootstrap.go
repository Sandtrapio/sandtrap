// Package bootstrap composes the host, infrastructure, PostgreSQL, and image
// operations needed to bring up the Sandtrap control plane.
package bootstrap

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/sandtrap/platform/internal/ops/argocd"
	"github.com/sandtrap/platform/internal/ops/ghcr"
	"github.com/sandtrap/platform/internal/ops/host"
	opsimage "github.com/sandtrap/platform/internal/ops/image"
	"github.com/sandtrap/platform/internal/ops/opexec"
	opspostgres "github.com/sandtrap/platform/internal/ops/postgres"
	"github.com/sandtrap/platform/internal/ops/reporoot"
	"github.com/sandtrap/platform/internal/ops/secrets"
)

const (
	namespace            = "sandtrap-system"
	postgresCluster      = "sandtrap-postgresql"
	postgresDatabase     = "sandtrap_control"
	postgresHost         = "sandtrap-postgresql-rw"
	migratorRole         = "sandtrap_migrator"
	migratorSecret       = "sandtrap-postgresql-migrator"
	controllerRole       = "sandtrap_controller"
	controllerRoleSecret = "sandtrap-postgresql-controller"
	backupRole           = "sandtrap_backup"
	backupSecret         = "sandtrap-postgresql-backup"
	emergencySecret      = "sandtrap-postgresql-superuser"
	controllerSecret     = "sandtrap-controller-database"
	otelPlatformSecret   = "sandtrap-otel-platform-auth"
	controllerImage      = "ghcr.io/sandtrapio/sandtrap-controller:0.1.0"
	kubeconfigPath       = "/etc/rancher/k3s/k3s.yaml"
	planFile             = "sandtrap.tfplan"
	dockerDesktopPath    = "/mnt/c/Program Files/Docker/Docker/resources/bin/docker.exe"

	postgresReadyTimeout  = 5 * time.Minute
	postgresPollInterval  = 2 * time.Second
	roleContractExecTries = 5
	primaryInstanceLabels = "cnpg.io/cluster=" + postgresCluster + ",cnpg.io/podRole=instance,role=primary"
)

// ErrCancelled reports an operator declining the confirmation prompt. The CLI
// maps this sentinel to a successful exit without a failure diagnostic.
var ErrCancelled = errors.New("cancelled")

var errReexecCompleted = errors.New("continued in group-updated shell")

// Options configures Run. The function hooks are optional test seams; their
// production defaults compose the corresponding internal/ops packages.
type Options struct {
	Runner       opexec.Runner
	FS           host.FS
	Facts        host.FactReader
	Root         string
	EUID         int
	CurrentUser  string
	SudoUser     string
	OriginalArgs []string

	BackupConfirmed bool
	AssumeYes       bool
	SkipController  bool
	SkipArgoCDApps  bool
	GroupRefreshed  bool
	GHCRTokenFile   string

	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer

	MkdirTemp  func(dir, pattern string) (string, error)
	RemoveAll  func(path string) error
	Remove     func(path string) error
	WriteFile  func(name string, data []byte, perm os.FileMode) error
	Chmod      func(name string, mode os.FileMode) error
	IsReadable func(path string) bool
	Reexec     func(ctx context.Context, root string, originalArgs []string) error
	// After is a test seam for polling sleeps; production defaults to time.After.
	After func(d time.Duration) <-chan time.Time

	GeneratePassword func(length int) (string, error)
	SelectDocker     func(context.Context, opexec.Runner, string) (string, error)
	Preflight        func(context.Context) error
	InstallK3s       func(context.Context) error
	Import           func(context.Context, opsimage.ImportOptions) error
	Publish          func(context.Context, opsimage.PublishOptions) error
	EnsureGHCRSecret func(context.Context, ghcr.EnsurePullSecretOptions) error
	ApplyArgoCD      func(context.Context, argocd.ApplyRootOptions) error
	Migrate          func(context.Context, opspostgres.MigrateOptions) error
	VerifyPrivileges func(context.Context, opspostgres.VerifyPrivilegesOptions) error
	Backup           func(context.Context, opspostgres.BackupOptions) error
}

type workflow struct {
	opts          Options
	runner        opexec.Runner
	fs            host.FS
	root          string
	stdin         io.Reader
	stdout        io.Writer
	stderr        io.Writer
	privileged    []string
	docker        string
	tofuConfigDir string
	secretWorkDir string
	infraDir      string
}

// Run bootstraps the single-node Sandtrap control-plane foundation.
func Run(ctx context.Context, opts Options) error {
	w, err := newWorkflow(opts)
	if err != nil {
		return err
	}
	return w.run(ctx)
}

func newWorkflow(opts Options) (*workflow, error) {
	runner := opts.Runner
	if runner == nil {
		runner = opexec.RealRunner{}
	}
	fs := opts.FS
	if fs == nil {
		fs = host.OSFS{Runner: runner}
	}
	root := opts.Root
	if root == "" {
		var err error
		root, err = reporoot.Find(".")
		if err != nil {
			return nil, err
		}
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if opts.CurrentUser == "" && opts.EUID != 0 {
		if current, currentErr := user.Current(); currentErr == nil {
			opts.CurrentUser = current.Username
		}
	}
	if opts.MkdirTemp == nil {
		opts.MkdirTemp = os.MkdirTemp
	}
	if opts.RemoveAll == nil {
		opts.RemoveAll = os.RemoveAll
	}
	if opts.Remove == nil {
		opts.Remove = os.Remove
	}
	if opts.WriteFile == nil {
		opts.WriteFile = os.WriteFile
	}
	if opts.Chmod == nil {
		opts.Chmod = os.Chmod
	}
	if opts.IsReadable == nil {
		opts.IsReadable = isReadable
	}
	if opts.After == nil {
		opts.After = time.After
	}
	if opts.GeneratePassword == nil {
		opts.GeneratePassword = secrets.GeneratePassword
	}
	if opts.SelectDocker == nil {
		opts.SelectDocker = opsimage.SelectDocker
	}

	w := &workflow{
		opts: opts, runner: runner, fs: fs, root: root,
		stdin: opts.Stdin, stdout: opts.Stdout, stderr: opts.Stderr,
		infraDir: filepath.Join(root, "infra"),
	}
	if w.stdin == nil {
		w.stdin = os.Stdin
	}
	if w.stdout == nil {
		w.stdout = io.Discard
	}
	if w.stderr == nil {
		w.stderr = io.Discard
	}
	if w.opts.Reexec == nil {
		w.opts.Reexec = w.reexec
	}
	w.setStepDefaults()
	return w, nil
}

func (w *workflow) setStepDefaults() {
	facts := w.opts.Facts
	if facts == nil {
		facts = host.SystemFactReader{FS: w.fs, Runner: w.runner}
	}
	if w.opts.Preflight == nil {
		w.opts.Preflight = func(ctx context.Context) error {
			if w.opts.EUID != 0 {
				executable, err := os.Executable()
				if err != nil {
					return fmt.Errorf("locate sandtrap-ops: %w", err)
				}
				return w.runCommand(ctx, "sudo", []string{executable, "host", "preflight"}, w.root, nil, w.stdout, w.stderr)
			}
			dataPath := host.DataPath()
			hostFacts, err := facts.Read(ctx, dataPath)
			if err != nil {
				return err
			}
			return host.Preflight(hostFacts, host.PreflightOptions{
				DataPath: dataPath, Stdout: w.stdout, Stderr: w.stderr,
			})
		}
	}
	if w.opts.InstallK3s == nil {
		w.opts.InstallK3s = func(ctx context.Context) error {
			// The host operation performs filesystem writes directly. Reinvoke
			// the current binary under sudo when bootstrap itself is unprivileged.
			if w.opts.EUID != 0 {
				executable, err := os.Executable()
				if err != nil {
					return fmt.Errorf("locate sandtrap-ops: %w", err)
				}
				return w.runCommand(ctx, "sudo", []string{executable, "host", "install-k3s"}, w.root, nil, w.stdout, w.stderr)
			}
			return host.InstallK3s(ctx, host.InstallK3sOptions{
				Runner: w.runner, FS: w.fs, Facts: facts,
				EUID: w.opts.EUID, SudoUser: w.opts.SudoUser, CurrentUser: w.opts.CurrentUser,
				Stdout: w.stdout, Stderr: w.stderr,
			})
		}
	}
	if w.opts.Import == nil {
		w.opts.Import = opsimage.Import
	}
	if w.opts.Publish == nil {
		w.opts.Publish = opsimage.Publish
	}
	if w.opts.EnsureGHCRSecret == nil {
		w.opts.EnsureGHCRSecret = ghcr.EnsurePullSecret
	}
	if w.opts.ApplyArgoCD == nil {
		w.opts.ApplyArgoCD = argocd.ApplyRoot
	}
	if w.opts.Migrate == nil {
		w.opts.Migrate = opspostgres.Migrate
	}
	if w.opts.VerifyPrivileges == nil {
		w.opts.VerifyPrivileges = opspostgres.VerifyPrivileges
	}
	if w.opts.Backup == nil {
		w.opts.Backup = opspostgres.Backup
	}
}

func (w *workflow) run(ctx context.Context) error {
	if !w.opts.BackupConfirmed {
		fmt.Fprintln(w.stderr, "Refusing to continue until host backups for /var/lib/rancher/k3s are confirmed.")
		fmt.Fprintln(w.stderr, "Re-run with --backup-confirmed after verifying the host backup configuration.")
		return fmt.Errorf("host backup confirmation required")
	}
	if err := w.requireUbuntu(); err != nil {
		return err
	}

	privileged, err := opexec.PrivilegedPrefix(w.runner, w.opts.EUID)
	if err != nil {
		return err
	}
	w.privileged = privileged
	for _, command := range []string{"curl", "tofu", "helm"} {
		if err := w.requireCommand(command); err != nil {
			return err
		}
	}
	w.docker, err = w.opts.SelectDocker(ctx, w.runner, dockerDesktopPath)
	if err != nil {
		return err
	}
	if err := w.confirm(); err != nil {
		return err
	}
	if err := w.opts.Preflight(ctx); err != nil {
		return fmt.Errorf("host preflight: %w", err)
	}
	if _, err := w.runner.LookPath("k3s"); err != nil {
		if err := w.opts.InstallK3s(ctx); err != nil {
			return fmt.Errorf("install k3s: %w", err)
		}
	}

	restoreKubeconfig, err := setEnvironment("KUBECONFIG", kubeconfigPath)
	if err != nil {
		return fmt.Errorf("set KUBECONFIG: %w", err)
	}
	defer restoreKubeconfig()
	if err := w.ensureKubeconfig(ctx); err != nil {
		if errors.Is(err, errReexecCompleted) {
			return nil
		}
		return err
	}
	if err := w.requireCommand("kubectl"); err != nil {
		return err
	}

	w.tofuConfigDir, err = w.opts.MkdirTemp("/tmp", "sandtrap-tofu-docker.*")
	if err != nil {
		return fmt.Errorf("create OpenTofu Docker config directory: %w", err)
	}
	defer w.cleanup()
	w.secretWorkDir, err = w.opts.MkdirTemp("/dev/shm", "sandtrap-db-secrets.*")
	if err != nil {
		return fmt.Errorf("create database secret work directory: %w", err)
	}
	if err := w.opts.Chmod(w.secretWorkDir, 0o700); err != nil {
		return fmt.Errorf("protect database secret work directory: %w", err)
	}
	if err := w.opts.WriteFile(filepath.Join(w.tofuConfigDir, "config.json"), []byte("{}\n"), 0o600); err != nil {
		return fmt.Errorf("write isolated Docker config: %w", err)
	}

	if err := w.runTofu(ctx, "init"); err != nil {
		return fmt.Errorf("tofu init: %w", err)
	}
	if err := w.adoptNamespace(ctx); err != nil {
		return err
	}
	if err := w.runTofu(ctx, "apply", "-auto-approve",
		"-target=kubernetes_namespace_v1.platform",
		"-target=helm_release.cloudnative_pg",
	); err != nil {
		return fmt.Errorf("apply namespace and CloudNativePG: %w", err)
	}
	for _, role := range []struct {
		secret string
		name   string
	}{
		{migratorSecret, migratorRole},
		{controllerRoleSecret, controllerRole},
		{backupSecret, backupRole},
	} {
		if err := w.ensureRoleSecret(ctx, role.secret, role.name); err != nil {
			return err
		}
	}
	if err := w.runTofu(ctx, "plan", "-out="+planFile); err != nil {
		return fmt.Errorf("tofu plan: %w", err)
	}
	if err := w.runTofu(ctx, "apply", planFile); err != nil {
		return fmt.Errorf("tofu apply: %w", err)
	}
	if err := w.waitForCloudNativePG(ctx); err != nil {
		return err
	}
	if err := w.applyRoleContract(ctx); err != nil {
		return err
	}
	if err := w.opts.EnsureGHCRSecret(ctx, ghcr.EnsurePullSecretOptions{
		Runner: w.runner, Namespace: namespace, TokenFile: w.opts.GHCRTokenFile,
		Stdout: w.stdout, Stderr: w.stderr,
	}); err != nil {
		return fmt.Errorf("ensure GHCR pull Secret: %w", err)
	}
	if err := w.opts.Publish(ctx, opsimage.PublishOptions{
		Runner: w.runner, Root: w.root, Namespace: namespace,
		RegistryTokenFile: w.opts.GHCRTokenFile,
		SkipSync:          true, SkipBump: true, Stdout: w.stdout, Stderr: w.stderr,
	}); err != nil {
		return fmt.Errorf("publish controller image: %w", err)
	}
	runnerID, err := w.commandOutput(ctx, w.docker,
		[]string{"image", "inspect", "--format", "{{.Id}}", controllerImage}, w.root, nil)
	if err != nil {
		return fmt.Errorf("inspect migration image: %w", err)
	}
	if err := w.opts.Migrate(ctx, opspostgres.MigrateOptions{
		Runner: w.runner, Root: w.root, Namespace: namespace, Image: controllerImage,
		RunnerID: strings.TrimSpace(string(runnerID)), Stdout: w.stdout, Stderr: w.stderr,
	}); err != nil {
		return fmt.Errorf("run PostgreSQL migrations: %w", err)
	}
	if err := w.opts.VerifyPrivileges(ctx, opspostgres.VerifyPrivilegesOptions{
		Runner: w.runner, Root: w.root, Namespace: namespace, Stdout: w.stdout, Stderr: w.stderr,
	}); err != nil {
		return fmt.Errorf("verify PostgreSQL privileges: %w", err)
	}
	if err := w.opts.Backup(ctx, opspostgres.BackupOptions{
		Runner: w.runner, Root: w.root, Namespace: namespace, Stdout: w.stdout, Stderr: w.stderr,
	}); err != nil {
		return fmt.Errorf("run PostgreSQL backup: %w", err)
	}
	if err := w.createControllerSecret(ctx); err != nil {
		return err
	}
	if err := w.ensureOTelPlatformAuthSecret(ctx); err != nil {
		return err
	}
	if !w.opts.SkipArgoCDApps {
		if err := w.opts.ApplyArgoCD(ctx, argocd.ApplyRootOptions{
			Runner: w.runner, Root: w.root, TokenFile: w.opts.GHCRTokenFile,
			Stdout: w.stdout, Stderr: w.stderr,
		}); err != nil {
			return fmt.Errorf("apply ArgoCD applications: %w", err)
		}
		fmt.Fprintln(w.stdout)
		fmt.Fprintln(w.stdout, "ArgoCD GitOps sync completed successfully.")
		w.printArgoCDAccess(ctx)
	}

	fmt.Fprintln(w.stdout)
	fmt.Fprintln(w.stdout, "Sandtrap foundation is deployed.")
	fmt.Fprintf(w.stdout, "Check services: kubectl -n %s get pods,pvc,svc\n", namespace)
	fmt.Fprintf(w.stdout, "Inspect platform status: kubectl -n %s port-forward deployment/sandtrap-controller 8080:8080\n", namespace)
	fmt.Fprintln(w.stdout, "Then run: go run ./cmd/sandtrap platform status")
	fmt.Fprintln(w.stdout, "Read telemetry access: docs/operations/Maintainer Runbook — Control Plane and Telemetry.md")
	return nil
}

func (w *workflow) printArgoCDAccess(ctx context.Context) {
	hostIP := w.hostReachableIP(ctx)
	fmt.Fprintf(w.stdout, "ArgoCD dashboard: http://%s:30080\n", hostIP)
	fmt.Fprintln(w.stdout, "  Username: admin")
	fmt.Fprintln(w.stdout, "  Password: kubectl -n argocd get secret argocd-initial-admin-secret -o jsonpath='{.data.password}' | base64 -d; echo")
	fmt.Fprintln(w.stdout, "  Applications: kubectl -n argocd get applications")
}

func (w *workflow) hostReachableIP(ctx context.Context) string {
	output, err := w.commandOutput(ctx, "hostname", []string{"-I"}, w.root, nil)
	if err != nil {
		return "<host-ip>"
	}
	fields := strings.Fields(strings.TrimSpace(string(output)))
	if len(fields) == 0 {
		return "<host-ip>"
	}
	return fields[0]
}

func (w *workflow) requireUbuntu() error {
	raw, err := w.fs.ReadFile("/etc/os-release")
	if err != nil {
		fmt.Fprintln(w.stderr, "This script must run on the dedicated Ubuntu 24.04 host, not Git Bash, WSL, or this workstation.")
		fmt.Fprintln(w.stderr, "Copy the repository to that host, then run: go run ./cmd/sandtrap-ops bootstrap --backup-confirmed")
		return fmt.Errorf("unsupported host: /etc/os-release missing")
	}
	release := parseOSRelease(string(raw))
	if release["ID"] != "ubuntu" || release["VERSION_ID"] != "24.04" {
		pretty := release["PRETTY_NAME"]
		if pretty == "" {
			pretty = "unknown"
		}
		fmt.Fprintf(w.stderr, "This script must run on Ubuntu 24.04. Detected: %s.\n", pretty)
		return fmt.Errorf("ubuntu 24.04 required")
	}
	return nil
}

func parseOSRelease(content string) map[string]string {
	values := make(map[string]string)
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if ok {
			values[key] = strings.Trim(strings.TrimSpace(value), `"'`)
		}
	}
	return values
}

func (w *workflow) requireCommand(name string) error {
	if err := opexec.RequireCommand(w.runner, name); err != nil {
		fmt.Fprintf(w.stderr, "Required command is missing: %s\n", name)
		fmt.Fprintln(w.stderr, "Install Ubuntu host tools: docs/operations/Ubuntu Host Toolchain Installation Guide.md")
		return err
	}
	return nil
}

func (w *workflow) confirm() error {
	if w.opts.AssumeYes {
		return nil
	}
	fmt.Fprint(w.stdout, "This will install/configure K3s resources on this host. Continue? [y/N] ")
	reply, err := bufio.NewReader(w.stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read confirmation: %w", err)
	}
	reply = strings.TrimSpace(reply)
	if reply != "Y" && reply != "y" {
		fmt.Fprintln(w.stdout, "Cancelled.")
		return ErrCancelled
	}
	return nil
}

func (w *workflow) ensureKubeconfig(ctx context.Context) error {
	if !w.opts.IsReadable(kubeconfigPath) {
		if err := w.runPrivileged(ctx, "groupadd", []string{"--force", "--system", "k3s"}); err != nil {
			return fmt.Errorf("create k3s group: %w", err)
		}
		if w.opts.EUID != 0 {
			if w.opts.CurrentUser == "" {
				return fmt.Errorf("determine current user for k3s group")
			}
			if err := w.runPrivileged(ctx, "usermod", []string{"-aG", "k3s", w.opts.CurrentUser}); err != nil {
				return fmt.Errorf("join k3s group: %w", err)
			}
		}
		if err := w.runPrivileged(ctx, "chgrp", []string{"k3s", kubeconfigPath}); err != nil {
			return fmt.Errorf("set kubeconfig group: %w", err)
		}
		if err := w.runPrivileged(ctx, "chmod", []string{"640", kubeconfigPath}); err != nil {
			return fmt.Errorf("set kubeconfig mode: %w", err)
		}
	}
	if w.opts.IsReadable(kubeconfigPath) {
		return nil
	}
	if w.opts.GroupRefreshed {
		fmt.Fprintf(w.stderr, "Cannot read %s after joining the k3s group.\n", kubeconfigPath)
		return fmt.Errorf("kubeconfig remains unreadable")
	}
	fmt.Fprintln(w.stdout, "Joined the k3s group; continuing in a group-updated shell.")
	if err := w.opts.Reexec(ctx, w.root, append([]string(nil), w.opts.OriginalArgs...)); err != nil {
		return fmt.Errorf("continue in k3s group: %w", err)
	}
	return errReexecCompleted
}

func (w *workflow) reexec(ctx context.Context, root string, originalArgs []string) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	parts := []string{
		"cd", shellQuote(root), "&&",
		"SANDTRAP_K3S_GROUP_REFRESHED=1", "exec", shellQuote(executable), "bootstrap",
	}
	for _, arg := range originalArgs {
		parts = append(parts, shellQuote(arg))
	}
	return w.runCommand(ctx, "sg", []string{"k3s", "-c", strings.Join(parts, " ")}, root, w.stdin, w.stdout, w.stderr)
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func (w *workflow) adoptNamespace(ctx context.Context) error {
	if err := w.runKubectl(ctx, []string{"get", "namespace", namespace}, nil, io.Discard); err != nil {
		return nil
	}
	state, err := w.tofuOutput(ctx, "state", "list")
	if err == nil {
		for _, resource := range strings.Split(strings.TrimSpace(string(state)), "\n") {
			if resource == "kubernetes_namespace_v1.platform" {
				return nil
			}
		}
	}
	fmt.Fprintf(w.stdout, "Importing existing namespace %s into OpenTofu state.\n", namespace)
	if err := w.runTofu(ctx, "import", "kubernetes_namespace_v1.platform", namespace); err != nil {
		return fmt.Errorf("import existing namespace: %w", err)
	}
	return nil
}

func (w *workflow) ensureRoleSecret(ctx context.Context, secretName, roleName string) error {
	exists := w.runKubectl(ctx, []string{"-n", namespace, "get", "secret", secretName}, nil, io.Discard) == nil
	if exists {
		existingUsername, err := w.secretValue(ctx, secretName, "username")
		if err != nil {
			return err
		}
		existingType, err := w.kubectlOutput(ctx,
			"-n", namespace, "get", "secret", secretName, "-o", "jsonpath={.type}")
		if err != nil {
			return fmt.Errorf("read Secret %s type: %w", secretName, err)
		}
		existingPassword, err := w.secretValue(ctx, secretName, "password")
		if err != nil {
			return err
		}
		if existingUsername != roleName {
			fmt.Fprintf(w.stderr, "Secret %s has username %s; expected %s.\n", secretName, existingUsername, roleName)
			return fmt.Errorf("username mismatch in Secret %s", secretName)
		}
		if strings.TrimSpace(string(existingType)) != "kubernetes.io/basic-auth" ||
			!secrets.PasswordOK(existingPassword, 24) {
			fmt.Fprintf(w.stderr, "Secret %s must be kubernetes.io/basic-auth with a 24+ character URL-safe password.\n", secretName)
			return fmt.Errorf("existing Secret %s does not satisfy the credential contract", secretName)
		}
		return w.labelRoleSecret(ctx, secretName)
	}

	password, err := w.opts.GeneratePassword(32)
	if err != nil {
		return fmt.Errorf("generate password for Secret %s: %w", secretName, err)
	}
	passwordFile := filepath.Join(w.secretWorkDir, secretName+".password")
	if err := w.opts.WriteFile(passwordFile, []byte(password), 0o600); err != nil {
		return fmt.Errorf("write password for Secret %s: %w", secretName, err)
	}
	defer func() { _ = w.opts.Remove(passwordFile) }()
	if err := w.opts.Chmod(passwordFile, 0o600); err != nil {
		return fmt.Errorf("protect password for Secret %s: %w", secretName, err)
	}
	manifest, err := w.kubectlOutput(ctx,
		"-n", namespace, "create", "secret", "generic", secretName,
		"--type=kubernetes.io/basic-auth",
		"--from-literal=username="+roleName,
		"--from-file=password="+passwordFile,
		"--dry-run=client", "-o", "yaml",
	)
	if err != nil {
		return fmt.Errorf("render Secret %s: %w", secretName, err)
	}
	if err := w.runKubectl(ctx, []string{"apply", "-f", "-"}, bytes.NewReader(manifest), io.Discard); err != nil {
		return fmt.Errorf("apply Secret %s: %w", secretName, err)
	}
	if err := w.labelRoleSecret(ctx, secretName); err != nil {
		return err
	}
	fmt.Fprintf(w.stdout, "Created database credential Secret %s.\n", secretName)
	return nil
}

func (w *workflow) labelRoleSecret(ctx context.Context, secretName string) error {
	if err := w.runKubectl(ctx, []string{
		"-n", namespace, "label", "secret", secretName, "cnpg.io/reload=true", "--overwrite",
	}, nil, io.Discard); err != nil {
		return fmt.Errorf("label Secret %s for reload: %w", secretName, err)
	}
	return nil
}

func (w *workflow) secretValue(ctx context.Context, secretName, key string) (string, error) {
	encoded, err := w.kubectlOutput(ctx,
		"-n", namespace, "get", "secret", secretName,
		"-o", "jsonpath={.data."+key+"}",
	)
	if err != nil {
		return "", fmt.Errorf("read Secret %s %s: %w", secretName, key, err)
	}
	value, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(encoded)))
	if err != nil {
		return "", fmt.Errorf("decode Secret %s %s: %w", secretName, key, err)
	}
	return string(value), nil
}

func (w *workflow) waitForCloudNativePG(ctx context.Context) error {
	if err := w.runKubectl(ctx, []string{
		"-n", namespace, "wait", "--for=condition=Ready",
		"cluster.postgresql.cnpg.io/" + postgresCluster,
		"--timeout=" + postgresReadyTimeout.String(),
	}, nil, w.stdout); err != nil {
		return fmt.Errorf("wait for CloudNativePG cluster: %w", err)
	}
	_, err := w.waitForReadyPrimary(ctx)
	return err
}

func (w *workflow) waitForReadyPrimary(ctx context.Context) (string, error) {
	deadline := time.Now().Add(postgresReadyTimeout)
	fmt.Fprintln(w.stdout, "Waiting for CloudNativePG primary instance to become Ready.")
	for {
		pod, err := w.readyPrimaryPod(ctx)
		if err != nil {
			return "", err
		}
		if pod != "" {
			fmt.Fprintf(w.stdout, "CloudNativePG primary %s is Ready.\n", pod)
			return pod, nil
		}
		if !time.Now().Before(deadline) {
			return "", fmt.Errorf("timed out waiting for CloudNativePG primary after %s", postgresReadyTimeout)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-w.opts.After(postgresPollInterval):
		}
	}
}

// readyPrimaryPod returns the name of a Running, Ready CNPG primary instance
// pod, or "" when none is available yet. Completed Job pods are excluded via
// cnpg.io/podRole=instance and status.phase=Running.
func (w *workflow) readyPrimaryPod(ctx context.Context) (string, error) {
	out, err := w.kubectlOutput(ctx,
		"-n", namespace, "get", "pods",
		"-l", primaryInstanceLabels,
		"--field-selector=status.phase=Running",
		"-o", `jsonpath={range .items[*]}{.metadata.name}{"\t"}{.status.containerStatuses[0].ready}{"\n"}{end}`,
	)
	if err != nil {
		return "", fmt.Errorf("find CloudNativePG primary: %w", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		name, ready, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		if strings.TrimSpace(ready) == "true" && strings.TrimSpace(name) != "" {
			return strings.TrimSpace(name), nil
		}
	}
	return "", nil
}

func (w *workflow) applyRoleContract(ctx context.Context) error {
	username, err := w.secretValue(ctx, emergencySecret, "username")
	if err != nil {
		return err
	}
	password, err := w.secretValue(ctx, emergencySecret, "password")
	if err != nil {
		return err
	}
	sql, err := w.fs.ReadFile(filepath.Join(w.root, "deploy", "postgres", "role-contract.sql"))
	if err != nil {
		return fmt.Errorf("read PostgreSQL role contract: %w", err)
	}

	var lastErr error
	for attempt := 1; attempt <= roleContractExecTries; attempt++ {
		postgresPod, err := w.waitForReadyPrimary(ctx)
		if err != nil {
			return err
		}
		// Use /dev/shm: CNPG Postgres images often mount /tmp read-only.
		remoteFile := fmt.Sprintf("/dev/shm/sandtrap-pgpass-%d-%d", os.Getpid(), time.Now().UnixNano())
		pgpass := fmt.Sprintf("*:*:*:%s:%s\n", username, escapePGPass(password))
		if err := w.runKubectl(ctx, []string{
			"-n", namespace, "exec", "-i", postgresPod, "--",
			"sh", "-c", `umask 077; cat > "$1"`, "sh", remoteFile,
		}, strings.NewReader(pgpass), w.stdout); err != nil {
			lastErr = fmt.Errorf("install temporary pgpass: %w", err)
			if !transientPodExecErr(err) || attempt == roleContractExecTries {
				return lastErr
			}
			fmt.Fprintf(w.stderr, "Primary %s became unavailable during role-contract setup; retrying (%d/%d).\n",
				postgresPod, attempt, roleContractExecTries)
			continue
		}
		psqlErr := w.runKubectl(ctx, []string{
			"-n", namespace, "exec", "-i", postgresPod, "--",
			"env", "PGPASSFILE=" + remoteFile,
			"psql", "-h", postgresHost, "-U", username,
			"-d", postgresDatabase, "-v", "ON_ERROR_STOP=1",
		}, bytes.NewReader(sql), w.stdout)
		removeErr := w.runKubectl(ctx, []string{
			"-n", namespace, "exec", postgresPod, "--", "rm", "-f", "--", remoteFile,
		}, nil, w.stdout)
		if psqlErr != nil {
			lastErr = fmt.Errorf("apply PostgreSQL role contract: %w", psqlErr)
			if !transientPodExecErr(psqlErr) || attempt == roleContractExecTries {
				return lastErr
			}
			fmt.Fprintf(w.stderr, "Primary %s became unavailable while applying role contract; retrying (%d/%d).\n",
				postgresPod, attempt, roleContractExecTries)
			continue
		}
		if removeErr != nil {
			if transientPodExecErr(removeErr) {
				// Role contract already applied; a missing cleanup after a
				// rolling restart is best-effort.
				fmt.Fprintf(w.stderr, "Warning: failed to remove temporary pgpass on %s: %v\n", postgresPod, removeErr)
				return nil
			}
			return fmt.Errorf("remove temporary pgpass: %w", removeErr)
		}
		return nil
	}
	return lastErr
}

func transientPodExecErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "completed pod") ||
		strings.Contains(msg, "not found") ||
		strings.Contains(msg, "container not found") ||
		strings.Contains(msg, "cannot exec")
}

func escapePGPass(password string) string {
	password = strings.ReplaceAll(password, `\`, `\\`)
	return strings.ReplaceAll(password, ":", `\:`)
}

func (w *workflow) ensureOTelPlatformAuthSecret(ctx context.Context) error {
	if w.runKubectl(ctx, []string{"-n", namespace, "get", "secret", otelPlatformSecret}, nil, io.Discard) == nil {
		token, err := w.secretValue(ctx, otelPlatformSecret, "token")
		if err != nil {
			return err
		}
		if !secrets.PasswordOK(token, 24) {
			fmt.Fprintf(w.stderr, "Secret %s must contain a 24+ character URL-safe token.\n", otelPlatformSecret)
			return fmt.Errorf("existing Secret %s does not satisfy the platform auth contract", otelPlatformSecret)
		}
		return nil
	}

	token, err := w.opts.GeneratePassword(32)
	if err != nil {
		return fmt.Errorf("generate token for Secret %s: %w", otelPlatformSecret, err)
	}
	tokenFile := filepath.Join(w.secretWorkDir, otelPlatformSecret+".token")
	if err := w.opts.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		return fmt.Errorf("write token for Secret %s: %w", otelPlatformSecret, err)
	}
	defer func() { _ = w.opts.Remove(tokenFile) }()
	if err := w.opts.Chmod(tokenFile, 0o600); err != nil {
		return fmt.Errorf("protect token for Secret %s: %w", otelPlatformSecret, err)
	}
	manifest, err := w.kubectlOutput(ctx,
		"-n", namespace, "create", "secret", "generic", otelPlatformSecret,
		"--from-file=token="+tokenFile,
		"--dry-run=client", "-o", "yaml",
	)
	if err != nil {
		return fmt.Errorf("render Secret %s: %w", otelPlatformSecret, err)
	}
	if err := w.runKubectl(ctx, []string{"apply", "-f", "-"}, bytes.NewReader(manifest), io.Discard); err != nil {
		return fmt.Errorf("apply Secret %s: %w", otelPlatformSecret, err)
	}
	fmt.Fprintf(w.stdout, "Created OpenTelemetry platform auth Secret %s.\n", otelPlatformSecret)
	return nil
}

func (w *workflow) createControllerSecret(ctx context.Context) error {
	password, err := w.secretValue(ctx, controllerRoleSecret, "password")
	if err != nil {
		return err
	}
	urlFile := filepath.Join(w.secretWorkDir, "controller.url")
	databaseURL := fmt.Sprintf("postgresql://%s:%s@%s:5432/%s?sslmode=require",
		controllerRole, password, postgresHost, postgresDatabase)
	if err := w.opts.WriteFile(urlFile, []byte(databaseURL), 0o600); err != nil {
		return fmt.Errorf("write controller database URL: %w", err)
	}
	defer func() { _ = w.opts.Remove(urlFile) }()
	if err := w.opts.Chmod(urlFile, 0o600); err != nil {
		return fmt.Errorf("protect controller database URL: %w", err)
	}
	manifest, err := w.kubectlOutput(ctx,
		"-n", namespace, "create", "secret", "generic", controllerSecret,
		"--from-file=url="+urlFile, "--dry-run=client", "-o", "yaml",
	)
	if err != nil {
		return fmt.Errorf("render controller database Secret: %w", err)
	}
	if err := w.runKubectl(ctx, []string{"apply", "-f", "-"}, bytes.NewReader(manifest), w.stdout); err != nil {
		return fmt.Errorf("apply controller database Secret: %w", err)
	}
	return nil
}

func (w *workflow) cleanup() {
	_ = w.opts.Remove(filepath.Join(w.infraDir, planFile))
	if w.tofuConfigDir != "" {
		_ = w.opts.RemoveAll(w.tofuConfigDir)
	}
	if w.secretWorkDir != "" {
		_ = w.opts.RemoveAll(w.secretWorkDir)
	}
}

func (w *workflow) runTofu(ctx context.Context, args ...string) error {
	return w.runCommand(ctx, "tofu", args, w.infraDir, nil, w.stdout, w.stderr,
		opexec.EnvironWith(map[string]string{"DOCKER_CONFIG": w.tofuConfigDir}))
}

func (w *workflow) tofuOutput(ctx context.Context, args ...string) ([]byte, error) {
	return w.commandOutput(ctx, "tofu", args, w.infraDir,
		opexec.EnvironWith(map[string]string{"DOCKER_CONFIG": w.tofuConfigDir}))
}

func (w *workflow) runKubectl(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	return w.runCommand(ctx, "kubectl", args, w.root, stdin, stdout, w.stderr)
}

func (w *workflow) kubectlOutput(ctx context.Context, args ...string) ([]byte, error) {
	return w.commandOutput(ctx, "kubectl", args, w.root, nil)
}

func (w *workflow) runPrivileged(ctx context.Context, name string, args []string) error {
	name, args = opexec.Prefixed(w.privileged, name, args...)
	return w.runCommand(ctx, name, args, w.root, nil, w.stdout, w.stderr)
}

func (w *workflow) runCommand(
	ctx context.Context,
	name string,
	args []string,
	dir string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	env ...[]string,
) error {
	spec := opexec.Spec{
		Name: name, Args: append([]string(nil), args...), Dir: dir,
		Stdin: stdin, Stdout: stdout, Stderr: stderr,
	}
	if len(env) != 0 {
		spec.Env = env[0]
	}
	return w.runner.Run(ctx, spec)
}

func (w *workflow) commandOutput(ctx context.Context, name string, args []string, dir string, env []string) ([]byte, error) {
	var stdout bytes.Buffer
	err := w.runCommand(ctx, name, args, dir, nil, &stdout, w.stderr, env)
	return stdout.Bytes(), err
}

func isReadable(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	return file.Close() == nil
}

func setEnvironment(key, value string) (func(), error) {
	previous, existed := os.LookupEnv(key)
	if err := os.Setenv(key, value); err != nil {
		return nil, err
	}
	return func() {
		if existed {
			_ = os.Setenv(key, previous)
		} else {
			_ = os.Unsetenv(key)
		}
	}, nil
}
