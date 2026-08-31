package postgres

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sandtrap/platform/internal/ops/opexec"
)

const testRunnerID = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func fixtureRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module github.com/sandtrap/platform\n",
		"deploy/postgres/migration-job.yaml.tpl": `kind: Job
metadata:
  name: __JOB_NAME__
  namespace: __NAMESPACE__
  annotations:
    bundle: __BUNDLE_SHA__
    runner: __RUNNER_ID__
spec:
  image: __IMAGE__
  config: __CONFIG_MAP_NAME__
  template:
    spec:
      imagePullSecrets:
        - name: ghcr-pull
`,
		"deploy/postgres/privilege-check.sql":          "SELECT 'privilege';\n",
		"deploy/postgres/role-contract.sql":            "SELECT 'role';\n",
		"deploy/postgres/privilege-check-job.yaml.tpl": "name: __JOB_NAME__\nnamespace: __NAMESPACE__\nsha: __CONTRACT_SHA__\nconfig: __CONFIG_MAP_NAME__\nimage: __IMAGE__\n",
		"deploy/postgres/restore-drill-job.yaml.tpl":   "name: __JOB_NAME__\nnamespace: __NAMESPACE__\nsha: __CONTRACT_SHA__\nconfig: __CONFIG_MAP_NAME__\n",
		"deploy/postgres/backup.yaml":                  "namespace: sandtrap-system\nvalue: keep\nnamespace: sandtrap-system\n",
		"migrations/0002_second.sql":                   "SELECT 2;\n",
		"migrations/0001_first.sql":                    "SELECT 1;\n",
	}
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func digest(content []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(content))
}

func migrationBundle(t *testing.T, root, runnerID, image string) string {
	t.Helper()
	template, err := os.ReadFile(filepath.Join(root, "deploy/postgres/migration-job.yaml.tpl"))
	if err != nil {
		t.Fatal(err)
	}
	input := "runner=" + runnerID + "\nimage=" + image + "\njob-template=" + digest(template) + "\n"
	for _, name := range []string{"0001_first.sql", "0002_second.sql"} {
		content, readErr := os.ReadFile(filepath.Join(root, "migrations", name))
		if readErr != nil {
			t.Fatal(readErr)
		}
		input += name + "\x00" + digest(content) + "\n"
	}
	return digest([]byte(input))
}

func contractDigest(t *testing.T, paths []string, suffix string) string {
	t.Helper()
	var input strings.Builder
	for _, path := range paths {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&input, "%s  %s\n", digest(content), path)
	}
	input.WriteString(suffix)
	return digest([]byte(input.String()))
}

func key(args ...string) string {
	return strings.TrimSpace("kubectl " + strings.Join(args, " "))
}

func findCommands(r *opexec.FakeRunner, wantArgs ...string) []opexec.Recorded {
	var found []opexec.Recorded
	for _, command := range r.Commands {
		if command.Name == "kubectl" && strings.Join(command.Args, "\x00") == strings.Join(wantArgs, "\x00") {
			found = append(found, command)
		}
	}
	return found
}

