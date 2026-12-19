package ciconfig

// These use the real docker daemon and throwaway PostgreSQL containers to check how test-local.sh
// handles its database. They are skipped unless TEST_LOCAL_REAL_DOCKER=1:
//
//	TEST_LOCAL_REAL_DOCKER=1 go test ./internal/ciconfig -run RealDocker -v -count=1

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func requireRealDocker(t *testing.T) string {
	t.Helper()
	if os.Getenv("TEST_LOCAL_REAL_DOCKER") != "1" {
		t.Skip("set TEST_LOCAL_REAL_DOCKER=1 to run test-local.sh against the real docker daemon")
	}
	path, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func output(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(context.Background(), name, args...).Output()
	if err != nil {
		t.Fatalf("%s %s: %v", name, strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out))
}

// dockerWrapper puts a docker on PATH that does `override` for one subcommand and is the real CLI
// for everything else.
func dockerWrapper(t *testing.T, realDocker, subcommand, override string) []string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/bash\nif [ \"$1\" = " + subcommand + " ]; then " + override + "; fi\nexec " + realDocker + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func runIntegrationJob(t *testing.T, environ []string) (string, int) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "bash", filepath.Join(repoRoot(t), "test-local.sh"), "postgres-integration")
	cmd.Env = environ
	out, _ := cmd.CombinedOutput()
	return string(out), cmd.ProcessState.ExitCode()
}

// startPostgres runs a throwaway server that trusts every login and waits until it takes them.
func startPostgres(t *testing.T, docker string) string {
	t.Helper()
	id := output(t, docker, "run", "-d", "--rm", "-e", "POSTGRES_HOST_AUTH_METHOD=trust", "-p", "127.0.0.1::5432", "postgres:17")
	t.Cleanup(func() { output(t, docker, "rm", "-f", "-v", id) })
	ready := time.Now().Add(time.Minute)
	for exec.CommandContext(context.Background(), docker, "exec", id, "pg_isready", "-h", "127.0.0.1", "-U", "postgres").Run() != nil {
		if time.Now().After(ready) {
			t.Fatal("database did not start")
		}
		time.Sleep(200 * time.Millisecond)
	}
	return id
}

// The published address can lead somewhere else than the container that was just created (a remote
// daemon, a port taken on this side). Here it leads to a trusting PostgreSQL that even has the
// run's role and database, with data in it, so only the identity check stands in the way.
func TestRealDockerWrongEndpointLeavesThatDatabaseIntact(t *testing.T) {
	docker := requireRealDocker(t)
	standIn := startPostgres(t, docker)
	address := output(t, docker, "port", standIn, "5432/tcp")
	named := filepath.Join(t.TempDir(), "name")

	// Asked for the new container's port: give the stand-in the same login, then answer with its address.
	psql := docker + " exec " + standIn + " psql -U postgres -q"
	override := strings.Join([]string{
		"name=$(" + docker + " inspect --format '{{range .Config.Env}}{{println .}}{{end}}' \"$2\" | sed -n s/^POSTGRES_USER=//p)",
		"echo \"$name\" >" + named,
		psql + " -c \"CREATE ROLE $name SUPERUSER LOGIN\" -c \"CREATE DATABASE $name OWNER $name\" >&2 || exit 1",
		psql + " -d \"$name\" -c 'CREATE TABLE public.review_marker (id int)' >&2 || exit 1",
		"echo " + address,
		"exit 0",
	}, "; ")
	out, code := runIntegrationJob(t, dockerWrapper(t, docker, "port", override))

	name, err := os.ReadFile(named)
	if err != nil {
		t.Fatalf("the run never asked for its port\n%s", out)
	}
	kept := output(t, docker, "exec", standIn, "psql", "-U", "postgres", "-d", strings.TrimSpace(string(name)),
		"-Atc", "SELECT to_regclass('public.review_marker') IS NOT NULL")
	if kept != "t" {
		t.Errorf("the other database lost its table\n%s", out)
	}
	if code != 1 || strings.Contains(out, "PASS     postgres-integration") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestRealDockerFailedRemovalIsNotAPass(t *testing.T) {
	docker := requireRealDocker(t)
	record := filepath.Join(t.TempDir(), "removed")
	// `docker rm -f -v <id>`: remember the ID and fail.
	out, code := runIntegrationJob(t, dockerWrapper(t, docker, "rm", "echo \"${@: -1}\" >>"+record+"; exit 1"))

	ids, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("docker rm was never called\n%s", out)
	}
	id := strings.Fields(string(ids))[0]
	t.Cleanup(func() { output(t, docker, "rm", "-f", "-v", id) })
	if code == 0 || strings.Contains(out, "PASS     postgres-integration") || !strings.Contains(out, id) {
		t.Errorf("exit %d with container %s still there\n%s", code, id, out)
	}
}

// A server that accepts the login is still refused when it is not the instance that was read.
func TestRealDockerIdentityCheckTellsServersApart(t *testing.T) {
	docker := requireRealDocker(t)
	server := startPostgres(t, docker)
	instance := output(t, docker, "exec", server, "psql", "-U", "postgres", "-Atc", "SELECT system_identifier FROM pg_control_system()")
	url := "postgres://postgres@" + output(t, docker, "port", server, "5432/tcp") + "/postgres?sslmode=disable"

	for want, accepted := range map[string]bool{instance: true, "1": false} {
		cmd := exec.CommandContext(context.Background(), "go", "run", "./internal/ciconfig/dbidentity")
		cmd.Dir = repoRoot(t)
		cmd.Env = append(os.Environ(), "SANDTRAP_TEST_POSTGRES="+url, "SANDTRAP_TEST_POSTGRES_INSTANCE="+want)
		out, err := cmd.CombinedOutput()
		if (err == nil) != accepted {
			t.Errorf("expecting instance %s: accepted = %v\n%s", want, err == nil, out)
		}
	}
}
