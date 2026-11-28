// Package postgres implements the PostgreSQL maintainer Job workflows.
package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sandtrap/platform/internal/ops/opexec"
	"github.com/sandtrap/platform/internal/ops/reporoot"
	"github.com/sandtrap/platform/internal/ops/validate"
)

const (
	defaultNamespace      = "sandtrap-system"
	defaultMigrationImage = "sandtrap-controller:0.1.0"
	defaultPrivilegeImage = "ghcr.io/cloudnative-pg/postgresql:17-standard-trixie@sha256:6b7e6a1267254902840efa9936bbeb0a398a79b5b9cb2e82218e4a92b602e97c"
)

// MigrateOptions configures Migrate.
type MigrateOptions struct {
	Runner    opexec.Runner
	Root      string
	Namespace string
	Image     string
	RunnerID  string
	Timeout   string
	Stdout    io.Writer
	Stderr    io.Writer
}

// VerifyPrivilegesOptions configures VerifyPrivileges.
type VerifyPrivilegesOptions struct {
	Runner    opexec.Runner
	Root      string
	Namespace string
	Image     string
	Timeout   string
	Now       func() time.Time
	Stdout    io.Writer
	Stderr    io.Writer
}

// BackupOptions configures Backup.
type BackupOptions struct {
	Runner    opexec.Runner
	Root      string
	Namespace string
	Timeout   string
	Now       func() time.Time
	Stdout    io.Writer
	Stderr    io.Writer
}

// RestoreDrillOptions configures RestoreDrill.
type RestoreDrillOptions struct {
	Runner      opexec.Runner
	Root        string
	Namespace   string
	Timeout     string
	EvidenceDir string
	Operator    string
	Now         func() time.Time
	Stdout      io.Writer
	Stderr      io.Writer
}

type commonOptions struct {
	runner    opexec.Runner
	root      string
	namespace string
	timeout   string
	stdout    io.Writer
	stderr    io.Writer
}

type configMapFile struct {
	key  string
	path string
}