func TestMigrateCreatesImmutableBundleAndJob(t *testing.T) {
	root := fixtureRoot(t)
	bundle := migrationBundle(t, root, testRunnerID, defaultMigrationImage)
	short := bundle[:16]
	configName := "sandtrap-migrations-" + short
	jobName := "sandtrap-migrate-" + short
	createArgs := []string{
		"-n", defaultNamespace, "create", "configmap", configName,
		"--from-file=0001_first.sql=" + filepath.Join(root, "migrations/0001_first.sql"),
		"--from-file=0002_second.sql=" + filepath.Join(root, "migrations/0002_second.sql"),
		"--dry-run=client", "-o", "yaml",
	}
	r := &opexec.FakeRunner{
		StdinCapture: true,
		Outputs: map[string]opexec.OutputResult{
			key("-n", defaultNamespace, "get", "job", jobName):          {Err: errors.New("not found")},
			key("-n", defaultNamespace, "get", "configmap", configName): {Err: errors.New("not found")},
			key(createArgs...): {Data: []byte("kind: ConfigMap\nmetadata:\n  name: " + configName + "\n")},
		},
	}
	if err := Migrate(context.Background(), MigrateOptions{
		Runner: r, Root: root, RunnerID: testRunnerID,
	}); err != nil {
		t.Fatal(err)
	}

	if got := findCommands(r, createArgs...); len(got) != 1 {
		t.Fatalf("ConfigMap create argv not found in %#v", r.Commands)
	}
	applies := findCommands(r, "apply", "-f", "-")
	if len(applies) != 2 {
		t.Fatalf("apply count = %d; commands %#v", len(applies), r.Commands)
	}
	if !strings.Contains(applies[0].Stdin, "kind: ConfigMap") {
		t.Fatalf("ConfigMap apply stdin = %q", applies[0].Stdin)
	}
	for _, want := range []string{jobName, defaultNamespace, bundle, testRunnerID, defaultMigrationImage, configName} {
		if !strings.Contains(applies[1].Stdin, want) {
			t.Errorf("Job YAML missing %q:\n%s", want, applies[1].Stdin)
		}
	}
	if !strings.Contains(applies[1].Stdin, "name: ghcr-pull") {
		t.Fatalf("Job YAML missing ghcr-pull imagePullSecret:\n%s", applies[1].Stdin)
	}
	if strings.Contains(applies[1].Stdin, "__") {
		t.Fatalf("unrendered Job YAML:\n%s", applies[1].Stdin)
	}
	if len(findCommands(r, "-n", defaultNamespace, "wait", "--for=condition=Complete", "job/"+jobName, "--timeout=3m")) != 1 {
		t.Fatal("migration wait argv missing")
	}
}

func TestMigrateExistingJobRules(t *testing.T) {
	root := fixtureRoot(t)
	bundle := migrationBundle(t, root, testRunnerID, defaultMigrationImage)
	jobName := "sandtrap-migrate-" + bundle[:16]
	tests := []struct {
		name       string
		annotation string
		complete   string
		active     string
		failed     string
		wantErr    bool
		wantWait   bool
	}{
		{name: "complete short circuit", annotation: bundle, complete: "True"},
		{name: "checksum mismatch", annotation: strings.Repeat("b", 64), complete: "True", wantErr: true},
		{name: "waits for active job", annotation: bundle, active: "1", wantWait: true},
		{name: "reports failed job", annotation: bundle, failed: "1", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := &opexec.FakeRunner{Outputs: map[string]opexec.OutputResult{
				key("-n", defaultNamespace, "get", "job", jobName): {Data: []byte{}},
				key("-n", defaultNamespace, "get", "job", jobName, "-o", `jsonpath={.metadata.annotations.sandtrap\.dev/migration-bundle-sha256}`): {Data: []byte(tc.annotation)},
				key("-n", defaultNamespace, "get", "job", jobName, "-o", `jsonpath={.status.conditions[?(@.type=="Complete")].status}`):            {Data: []byte(tc.complete)},
				key("-n", defaultNamespace, "get", "job", jobName, "-o", `jsonpath={.status.active}`):                                                  {Data: []byte(tc.active)},
				key("-n", defaultNamespace, "get", "job", jobName, "-o", `jsonpath={.status.failed}`):                                                  {Data: []byte(tc.failed)},
			}}
			err := Migrate(context.Background(), MigrateOptions{
				Runner: r, Root: root, RunnerID: testRunnerID,
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantWait {
				if len(findCommands(r, "-n", defaultNamespace, "wait", "--for=condition=Complete", "job/"+jobName, "--timeout=3m")) != 1 {
					t.Fatalf("expected wait for active job: %#v", r.Commands)
				}
				return
			}
			if tc.failed != "" {
				if len(findCommands(r, "-n", defaultNamespace, "describe", "job/"+jobName)) != 1 {
					t.Fatalf("expected describe for failed job: %#v", r.Commands)
				}
				return
			}
			if len(r.Commands) > 6 {
				t.Fatalf("existing Job should not mutate cluster: %#v", r.Commands)
			}
		})
	}
}

func TestMigrateReusesMatchingImmutableConfigMap(t *testing.T) {
	root := fixtureRoot(t)
	bundle := migrationBundle(t, root, testRunnerID, defaultMigrationImage)
	configName := "sandtrap-migrations-" + bundle[:16]
	jobName := "sandtrap-migrate-" + bundle[:16]
	r := &opexec.FakeRunner{
		StdinCapture: true,
		Outputs: map[string]opexec.OutputResult{
			key("-n", defaultNamespace, "get", "job", jobName):          {Err: errors.New("not found")},
			key("-n", defaultNamespace, "get", "configmap", configName): {Data: []byte{}},
			key("-n", defaultNamespace, "get", "configmap", configName, "-o", `jsonpath={.metadata.annotations.sandtrap\.dev/migration-bundle-sha256}`): {Data: []byte(bundle)},
			key("-n", defaultNamespace, "get", "configmap", configName, "-o", `jsonpath={.immutable}`):                                                  {Data: []byte("true")},
		},
	}
	if err := Migrate(context.Background(), MigrateOptions{
		Runner: r, Root: root, RunnerID: testRunnerID,
	}); err != nil {
		t.Fatal(err)
	}
	if got := findCommands(r, "apply", "-f", "-"); len(got) != 1 || !strings.Contains(got[0].Stdin, jobName) {
		t.Fatalf("expected only Job apply, got %#v", got)
	}
}

func TestMigrateValidationAndMigrationFiles(t *testing.T) {
	root := fixtureRoot(t)
	tests := []struct {
		name string
		opts MigrateOptions
	}{
		{name: "image", opts: MigrateOptions{Root: root, RunnerID: testRunnerID, Image: "bad image"}},
		{name: "runner id", opts: MigrateOptions{Root: root, RunnerID: "bad"}},
		{name: "namespace", opts: MigrateOptions{Root: root, RunnerID: testRunnerID, Namespace: "Bad"}},
		{name: "timeout", opts: MigrateOptions{Root: root, RunnerID: testRunnerID, Timeout: "0m"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.opts.Runner = &opexec.FakeRunner{}
			if err := Migrate(context.Background(), tc.opts); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}

	t.Run("no migrations", func(t *testing.T) {
		noMigrations := fixtureRoot(t)
		if err := os.RemoveAll(filepath.Join(noMigrations, "migrations")); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(noMigrations, "migrations"), 0o755); err != nil {
			t.Fatal(err)
		}
		err := Migrate(context.Background(), MigrateOptions{
			Runner: &opexec.FakeRunner{}, Root: noMigrations, RunnerID: testRunnerID,
		})
		if err == nil || !strings.Contains(err.Error(), "no migrations") {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("invalid filename", func(t *testing.T) {
		if err := os.Rename(
			filepath.Join(root, "migrations/0001_first.sql"),
			filepath.Join(root, "migrations/bad.sql"),
		); err != nil {
			t.Fatal(err)
		}
		err := Migrate(context.Background(), MigrateOptions{
			Runner: &opexec.FakeRunner{}, Root: root, RunnerID: testRunnerID,
		})
		if err == nil || !strings.Contains(err.Error(), "invalid migration") {
			t.Fatalf("got %v", err)
		}
	})
}

func TestVerifyPrivilegesCreatesConfigMapAndTimestampedJob(t *testing.T) {
	root := fixtureRoot(t)
	now := time.Date(2026, 8, 23, 9, 7, 5, 0, time.FixedZone("offset", 3600))
	sqlPath := filepath.Join(root, "deploy/postgres/privilege-check.sql")
	templatePath := filepath.Join(root, "deploy/postgres/privilege-check-job.yaml.tpl")
	contract := contractDigest(t, []string{sqlPath, templatePath}, "image="+defaultPrivilegeImage+"\n")
	configName := "sandtrap-db-privileges-" + contract[:16]
	jobName := "sandtrap-db-privileges-" + contract[:16] + "-20260823080705"
	createArgs := []string{
		"-n", defaultNamespace, "create", "configmap", configName,
		"--from-file=privilege-check.sql=" + sqlPath, "--dry-run=client", "-o", "yaml",
	}
	r := &opexec.FakeRunner{
		StdinCapture: true,
		Outputs: map[string]opexec.OutputResult{
			key("-n", defaultNamespace, "get", "configmap", configName): {Err: errors.New("not found")},
			key(createArgs...): {Data: []byte("kind: ConfigMap\n")},
			key("-n", defaultNamespace, "get", "job", jobName): {Err: errors.New("not found")},
		},
	}
	if err := VerifyPrivileges(context.Background(), VerifyPrivilegesOptions{
		Runner: r, Root: root, Now: func() time.Time { return now },
	}); err != nil {
		t.Fatal(err)
	}
	if len(findCommands(r, createArgs...)) != 1 {
		t.Fatalf("privilege ConfigMap argv missing: %#v", r.Commands)
	}
	applies := findCommands(r, "apply", "-f", "-")
	if len(applies) != 2 {
		t.Fatalf("apply count = %d", len(applies))
	}
	for _, want := range []string{jobName, contract, configName, defaultPrivilegeImage} {
		if !strings.Contains(applies[1].Stdin, want) {
			t.Errorf("privilege Job YAML missing %q:\n%s", want, applies[1].Stdin)
		}
	}
}

func TestBackupCreatesManualJobAndRendersNamespace(t *testing.T) {
	root := fixtureRoot(t)
	now := time.Date(2026, 8, 23, 21, 14, 15, 0, time.UTC)
	jobName := "sandtrap-postgresql-backup-manual-20260823211415"
	r := &opexec.FakeRunner{StdinCapture: true}
	if err := Backup(context.Background(), BackupOptions{
		Runner: r, Root: root, Namespace: "custom-system",
		Now: func() time.Time { return now },
	}); err != nil {
		t.Fatal(err)
	}
	applies := findCommands(r, "apply", "-f", "-")
	if len(applies) != 1 || strings.Count(applies[0].Stdin, "namespace: custom-system") != 2 {
		t.Fatalf("backup apply stdin = %#v", applies)
	}
	if len(findCommands(r,
		"-n", "custom-system", "create", "job", jobName,
		"--from=cronjob/sandtrap-postgresql-backup",
	)) != 1 {
		t.Fatalf("manual backup create missing: %#v", r.Commands)
	}
	if len(findCommands(r,
		"-n", "custom-system", "logs", "job/"+jobName, "--tail=20",
	)) != 1 {
		t.Fatal("backup success logs missing")
	}
}

func TestWaitFailureDumpsJobLogs(t *testing.T) {
	c := commonOptions{
		runner: &opexec.FakeRunner{RunResults: map[string]error{
			key("-n", defaultNamespace, "wait", "--for=condition=Complete", "job/job-one", "--timeout=4m"): errors.New("timed out"),
		}},
		namespace: defaultNamespace, timeout: "4m", stdout: io.Discard, stderr: io.Discard,
	}
	err := waitForJob(context.Background(), c, "job-one", "failed")
	if err == nil {
		t.Fatal("expected wait error")
	}
	r := c.runner.(*opexec.FakeRunner)
	if len(findCommands(r, "-n", defaultNamespace, "logs", "job/job-one", "--all-containers=true", "--tail=100")) != 1 {
		t.Fatalf("failure logs missing: %#v", r.Commands)
	}
}

func TestEnsureImmutableConfigMapErrors(t *testing.T) {
	createArgs := []string{
		"-n", defaultNamespace, "create", "configmap", "test-config",
		"--from-file=test.sql=/tmp/test.sql", "--dry-run=client", "-o", "yaml",
	}
	tests := []struct {
		name       string
		outputs    map[string]opexec.OutputResult
		runResults map[string]error
	}{
		{
			name: "create",
			outputs: map[string]opexec.OutputResult{
				key("-n", defaultNamespace, "get", "configmap", "test-config"): {Err: errors.New("absent")},
				key(createArgs...): {Err: errors.New("create failed")},
			},
		},
		{
			name: "apply",
			outputs: map[string]opexec.OutputResult{
				key("-n", defaultNamespace, "get", "configmap", "test-config"): {Err: errors.New("absent")},
				key(createArgs...): {Data: []byte("yaml")},
			},
			runResults: map[string]error{key("apply", "-f", "-"): errors.New("apply failed")},
		},
		{
			name: "annotate",
			outputs: map[string]opexec.OutputResult{
				key("-n", defaultNamespace, "get", "configmap", "test-config"): {Err: errors.New("absent")},
				key(createArgs...): {Data: []byte("yaml")},
			},
			runResults: map[string]error{
				key("-n", defaultNamespace, "annotate", "configmap", "test-config", "test/sha=value", "--overwrite"): errors.New("annotate failed"),
			},
		},
		{
			name: "patch",
			outputs: map[string]opexec.OutputResult{
				key("-n", defaultNamespace, "get", "configmap", "test-config"): {Err: errors.New("absent")},
				key(createArgs...): {Data: []byte("yaml")},
			},
			runResults: map[string]error{
				key("-n", defaultNamespace, "patch", "configmap", "test-config", "--type=merge", "-p", `{"immutable":true}`): errors.New("patch failed"),
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := &opexec.FakeRunner{Outputs: tc.outputs, RunResults: tc.runResults}
			c := commonOptions{
				runner: r, namespace: defaultNamespace, stdout: io.Discard, stderr: io.Discard,
			}
			_, err := ensureImmutableConfigMap(
				context.Background(), c, "test-config",
				[]configMapFile{{key: "test.sql", path: "/tmp/test.sql"}},
				"test/sha", "value",
			)
			if err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestBackupFailures(t *testing.T) {
	tests := []struct {
		name       string
		runResults map[string]error
	}{
		{
			name:       "apply",
			runResults: map[string]error{key("apply", "-f", "-"): errors.New("apply")},
		},
		{
			name: "create",
			runResults: map[string]error{
				key("-n", defaultNamespace, "create", "job", "sandtrap-postgresql-backup-manual-20260823211415", "--from=cronjob/sandtrap-postgresql-backup"): errors.New("create"),
			},
		},
		{
			name: "wait",
			runResults: map[string]error{
				key("-n", defaultNamespace, "wait", "--for=condition=Complete", "job/sandtrap-postgresql-backup-manual-20260823211415", "--timeout=10m"): errors.New("wait"),
			},
		},
		{
			name: "logs",
			runResults: map[string]error{
				key("-n", defaultNamespace, "logs", "job/sandtrap-postgresql-backup-manual-20260823211415", "--tail=20"): errors.New("logs"),
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := &opexec.FakeRunner{RunResults: tc.runResults}
			err := Backup(context.Background(), BackupOptions{
				Runner: r, Root: fixtureRoot(t),
				Now: func() time.Time { return time.Date(2026, 8, 23, 21, 14, 15, 0, time.UTC) },
			})
			if err == nil {
				t.Fatal("expected error")
			}
		})
	}
	t.Run("missing manifest", func(t *testing.T) {
		root := fixtureRoot(t)
		if err := os.Remove(filepath.Join(root, "deploy/postgres/backup.yaml")); err != nil {
			t.Fatal(err)
		}
		if err := Backup(context.Background(), BackupOptions{
			Runner: &opexec.FakeRunner{}, Root: root,
		}); err == nil {
			t.Fatal("expected error")
		}
	})
}

func TestRestoreDrillParsesLogsAndWritesEvidence(t *testing.T) {
	root := fixtureRoot(t)
	evidenceDir := filepath.Join(t.TempDir(), "evidence")
	now := time.Date(2026, 8, 23, 21, 14, 15, 0, time.UTC)
	rolePath := filepath.Join(root, "deploy/postgres/role-contract.sql")
	privilegePath := filepath.Join(root, "deploy/postgres/privilege-check.sql")
	templatePath := filepath.Join(root, "deploy/postgres/restore-drill-job.yaml.tpl")
	contract := contractDigest(t, []string{rolePath, privilegePath, templatePath}, "")
	configName := "sandtrap-restore-contract-" + contract[:12]
	jobName := "sandtrap-restore-drill-20260823t211415z"
	createArgs := []string{
		"-n", defaultNamespace, "create", "configmap", configName,
		"--from-file=role-contract.sql=" + rolePath,
		"--from-file=privilege-check.sql=" + privilegePath,
		"--dry-run=client", "-o", "yaml",
	}
	r := &opexec.FakeRunner{
		StdinCapture: true,
		Outputs: map[string]opexec.OutputResult{
			key("-n", defaultNamespace, "get", "pvc", "sandtrap-postgresql-backups"): {Data: []byte("ok")},
			key("-n", defaultNamespace, "get", "configmap", configName):              {Err: errors.New("not found")},
			key(createArgs...): {Data: []byte("kind: ConfigMap\n")},
			key("-n", defaultNamespace, "logs", "job/"+jobName, "--tail=100"): {
				Data: []byte("setup\nRESTORE_EVIDENCE backup=sandtrap_control-1.dump postgres_major=17 migration_count=4 duration_seconds=12 result=pass\n"),
			},
		},
	}
	if err := RestoreDrill(context.Background(), RestoreDrillOptions{
		Runner: r, Root: root, EvidenceDir: evidenceDir, Operator: "maintainer",
		Now: func() time.Time { return now },
	}); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(evidenceDir, "20260823T211415Z.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"`sandtrap_control-1.dump`", "`17`", "`4`", "`12s`", "`maintainer`",
	} {
		if !strings.Contains(string(content), want) {
			t.Errorf("evidence missing %q:\n%s", want, content)
		}
	}
	applies := findCommands(r, "apply", "-f", "-")
	if len(applies) != 2 || !strings.Contains(applies[1].Stdin, jobName) || !strings.Contains(applies[1].Stdin, contract) {
		t.Fatalf("restore applies = %#v", applies)
	}
}

func TestRestoreDrillDefaultsEvidenceLocationAndOperator(t *testing.T) {
	root := fixtureRoot(t)
	now := time.Date(2026, 8, 23, 21, 14, 15, 0, time.UTC)
	rolePath := filepath.Join(root, "deploy/postgres/role-contract.sql")
	privilegePath := filepath.Join(root, "deploy/postgres/privilege-check.sql")
	templatePath := filepath.Join(root, "deploy/postgres/restore-drill-job.yaml.tpl")
	contract := contractDigest(t, []string{rolePath, privilegePath, templatePath}, "")
	configName := "sandtrap-restore-contract-" + contract[:12]
	jobName := "sandtrap-restore-drill-20260823t211415z"
	r := &opexec.FakeRunner{Outputs: map[string]opexec.OutputResult{
		key("-n", defaultNamespace, "get", "pvc", "sandtrap-postgresql-backups"): {Data: []byte("ok")},
		key("-n", defaultNamespace, "get", "configmap", configName):              {Data: []byte("exists")},
		key("-n", defaultNamespace, "logs", "job/"+jobName, "--tail=100"): {
			Data: []byte("RESTORE_EVIDENCE backup=backup.dump postgres_major=17 migration_count=2 duration_seconds=3 result=pass\n"),
		},
	}}
	if err := RestoreDrill(context.Background(), RestoreDrillOptions{
		Runner: r, Root: root, Now: func() time.Time { return now },
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(
		root, "docs/operations/postgres-restore-drills/20260823T211415Z.md",
	)); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreDrillRejectsMissingPVCAndBadEvidence(t *testing.T) {
	t.Run("pvc", func(t *testing.T) {
		r := &opexec.FakeRunner{Outputs: map[string]opexec.OutputResult{
			key("-n", defaultNamespace, "get", "pvc", "sandtrap-postgresql-backups"): {Err: errors.New("missing")},
		}}
		if err := RestoreDrill(context.Background(), RestoreDrillOptions{
			Runner: r, Root: fixtureRoot(t),
		}); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("evidence", func(t *testing.T) {
		root := fixtureRoot(t)
		rolePath := filepath.Join(root, "deploy/postgres/role-contract.sql")
		privilegePath := filepath.Join(root, "deploy/postgres/privilege-check.sql")
		templatePath := filepath.Join(root, "deploy/postgres/restore-drill-job.yaml.tpl")
		contract := contractDigest(t, []string{rolePath, privilegePath, templatePath}, "")
		configName := "sandtrap-restore-contract-" + contract[:12]
		jobName := "sandtrap-restore-drill-20260823t211415z"
		r := &opexec.FakeRunner{Outputs: map[string]opexec.OutputResult{
			key("-n", defaultNamespace, "get", "pvc", "sandtrap-postgresql-backups"): {Data: []byte("ok")},
			key("-n", defaultNamespace, "get", "configmap", configName):              {Data: []byte("exists")},
			key("-n", defaultNamespace, "logs", "job/"+jobName, "--tail=100"):        {Data: []byte("no evidence")},
		}}
		if err := RestoreDrill(context.Background(), RestoreDrillOptions{
			Runner: r, Root: root,
			Now: func() time.Time { return time.Date(2026, 8, 23, 21, 14, 15, 0, time.UTC) },
		}); err == nil {
			t.Fatal("expected error")
		}
	})
}

func TestRestoreEvidenceFailures(t *testing.T) {
	tests := []struct {
		name string
		logs string
		want string
	}{
		{name: "missing", logs: "other output", want: "no passing"},
		{name: "failed", logs: "RESTORE_EVIDENCE backup=a result=fail", want: "no passing"},
		{name: "incomplete", logs: "RESTORE_EVIDENCE backup=a result=pass", want: "incomplete"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseRestoreEvidence(tc.logs); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestSharedHelpers(t *testing.T) {
	t.Run("resolve current repository", func(t *testing.T) {
		root, err := resolveRoot("")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("read missing file", func(t *testing.T) {
		if _, err := readFile(filepath.Join(t.TempDir(), "missing")); err == nil {
			t.Fatal("expected read error")
		}
	})
	t.Run("apply error", func(t *testing.T) {
		r := &opexec.FakeRunner{RunErr: errors.New("apply failed")}
		c := commonOptions{runner: r, stdout: io.Discard, stderr: io.Discard}
		if err := applyYAML(context.Background(), c, []byte("yaml"), io.Discard); err == nil {
			t.Fatal("expected apply error")
		}
	})
	t.Run("missing kubectl", func(t *testing.T) {
		_, err := common(
			&opexec.FakeRunner{Look: map[string]string{"kubectl": ""}},
			t.TempDir(), "", "", "3m", nil, nil,
		)
		if err == nil {
			t.Fatal("expected command error")
		}
	})
	t.Run("default clock", func(t *testing.T) {
		if nowUTC(nil).IsZero() {
			t.Fatal("default clock returned zero")
		}
	})
}