func common(runner opexec.Runner, root, namespace, timeout, defaultTimeout string, stdout, stderr io.Writer) (commonOptions, error) {
	if runner == nil {
		runner = opexec.RealRunner{}
	}
	if namespace == "" {
		namespace = defaultNamespace
	}
	if timeout == "" {
		timeout = defaultTimeout
	}
	if err := validate.Namespace(namespace); err != nil {
		return commonOptions{}, err
	}
	if err := validate.Timeout(timeout); err != nil {
		return commonOptions{}, err
	}
	resolvedRoot, err := resolveRoot(root)
	if err != nil {
		return commonOptions{}, err
	}
	if err := opexec.RequireCommand(runner, "kubectl"); err != nil {
		return commonOptions{}, err
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	return commonOptions{
		runner: runner, root: resolvedRoot, namespace: namespace, timeout: timeout,
		stdout: stdout, stderr: stderr,
	}, nil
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

func kubectlOutput(ctx context.Context, c commonOptions, args ...string) ([]byte, error) {
	return c.runner.Output(ctx, "kubectl", args)
}

func kubectlRun(ctx context.Context, c commonOptions, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	return c.runner.Run(ctx, opexec.Spec{
		Name: "kubectl", Args: args, Stdin: stdin, Stdout: stdout, Stderr: stderr,
	})
}

func applyYAML(ctx context.Context, c commonOptions, content []byte, stdout io.Writer) error {
	if err := kubectlRun(ctx, c, []string{"apply", "-f", "-"}, bytes.NewReader(content), stdout, c.stderr); err != nil {
		return fmt.Errorf("kubectl apply: %w", err)
	}
	return nil
}

func ensureImmutableConfigMap(
	ctx context.Context,
	c commonOptions,
	name string,
	files []configMapFile,
	annotationKey string,
	annotationValue string,
) (bool, error) {
	if _, err := kubectlOutput(ctx, c, "-n", c.namespace, "get", "configmap", name); err == nil {
		return false, nil
	}

	args := []string{"-n", c.namespace, "create", "configmap", name}
	for _, file := range files {
		args = append(args, "--from-file="+file.key+"="+file.path)
	}
	args = append(args, "--dry-run=client", "-o", "yaml")
	manifest, err := kubectlOutput(ctx, c, args...)
	if err != nil {
		return false, fmt.Errorf("create ConfigMap %s manifest: %w", name, err)
	}
	if err := applyYAML(ctx, c, manifest, io.Discard); err != nil {
		return false, err
	}
	if err := kubectlRun(ctx, c,
		[]string{"-n", c.namespace, "annotate", "configmap", name, annotationKey + "=" + annotationValue, "--overwrite"},
		nil, io.Discard, c.stderr,
	); err != nil {
		return false, fmt.Errorf("annotate ConfigMap %s: %w", name, err)
	}
	if err := kubectlRun(ctx, c,
		[]string{"-n", c.namespace, "patch", "configmap", name, "--type=merge", "-p", `{"immutable":true}`},
		nil, io.Discard, c.stderr,
	); err != nil {
		return false, fmt.Errorf("make ConfigMap %s immutable: %w", name, err)
	}
	return true, nil
}

func waitForJob(ctx context.Context, c commonOptions, jobName, failureMessage string) error {
	err := kubectlRun(ctx, c,
		[]string{"-n", c.namespace, "wait", "--for=condition=Complete", "job/" + jobName, "--timeout=" + c.timeout},
		nil, c.stdout, c.stderr,
	)
	if err == nil {
		return nil
	}
	reportMigrationJobDiagnostics(ctx, c, jobName)
	return fmt.Errorf("wait for Job %s: %w", jobName, err)
}

type migrationJobState struct {
	complete bool
	failed   bool
	active   bool
}

func readMigrationJobState(ctx context.Context, c commonOptions, jobName string) (migrationJobState, error) {
	complete, err := kubectlOutput(ctx, c,
		"-n", c.namespace, "get", "job", jobName,
		"-o", `jsonpath={.status.conditions[?(@.type=="Complete")].status}`,
	)
	if err != nil {
		return migrationJobState{}, fmt.Errorf("read Job %s status: %w", jobName, err)
	}
	active, err := kubectlOutput(ctx, c,
		"-n", c.namespace, "get", "job", jobName,
		"-o", `jsonpath={.status.active}`,
	)
	if err != nil {
		return migrationJobState{}, fmt.Errorf("read Job %s active count: %w", jobName, err)
	}
	failed, err := kubectlOutput(ctx, c,
		"-n", c.namespace, "get", "job", jobName,
		"-o", `jsonpath={.status.failed}`,
	)
	if err != nil {
		return migrationJobState{}, fmt.Errorf("read Job %s failed count: %w", jobName, err)
	}
	state := migrationJobState{
		complete: strings.TrimSpace(string(complete)) == "True",
		active:   strings.TrimSpace(string(active)) != "" && strings.TrimSpace(string(active)) != "0",
		failed:   strings.TrimSpace(string(failed)) != "" && strings.TrimSpace(string(failed)) != "0",
	}
	return state, nil
}

func reportMigrationJobDiagnostics(ctx context.Context, c commonOptions, jobName string) {
	fmt.Fprintf(c.stderr, "Migration Job %s diagnostics:\n", jobName)
	_ = kubectlRun(ctx, c,
		[]string{"-n", c.namespace, "describe", "job/" + jobName},
		nil, c.stderr, c.stderr,
	)
	_ = kubectlRun(ctx, c,
		[]string{"-n", c.namespace, "logs", "job/" + jobName, "--all-containers=true", "--tail=100"},
		nil, c.stderr, c.stderr,
	)
	fmt.Fprintf(c.stderr,
		"Inspect with KUBECONFIG=/etc/rancher/k3s/k3s.yaml: kubectl -n %s describe job/%s\n",
		c.namespace, jobName,
	)
}

func handleExistingMigrationJob(ctx context.Context, c commonOptions, jobName, bundleSHA string) error {
	annotation, err := kubectlOutput(ctx, c,
		"-n", c.namespace, "get", "job", jobName,
		"-o", `jsonpath={.metadata.annotations.sandtrap\.dev/migration-bundle-sha256}`,
	)
	if err != nil {
		return fmt.Errorf("read Job %s checksum: %w", jobName, err)
	}
	if strings.TrimSpace(string(annotation)) != bundleSHA {
		return fmt.Errorf("existing Job %s does not match bundle %s", jobName, bundleSHA)
	}

	state, err := readMigrationJobState(ctx, c, jobName)
	if err != nil {
		return err
	}
	if state.complete {
		fmt.Fprintf(c.stdout, "Migration bundle %s already completed.\n", bundleSHA[:16])
		return nil
	}
	if state.active {
		fmt.Fprintf(c.stdout, "Waiting for in-progress migration Job %s.\n", jobName)
		if err := waitForJob(ctx, c, jobName,
			fmt.Sprintf("Migration Job %s did not complete; controller rollout is blocked.", jobName),
		); err != nil {
			return err
		}
		if err := kubectlRun(ctx, c,
			[]string{"-n", c.namespace, "logs", "job/" + jobName, "--tail=100"},
			nil, c.stdout, c.stderr,
		); err != nil {
			return fmt.Errorf("read migration Job logs: %w", err)
		}
		fmt.Fprintf(c.stdout, "Migration bundle %s completed.\n", bundleSHA[:16])
		return nil
	}

	reportMigrationJobDiagnostics(ctx, c, jobName)
	if state.failed {
		return fmt.Errorf(
			"migration Job %s failed; delete it after fixing the root cause, then rerun bootstrap: kubectl -n %s delete job/%s",
			jobName, c.namespace, jobName,
		)
	}
	return fmt.Errorf(
		"migration Job %s is not complete; inspect diagnostics above or delete it and rerun bootstrap: kubectl -n %s delete job/%s",
		jobName, c.namespace, jobName,
	)
}

func readFile(path string) ([]byte, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return content, nil
}

func sumHex(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func sha256sumLine(path string, content []byte) string {
	return sumHex(content) + "  " + path + "\n"
}

func render(template []byte, values map[string]string) []byte {
	out := string(template)
	for placeholder, value := range values {
		out = strings.ReplaceAll(out, placeholder, value)
	}
	return []byte(out)
}

func nowUTC(now func() time.Time) time.Time {
	if now == nil {
		return time.Now().UTC()
	}
	return now().UTC()
}

// Migrate creates and waits for the checksum-addressed migration Job.
func Migrate(ctx context.Context, opts MigrateOptions) error {
	image := opts.Image
	if image == "" {
		image = defaultMigrationImage
	}
	if err := validate.Image(image); err != nil {
		return err
	}
	if err := validate.RunnerID(opts.RunnerID); err != nil {
		return err
	}
	c, err := common(opts.Runner, opts.Root, opts.Namespace, opts.Timeout, "3m", opts.Stdout, opts.Stderr)
	if err != nil {
		return err
	}

	templatePath := filepath.Join(c.root, "deploy", "postgres", "migration-job.yaml.tpl")
	template, err := readFile(templatePath)
	if err != nil {
		return err
	}
	migrationDir := filepath.Join(c.root, "migrations")
	entries, err := os.ReadDir(migrationDir)
	if err != nil {
		return fmt.Errorf("read migrations: %w", err)
	}
	var names []string
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".sql" || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return fmt.Errorf("inspect migration %s: %w", entry.Name(), infoErr)
		}
		if info.Mode().IsRegular() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return fmt.Errorf("no migrations found")
	}

	h := sha256.New()
	fmt.Fprintf(h, "runner=%s\nimage=%s\njob-template=%s\n", opts.RunnerID, image, sumHex(template))
	files := make([]configMapFile, 0, len(names))
	for _, name := range names {
		if err := validate.MigrationFilename(name); err != nil {
			return err
		}
		path := filepath.Join(migrationDir, name)
		content, readErr := readFile(path)
		if readErr != nil {
			return readErr
		}
		_, _ = h.Write([]byte(name))
		_, _ = h.Write([]byte{0})
		fmt.Fprintln(h, sumHex(content))
		files = append(files, configMapFile{key: name, path: path})
	}
	bundleSHA := hex.EncodeToString(h.Sum(nil))
	shortSHA := bundleSHA[:16]
	configMapName := "sandtrap-migrations-" + shortSHA
	jobName := "sandtrap-migrate-" + shortSHA

	if _, getErr := kubectlOutput(ctx, c, "-n", c.namespace, "get", "job", jobName); getErr == nil {
		return handleExistingMigrationJob(ctx, c, jobName, bundleSHA)
	}

	created, err := ensureImmutableConfigMap(
		ctx, c, configMapName, files, "sandtrap.dev/migration-bundle-sha256", bundleSHA,
	)
	if err != nil {
		return err
	}
	if !created {
		existingSHA, getErr := kubectlOutput(ctx, c,
			"-n", c.namespace, "get", "configmap", configMapName,
			"-o", `jsonpath={.metadata.annotations.sandtrap\.dev/migration-bundle-sha256}`,
		)
		if getErr != nil {
			return fmt.Errorf("read ConfigMap %s checksum: %w", configMapName, getErr)
		}
		immutable, immutableErr := kubectlOutput(ctx, c,
			"-n", c.namespace, "get", "configmap", configMapName,
			"-o", `jsonpath={.immutable}`,
		)
		if immutableErr != nil {
			return fmt.Errorf("read ConfigMap %s immutability: %w", configMapName, immutableErr)
		}
		if strings.TrimSpace(string(existingSHA)) != bundleSHA || strings.TrimSpace(string(immutable)) != "true" {
			return fmt.Errorf("ConfigMap %s does not match bundle %s", configMapName, bundleSHA)
		}
	}

	jobManifest := render(template, map[string]string{
		"__JOB_NAME__":        jobName,
		"__NAMESPACE__":       c.namespace,
		"__BUNDLE_SHA__":      bundleSHA,
		"__RUNNER_ID__":       opts.RunnerID,
		"__IMAGE__":           image,
		"__CONFIG_MAP_NAME__": configMapName,
	})
	if err := applyYAML(ctx, c, jobManifest, io.Discard); err != nil {
		return err
	}
	if err := waitForJob(ctx, c, jobName,
		fmt.Sprintf("Migration Job %s did not complete; controller rollout is blocked.", jobName),
	); err != nil {
		return err
	}
	if err := kubectlRun(ctx, c,
		[]string{"-n", c.namespace, "logs", "job/" + jobName, "--tail=100"},
		nil, c.stdout, c.stderr,
	); err != nil {
		return fmt.Errorf("read migration Job logs: %w", err)
	}
	fmt.Fprintf(c.stdout, "Migration bundle %s completed.\n", shortSHA)
	return nil
}

// VerifyPrivileges runs a fresh checksum-addressed controller privilege check.
func VerifyPrivileges(ctx context.Context, opts VerifyPrivilegesOptions) error {
	image := opts.Image
	if image == "" {
		image = defaultPrivilegeImage
	}
	if err := validate.Image(image); err != nil {
		return err
	}
	c, err := common(opts.Runner, opts.Root, opts.Namespace, opts.Timeout, "3m", opts.Stdout, opts.Stderr)
	if err != nil {
		return err
	}

	sqlPath := filepath.Join(c.root, "deploy", "postgres", "privilege-check.sql")
	templatePath := filepath.Join(c.root, "deploy", "postgres", "privilege-check-job.yaml.tpl")
	sql, err := readFile(sqlPath)
	if err != nil {
		return err
	}
	template, err := readFile(templatePath)
	if err != nil {
		return err
	}
	contractInput := sha256sumLine(sqlPath, sql) + sha256sumLine(templatePath, template) + "image=" + image + "\n"
	contractSHA := sumHex([]byte(contractInput))
	shortSHA := contractSHA[:16]
	configMapName := "sandtrap-db-privileges-" + shortSHA
	jobName := "sandtrap-db-privileges-" + shortSHA + "-" + nowUTC(opts.Now).Format("20060102150405")

	if _, err := ensureImmutableConfigMap(
		ctx, c, configMapName,
		[]configMapFile{{key: "privilege-check.sql", path: sqlPath}},
		"sandtrap.dev/privilege-contract-sha256", contractSHA,
	); err != nil {
		return err
	}
	if _, getErr := kubectlOutput(ctx, c, "-n", c.namespace, "get", "job", jobName); getErr != nil {
		jobManifest := render(template, map[string]string{
			"__JOB_NAME__":        jobName,
			"__NAMESPACE__":       c.namespace,
			"__CONTRACT_SHA__":    contractSHA,
			"__CONFIG_MAP_NAME__": configMapName,
			"__IMAGE__":           image,
		})
		if err := applyYAML(ctx, c, jobManifest, io.Discard); err != nil {
			return err
		}
	}
	if err := waitForJob(ctx, c, jobName,
		"Controller privilege verification failed; controller rollout is blocked.",
	); err != nil {
		return err
	}
	if err := kubectlRun(ctx, c,
		[]string{"-n", c.namespace, "logs", "job/" + jobName, "--tail=100"},
		nil, c.stdout, c.stderr,
	); err != nil {
		return fmt.Errorf("read privilege Job logs: %w", err)
	}
	return nil
}

// Backup applies the backup schedule and proves it with one manual Job.
func Backup(ctx context.Context, opts BackupOptions) error {
	c, err := common(opts.Runner, opts.Root, opts.Namespace, opts.Timeout, "10m", opts.Stdout, opts.Stderr)
	if err != nil {
		return err
	}
	manifest, err := readFile(filepath.Join(c.root, "deploy", "postgres", "backup.yaml"))
	if err != nil {
		return err
	}
	manifest = []byte(strings.ReplaceAll(
		string(manifest), "namespace: sandtrap-system", "namespace: "+c.namespace,
	))
	if err := applyYAML(ctx, c, manifest, c.stdout); err != nil {
		return err
	}

	jobName := "sandtrap-postgresql-backup-manual-" + nowUTC(opts.Now).Format("20060102150405")
	if err := kubectlRun(ctx, c,
		[]string{"-n", c.namespace, "create", "job", jobName, "--from=cronjob/sandtrap-postgresql-backup"},
		nil, io.Discard, c.stderr,
	); err != nil {
		return fmt.Errorf("create backup Job: %w", err)
	}
	if err := waitForJob(ctx, c, jobName,
		fmt.Sprintf("PostgreSQL backup Job %s failed or timed out.", jobName),
	); err != nil {
		return err
	}
	if err := kubectlRun(ctx, c,
		[]string{"-n", c.namespace, "logs", "job/" + jobName, "--tail=20"},
		nil, c.stdout, c.stderr,
	); err != nil {
		return fmt.Errorf("read backup Job logs: %w", err)
	}
	return nil
}

// RestoreDrill restores the newest backup into an isolated Job and writes evidence.
func RestoreDrill(ctx context.Context, opts RestoreDrillOptions) error {
	c, err := common(opts.Runner, opts.Root, opts.Namespace, opts.Timeout, "15m", opts.Stdout, opts.Stderr)
	if err != nil {
		return err
	}
	if _, err := kubectlOutput(ctx, c,
		"-n", c.namespace, "get", "pvc", "sandtrap-postgresql-backups",
	); err != nil {
		return fmt.Errorf("backup PVC is unavailable: %w", err)
	}

	rolePath := filepath.Join(c.root, "deploy", "postgres", "role-contract.sql")
	privilegePath := filepath.Join(c.root, "deploy", "postgres", "privilege-check.sql")
	templatePath := filepath.Join(c.root, "deploy", "postgres", "restore-drill-job.yaml.tpl")
	roleSQL, err := readFile(rolePath)
	if err != nil {
		return err
	}
	privilegeSQL, err := readFile(privilegePath)
	if err != nil {
		return err
	}
	template, err := readFile(templatePath)
	if err != nil {
		return err
	}
	contractInput := sha256sumLine(rolePath, roleSQL) +
		sha256sumLine(privilegePath, privilegeSQL) +
		sha256sumLine(templatePath, template)
	contractSHA := sumHex([]byte(contractInput))
	configMapName := "sandtrap-restore-contract-" + contractSHA[:12]
	stamp := nowUTC(opts.Now).Format("20060102T150405Z")
	jobName := "sandtrap-restore-drill-" + strings.ToLower(stamp)

	if _, err := ensureImmutableConfigMap(
		ctx, c, configMapName,
		[]configMapFile{
			{key: "role-contract.sql", path: rolePath},
			{key: "privilege-check.sql", path: privilegePath},
		},
		"sandtrap.dev/restore-contract-sha256", contractSHA,
	); err != nil {
		return err
	}
	jobManifest := render(template, map[string]string{
		"__JOB_NAME__":        jobName,
		"__NAMESPACE__":       c.namespace,
		"__CONTRACT_SHA__":    contractSHA,
		"__CONFIG_MAP_NAME__": configMapName,
	})
	if err := applyYAML(ctx, c, jobManifest, io.Discard); err != nil {
		return err
	}
	if err := waitForJob(ctx, c, jobName,
		"PostgreSQL restore drill failed; evidence was not recorded.",
	); err != nil {
		return err
	}
	logs, err := kubectlOutput(ctx, c,
		"-n", c.namespace, "logs", "job/"+jobName, "--tail=100",
	)
	if err != nil {
		return fmt.Errorf("read restore Job logs: %w", err)
	}
	evidence, err := parseRestoreEvidence(string(logs))
	if err != nil {
		return err
	}

	evidenceDir := opts.EvidenceDir
	if evidenceDir == "" {
		evidenceDir = filepath.Join(c.root, "docs", "operations", "postgres-restore-drills")
	}
	operator := opts.Operator
	if operator == "" {
		current, currentErr := user.Current()
		if currentErr != nil {
			return fmt.Errorf("determine operator: %w", currentErr)
		}
		operator = current.Username
	}
	if err := os.MkdirAll(evidenceDir, 0o755); err != nil {
		return fmt.Errorf("create evidence directory: %w", err)
	}
	evidencePath := filepath.Join(evidenceDir, stamp+".md")
	content := fmt.Sprintf(`# PostgreSQL restore drill — %s

- Result: pass
- Source backup: %s
- Target: disposable in-cluster PostgreSQL process with isolated %s
- PostgreSQL major version: %s
- Verified migration rows: %s
- Recovery duration: %s
- Operator: %s
- Verification: checksum, empty-target restore, migration ledger, representative schema objects, foreign keys, indexes, and controller least-privilege contract
- Cleanup: Job has a seven-day TTL; its PostgreSQL process stopped before completion and its data is ephemeral
`,
		stamp,
		"`"+evidence["backup"]+"`",
		"`emptyDir`",
		"`"+evidence["postgres_major"]+"`",
		"`"+evidence["migration_count"]+"`",
		"`"+evidence["duration_seconds"]+"s`",
		"`"+operator+"`",
	)
	if err := os.WriteFile(evidencePath, []byte(content), 0o644); err != nil {
		return fmt.Errorf("write restore evidence: %w", err)
	}
	fmt.Fprintf(c.stdout, "Restore drill passed; evidence: %s\n", evidencePath)
	return nil
}

func parseRestoreEvidence(logs string) (map[string]string, error) {
	for _, line := range strings.Split(logs, "\n") {
		if !strings.HasPrefix(line, "RESTORE_EVIDENCE ") {
			continue
		}
		values := make(map[string]string)
		for _, field := range strings.Fields(strings.TrimPrefix(line, "RESTORE_EVIDENCE ")) {
			key, value, ok := strings.Cut(field, "=")
			if ok {
				values[key] = value
			}
		}
		if values["result"] != "pass" {
			continue
		}
		for _, key := range []string{"backup", "postgres_major", "migration_count", "duration_seconds"} {
			if values[key] == "" {
				return nil, fmt.Errorf("restore Job returned incomplete passing evidence")
			}
		}
		return values, nil
	}
	return nil, fmt.Errorf("restore Job returned no passing evidence")
}
