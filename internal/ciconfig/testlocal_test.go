package ciconfig

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeTool stands in for every external program. It records the call, then answers the few docker
// calls the way docker does: run --cidfile writes the new container's ID there, port prints host:port.
const fakeTool = `#!/bin/bash
name=${0##*/}
{
  printf '%s\x1f%s\x1f%s' "$name" "$*" "${PWD#"$FAKE_REPO"}"
  for v in CI SANDTRAP_TEST_POSTGRES SANDTRAP_TEST_POSTGRES_INSTANCE SANDTRAP_LOGGATEWAY_DOCKER DATABASE_URL PGHOST PGUSER PGPASSWORD PGDATABASE PGSERVICE GOFLAGS GOOS GOARCH GOWORK NODE_OPTIONS DOCKER_HOST DOCKER_CONTEXT; do
    [ -n "${!v+set}" ] && printf '\x1f%s=%s' "$v" "${!v}"
  done
  printf '\n'
} >>"$FAKE_LOG"
if [ -n "${FAKE_FAIL:-}" ] && [[ "$name $*" == "$FAKE_FAIL"* ]]; then exit 1; fi
if [ -n "${FAKE_FAIL_TOO:-}" ] && [[ "$name $*" == "$FAKE_FAIL_TOO"* ]]; then exit 1; fi
if [ -n "${FAKE_HANG:-}" ] && [[ "$name $*" == "$FAKE_HANG"* ]]; then exec /bin/sleep 30; fi
if [ "$name" = docker ]; then
  case "$1" in
    context) echo "${FAKE_DOCKER_ENDPOINT-unix:///var/run/docker.sock}" ;;
    run)
      # Like docker: an existing cidfile is refused. FAKE_RUN_ERROR makes the first FAKE_RUN_ERROR_TIMES
      # runs (default: all) fail the way docker does when it cannot start a container it has created,
      # so the cidfile is written and the container is left behind.
      n=$(($(cat "$FAKE_LOG.runs" 2>/dev/null || echo 0) + 1)); echo "$n" >"$FAKE_LOG.runs"
      cidfile=""
      for a in "$@"; do [ "$prev" = --cidfile ] && cidfile=$a; prev=$a; done
      if [ -e "$cidfile" ]; then echo "docker: Container ID file found, make sure the other container isn't running or delete $cidfile" >&2; exit 125; fi
      if [ -n "${FAKE_RUN_ERROR:-}" ] && [ "$n" -le "${FAKE_RUN_ERROR_TIMES:-$n}" ]; then
        if [ -n "${FAKE_RUN_EMPTY_CIDFILE:-}" ]; then : >"$cidfile"; else echo "failed$n" >"$cidfile"; fi
        echo "$FAKE_RUN_ERROR" >&2; exit 125
      fi
      echo cid123 >"$cidfile"
      echo cid123 ;;
    port) echo "${FAKE_PORT-127.0.0.1:49999}" ;;
    exec) [ "$3" = psql ] && echo 7000000000000000001 ;;
    ps) [ -z "${FAKE_STILL_THERE:-}" ] || echo cid123 ;;
  esac
fi
case "$name $*" in
  "go env GOHOSTOS") echo linux ;;
  "go env GOHOSTARCH") echo amd64 ;;
esac
if [ "$name $*" = "node --version" ]; then echo v24.23.0; fi
exit 0
`

// realTools are the plain utilities the script may use. Nothing else is on PATH, so a test can
// take a prerequisite away.
var realTools = []string{"bash", "cat", "dirname", "env", "git", "grep", "head", "mkdir", "mktemp", "od", "rm", "sed", "tr"}

var fakedTools = []string{"curl", "docker", "go", "golangci-lint", "jq", "kubectl", "node", "npm", "npx", "python3", "sleep"}

type call struct {
	tool, args, dir string
	env             map[string]string
}

func (c call) line() string { return c.tool + " " + c.args }

type runner struct {
	t       *testing.T
	repo    string // a copy of the script in an otherwise empty tree
	script  string
	log     string
	bin     string
	environ []string
}

func newRunner(t *testing.T) *runner {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range realTools {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s not on PATH", name)
		}
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range fakedTools {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(fakeTool), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Reading the script here also tells the Go test cache to rerun these tests when it changes.
	script, err := os.ReadFile(filepath.Join(repoRoot(t), "test-local.sh"))
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(dir, "repo")
	for _, tree := range []string{"internal/catalog", "fixtures/http-api", "fixtures/dependency-emulator", "web/e2e"} {
		if err := os.MkdirAll(filepath.Join(repo, tree), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{
		"test-local.sh":  string(script),
		"web/e2e/run.sh": "#!/bin/bash\nprintf 'run.sh\\x1f%s\\x1f\\n' \"$*\" >>\"$FAKE_LOG\"\n",
	} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := &runner{t: t, repo: repo, script: filepath.Join(repo, "test-local.sh"), log: filepath.Join(dir, "calls"), bin: bin}
	r.environ = []string{"PATH=" + bin, "HOME=" + dir, "TMPDIR=" + dir, "FAKE_LOG=" + r.log, "FAKE_REPO=" + repo}
	return r
}

func (r *runner) set(entry ...string) *runner {
	r.environ = append(r.environ, entry...)
	return r
}

func (r *runner) without(tool string) *runner {
	r.t.Helper()
	if err := os.Remove(filepath.Join(r.bin, tool)); err != nil {
		r.t.Fatal(err)
	}
	return r
}

func (r *runner) command(args ...string) (*exec.Cmd, *bytes.Buffer) {
	cmd := exec.CommandContext(r.t.Context(), "bash", append([]string{r.script}, args...)...)
	cmd.Env = r.environ
	cmd.Dir = r.t.TempDir() // the script must not depend on where it is started from
	output := &bytes.Buffer{}
	cmd.Stdout, cmd.Stderr = output, output
	return cmd, output
}

func (r *runner) run(args ...string) (output string, exitCode int) {
	r.t.Helper()
	cmd, buffer := r.command(args...)
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		r.t.Fatal(err)
	}
	return buffer.String(), cmd.ProcessState.ExitCode()
}

func (r *runner) calls() []call {
	r.t.Helper()
	data, err := os.ReadFile(r.log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		r.t.Fatal(err)
	}
	var calls []call
	for _, record := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		fields := strings.Split(record, "\x1f")
		if len(fields) < 3 {
			continue // a continuation of a multi-line argument
		}
		c := call{tool: fields[0], args: fields[1], dir: fields[2], env: map[string]string{}}
		for _, entry := range fields[3:] {
			key, value, _ := strings.Cut(entry, "=")
			c.env[key] = value
		}
		calls = append(calls, c)
	}
	return calls
}

// matching returns the recorded calls whose command line starts with prefix.
func (r *runner) matching(prefix string) []call {
	r.t.Helper()
	var found []call
	for _, c := range r.calls() {
		if strings.HasPrefix(c.line(), prefix) {
			found = append(found, c)
		}
	}
	return found
}

var inheritedDatabase = []string{
	"SANDTRAP_TEST_POSTGRES=postgres://owner@db.example/keep",
	"DATABASE_URL=postgres://owner@db.example/keep",
	"PGHOST=db.example",
	"PGSERVICE=keep",
}

func TestLocalRunnerHidesInheritedDatabaseSettingsFromTests(t *testing.T) {
	r := newRunner(t).set(inheritedDatabase...)
	if output, code := r.run("unit"); code != 0 {
		t.Fatalf("exit %d\n%s", code, output)
	}
	root := slices.DeleteFunc(r.matching("go test ./..."), func(c call) bool { return c.dir != "" })
	if len(root) != 1 {
		t.Fatalf("go test ./... ran %d times in the repository root", len(root))
	}
	for _, c := range r.matching("go ") {
		for _, key := range []string{"SANDTRAP_TEST_POSTGRES", "DATABASE_URL", "PGHOST", "PGSERVICE"} {
			if value, ok := c.env[key]; ok {
				t.Errorf("%q saw %s=%s", c.line(), key, value)
			}
		}
	}
}

const integrationTests = "go test -p 1 ./internal/migration/ ./internal/metadata/"

func TestLocalRunnerRunsIntegrationTestsOnlyAgainstItsOwnDatabase(t *testing.T) {
	r := newRunner(t).set(inheritedDatabase...)
	if output, code := r.run("postgres-integration"); code != 0 {
		t.Fatalf("exit %d\n%s", code, output)
	}

	created := r.matching("docker run")
	if len(created) != 1 {
		t.Fatalf("docker run called %d times", len(created))
	}
	for _, want := range []string{"--rm", " postgres:17", "-p 127.0.0.1::5432", "--label com.sandtrap.disposable-test=true"} {
		if !strings.Contains(created[0].args, want) {
			t.Errorf("docker %s: missing %q", created[0].args, want)
		}
	}

	tests := r.matching(integrationTests)
	if len(tests) != 1 {
		t.Fatalf("integration tests ran %d times", len(tests))
	}
	url := tests[0].env["SANDTRAP_TEST_POSTGRES"]
	parts := disposableURL.FindStringSubmatch(url)
	if parts == nil || parts[1] != parts[2] {
		t.Fatalf("SANDTRAP_TEST_POSTGRES = %q", url)
	}
	for _, want := range []string{"-e POSTGRES_USER=" + parts[1] + " ", "-e POSTGRES_DB=" + parts[2] + " "} {
		if !strings.Contains(created[0].args, want) {
			t.Errorf("docker %s: missing %q", created[0].args, want)
		}
	}
	for _, key := range []string{"DATABASE_URL", "PGHOST", "PGSERVICE"} {
		if value, ok := tests[0].env[key]; ok {
			t.Errorf("integration tests saw %s=%s", key, value)
		}
	}
	if removed := r.matching("docker rm -f -v cid123"); len(removed) != 1 {
		t.Errorf("container removed %d times", len(removed))
	}
}

const bindError = "docker: Error response from daemon: driver failed programming external connectivity: Bind for 127.0.0.1:49152 failed: port is already allocated."

// A host port taken between docker choosing it and starting the container is a collision, not a
// broken run: the failed attempt is cleaned up and the run goes on once more.
func TestLocalRunnerRetriesDockerRunOnceWhenTheHostPortIsTaken(t *testing.T) {
	r := newRunner(t).set("FAKE_RUN_ERROR="+bindError, "FAKE_RUN_ERROR_TIMES=1")
	output, code := r.run("postgres-integration")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, output)
	}
	if runs := r.matching("docker run"); len(runs) != 2 {
		t.Fatalf("docker run called %d times, want 2", len(runs))
	}
	if gone := r.matching("docker rm -f -v failed1"); len(gone) != 1 {
		t.Errorf("failed attempt's container removed %d times\n%s", len(gone), output)
	}
	if gone := r.matching("docker rm -f -v cid123"); len(gone) != 1 {
		t.Errorf("final container removed %d times", len(gone))
	}
	if got := len(r.matching(integrationTests)); got != 1 {
		t.Errorf("integration tests ran %d times", got)
	}
}

func TestLocalRunnerRetriesDockerRunOnlyOnce(t *testing.T) {
	r := newRunner(t).set("FAKE_RUN_ERROR=" + bindError)
	output, code := r.run("postgres-integration")
	if code != 1 || strings.Contains(output, "PASS     postgres-integration") {
		t.Errorf("exit %d\n%s", code, output)
	}
	if runs := r.matching("docker run"); len(runs) != 2 {
		t.Errorf("docker run called %d times, want 2", len(runs))
	}
	if gone := r.matching("docker rm -f -v failed2"); len(gone) != 1 {
		t.Errorf("last failed container removed %d times\n%s", len(gone), output)
	}
	if len(r.matching(integrationTests)) != 0 {
		t.Error("tests ran without a database")
	}
}

func TestLocalRunnerDoesNotRetryOtherDockerRunErrors(t *testing.T) {
	r := newRunner(t).set("FAKE_RUN_ERROR=docker: Error response from daemon: pull access denied for postgres")
	output, code := r.run("postgres-integration")
	if code != 1 || strings.Contains(output, "PASS     postgres-integration") {
		t.Errorf("exit %d\n%s", code, output)
	}
	if runs := r.matching("docker run"); len(runs) != 1 {
		t.Errorf("docker run called %d times, want 1", len(runs))
	}
	if !strings.Contains(output, "pull access denied") {
		t.Errorf("docker's error was not shown\n%s", output)
	}
	if gone := r.matching("docker rm -f -v failed1"); len(gone) != 1 {
		t.Errorf("failed container removed %d times\n%s", len(gone), output)
	}
	if len(r.matching(integrationTests)) != 0 {
		t.Error("tests ran without a database")
	}
}

// If the failed attempt cannot be cleaned up, a second container could be left running next to it.
func TestLocalRunnerDoesNotRetryWhenTheFailedAttemptCannotBeRemoved(t *testing.T) {
	r := newRunner(t).set("FAKE_RUN_ERROR="+bindError, "FAKE_RUN_ERROR_TIMES=1",
		"FAKE_FAIL=docker rm -f -v failed1", "FAKE_STILL_THERE=1")
	output, code := r.run("postgres-integration")
	if code != 1 || strings.Contains(output, "PASS     postgres-integration") {
		t.Errorf("exit %d\n%s", code, output)
	}
	if runs := r.matching("docker run"); len(runs) != 1 {
		t.Errorf("docker run called %d times, want 1\n%s", len(runs), output)
	}
}

// Docker refuses to start when the cidfile already exists, even if it is empty.
func TestLocalRunnerRetriesAfterABindErrorThatLeftAnEmptyCidfile(t *testing.T) {
	r := newRunner(t).set("FAKE_RUN_ERROR="+bindError, "FAKE_RUN_ERROR_TIMES=1", "FAKE_RUN_EMPTY_CIDFILE=1")
	if output, code := r.run("postgres-integration"); code != 0 {
		t.Fatalf("exit %d\n%s", code, output)
	}
	if runs := r.matching("docker run"); len(runs) != 2 {
		t.Errorf("docker run called %d times, want 2", len(runs))
	}
}

// Other ways docker words a failed TCP listen on the host port.
func TestLocalRunnerRetriesOtherTCPCollisionWordings(t *testing.T) {
	for name, message := range map[string]string{
		"rootlesskit": "docker: Error response from daemon: failed to expose ports: listen tcp4 127.0.0.1:49152: bind: address already in use",
		"windows":     "Error response from daemon: Ports are not available: exposing port TCP 127.0.0.1:4505 -> 0.0.0.0:0: listen tcp4 127.0.0.1:4505: bind: Only one usage of each socket address (protocol/network address/port) is normally permitted.",
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunner(t).set("FAKE_RUN_ERROR="+message, "FAKE_RUN_ERROR_TIMES=1")
			if output, code := r.run("postgres-integration"); code != 0 {
				t.Fatalf("exit %d\n%s", code, output)
			}
			if runs := r.matching("docker run"); len(runs) != 2 {
				t.Errorf("docker run called %d times, want 2", len(runs))
			}
		})
	}
}

// A Unix socket that is in use is not a host-port collision.
func TestLocalRunnerDoesNotRetryAUnixSocketBindError(t *testing.T) {
	r := newRunner(t).set("FAKE_RUN_ERROR=docker: Error response from daemon: listen unix /tmp/helper.sock: bind: address already in use", "FAKE_RUN_ERROR_TIMES=1")
	output, code := r.run("postgres-integration")
	if code != 1 || strings.Contains(output, "PASS     postgres-integration") {
		t.Errorf("exit %d\n%s", code, output)
	}
	if runs := r.matching("docker run"); len(runs) != 1 {
		t.Errorf("docker run called %d times, want 1", len(runs))
	}
}

var disposableURL = regexp.MustCompile(`^postgres://(sandtrap_[0-9a-f]{12}):[0-9a-f]{32}@127\.0\.0\.1:49999/(sandtrap_[0-9a-f]{12})\?sslmode=disable$`)

const identityCheck = "go run ./internal/ciconfig/dbidentity"

// The database has a name of its own per run, and the server behind the connection has to report the
// instance identifier that was read inside the new container, before any test touches it.
func TestLocalRunnerChecksWhichServerItReachesBeforeTheDestructiveTests(t *testing.T) {
	var names []string
	for range 2 {
		r := newRunner(t)
		if output, code := r.run("postgres-integration"); code != 0 {
			t.Fatalf("exit %d\n%s", code, output)
		}
		check, tests := r.matching(identityCheck), r.matching(integrationTests)
		if len(check) != 1 || len(tests) != 1 {
			t.Fatalf("identity checked %d times, tests ran %d times", len(check), len(tests))
		}
		if got := check[0].env["SANDTRAP_TEST_POSTGRES_INSTANCE"]; got != "7000000000000000001" {
			t.Errorf("expected instance = %q", got)
		}
		if check[0].env["SANDTRAP_TEST_POSTGRES"] != tests[0].env["SANDTRAP_TEST_POSTGRES"] {
			t.Errorf("checked %q, tested %q", check[0].env["SANDTRAP_TEST_POSTGRES"], tests[0].env["SANDTRAP_TEST_POSTGRES"])
		}
		ran := r.commandsRun()
		if slices.Index(ran, check[0].dir+"$ "+check[0].line()) > slices.Index(ran, tests[0].dir+"$ "+tests[0].line()) {
			t.Error("the tests ran before the check")
		}
		names = append(names, tests[0].env["PGDATABASE"])
	}
	if names[0] == names[1] {
		t.Errorf("two runs used the same database name %q", names[0])
	}
}

func TestLocalRunnerRunsNoDatabaseTestsUnlessTheDatabaseIsItsOwn(t *testing.T) {
	for name, entry := range map[string]string{
		"another server answers":      "FAKE_FAIL=" + identityCheck,
		"the container did not start": "FAKE_FAIL=docker run",
		"no published port":           "FAKE_PORT=",
		"published beyond loopback":   "FAKE_PORT=0.0.0.0:49999",
		"no instance identifier":      "FAKE_FAIL=docker exec cid123 psql",
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunner(t).set(entry)
			output, code := r.run("postgres-integration")
			if code != 1 || strings.Contains(output, "PASS     postgres-integration") {
				t.Errorf("exit %d\n%s", code, output)
			}
			if ran := r.matching(integrationTests); len(ran) != 0 {
				t.Errorf("ran the destructive tests\n%s", output)
			}
		})
	}
}

func TestLocalRunnerUsesOnlyALocalDockerDaemon(t *testing.T) {
	for _, endpoint := range []string{"tcp://192.0.2.1:2376", "ssh://me@host", ""} {
		r := newRunner(t).set("FAKE_DOCKER_ENDPOINT=" + endpoint)
		output, code := r.run("postgres-integration")
		if code != 3 || !strings.Contains(output, "NOT RUN  postgres-integration: ") {
			t.Errorf("%q: exit %d\n%s", endpoint, code, output)
		}
		if ran := append(r.matching("docker run"), r.matching(integrationTests)...); len(ran) != 0 {
			t.Errorf("%q: ran %v", endpoint, ran)
		}
	}
}

func TestLocalRunnerDoesNotReportAPassWhenItsContainerMayStillBeThere(t *testing.T) {
	for name, tc := range map[string]struct {
		environ []string
		code    int
	}{
		"removal fails":                    {[]string{"FAKE_FAIL=docker rm", "FAKE_STILL_THERE=1"}, 1},
		"tests and removal fail":           {[]string{"FAKE_FAIL=docker rm", "FAKE_STILL_THERE=1", "FAKE_FAIL_TOO=" + integrationTests}, 1},
		"removal fails and cannot be seen": {[]string{"FAKE_FAIL=docker rm", "FAKE_FAIL_TOO=docker ps"}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunner(t).set(tc.environ...)
			output, code := r.run("postgres-integration")
			if code != tc.code {
				t.Errorf("exit %d, want %d\n%s", code, tc.code, output)
			}
			if strings.Contains(output, "PASS     postgres-integration") {
				t.Errorf("reported as passed\n%s", output)
			}
			if !strings.Contains(output, "docker rm -f -v cid123") {
				t.Errorf("does not say which container to remove\n%s", output)
			}
			if tries := r.matching("docker rm -f -v cid123"); len(tries) < 2 {
				t.Errorf("removal tried %d times", len(tries))
			}
		})
	}
}

func TestLocalRunnerAcceptsAContainerThatIsAlreadyGone(t *testing.T) {
	r := newRunner(t).set("FAKE_FAIL=docker rm")
	output, code := r.run("postgres-integration")
	if code != 0 || !strings.Contains(output, "PASS     postgres-integration") {
		t.Errorf("exit %d\n%s", code, output)
	}
}

func TestLocalRunnerKeepsTheInterruptStatusWhenRemovalFails(t *testing.T) {
	r := newRunner(t).set("FAKE_HANG="+integrationTests, "FAKE_FAIL=docker rm", "FAKE_STILL_THERE=1")
	code, output := r.interrupt(integrationTests, "postgres-integration")
	if code != 130 || !strings.Contains(output, "docker rm -f -v cid123") {
		t.Errorf("exit %d\n%s", code, output)
	}
	if tries := r.matching("docker rm -f -v cid123"); len(tries) < 2 {
		t.Errorf("removal tried %d times", len(tries))
	}
}

// `docker context use` in another shell must not move the removal to a daemon that never had the
// container, where it would look gone.
func TestLocalRunnerStaysOnTheDaemonItCheckedForItsDatabase(t *testing.T) {
	r := newRunner(t).set("DOCKER_CONTEXT=somewhere", "FAKE_FAIL=docker rm", "FAKE_STILL_THERE=1")
	r.run("postgres-integration")
	for _, prefix := range []string{"docker run", "docker port", "docker exec", "docker rm", "docker ps"} {
		calls := r.matching(prefix)
		if len(calls) == 0 {
			t.Errorf("no %q call", prefix)
		}
		for _, c := range calls {
			if c.env["DOCKER_HOST"] != "unix:///var/run/docker.sock" || c.env["DOCKER_CONTEXT"] != "" {
				t.Errorf("%q used DOCKER_HOST=%q DOCKER_CONTEXT=%q", c.line(), c.env["DOCKER_HOST"], c.env["DOCKER_CONTEXT"])
			}
		}
	}
}

// With real npm: a setting in the environment or in ~/.npmrc must not turn a failing web test into
// a pass.
func TestLocalRunnerStillRunsWebTestsThatNpmSettingsWouldSkip(t *testing.T) {
	for _, tool := range []string{"bash", "node", "npm"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH", tool)
		}
	}
	script, err := os.ReadFile(filepath.Join(repoRoot(t), "test-local.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ env, npmrc string }{
		"script shell in the environment": {env: "npm_config_script_shell=/bin/true"},
		"upper case":                      {env: "NPM_CONFIG_SCRIPT_SHELL=/bin/true"},
		"script shell in ~/.npmrc":        {npmrc: "script-shell=/bin/true\n"},
		"node options in ~/.npmrc":        {npmrc: "node-options=--test-name-pattern=zzz\n"},
	} {
		t.Run(name, func(t *testing.T) {
			module, home := t.TempDir(), t.TempDir()
			files := map[string]string{
				filepath.Join(module, "test-local.sh"):            string(script),
				filepath.Join(module, "web", "package.json"):      `{"name":"probe","private":true,"scripts":{"lint":"true","build":"true","test":"node --test a.test.mjs"}}`,
				filepath.Join(module, "web", "package-lock.json"): `{"name":"probe","lockfileVersion":3,"requires":true,"packages":{"":{"name":"probe"}}}`,
				filepath.Join(module, "web", "a.test.mjs"):        "import test from 'node:test';\ntest('must fail', () => { throw new Error('this test ran'); });\n",
				filepath.Join(home, ".npmrc"):                     tc.npmrc,
			}
			for path, content := range files {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.CommandContext(t.Context(), "bash", filepath.Join(module, "test-local.sh"), "web")
			// Whatever started the tests may set npm_config_* itself, pointing npm away from HOME.
			cmd.Env = append(slices.DeleteFunc(os.Environ(), func(entry string) bool {
				return strings.HasPrefix(strings.ToLower(entry), "npm_config_")
			}), "HOME="+home)
			if tc.env != "" {
				cmd.Env = append(cmd.Env, tc.env)
			}
			out, _ := cmd.CombinedOutput()
			if code := cmd.ProcessState.ExitCode(); code != 1 || !strings.Contains(string(out), "this test ran") {
				t.Errorf("exit %d\n%s", code, out)
			}
		})
	}
}

// Go and Node settings that pick, skip or retarget tests must not reach the jobs. With nothing
// inherited they are still set, so what `go env -w` saved does not apply either.
func TestLocalRunnerIgnoresInheritedToolOptionsThatCouldHideTests(t *testing.T) {
	for name, inherited := range map[string][]string{
		"nothing inherited": nil,
		"hostile settings":  {"GOFLAGS=-skip=.", "GOOS=windows", "GOARCH=arm64", "GOWORK=/elsewhere/go.work", "NODE_OPTIONS=--test-name-pattern=zzz"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunner(t).set(inherited...)
			if output, code := r.run(); code != 0 {
				t.Fatalf("exit %d\n%s", code, output)
			}
			for _, c := range r.calls() {
				if value, ok := c.env["NODE_OPTIONS"]; ok {
					t.Errorf("%q saw NODE_OPTIONS=%s", c.line(), value)
				}
				if c.tool != "go" || strings.HasPrefix(c.args, "env ") {
					continue
				}
				got := fmt.Sprintf("GOFLAGS=%s GOOS=%s GOARCH=%s GOWORK=%s", c.env["GOFLAGS"], c.env["GOOS"], c.env["GOARCH"], c.env["GOWORK"])
				if got != "GOFLAGS=-count=1 GOOS=linux GOARCH=amd64 GOWORK=off" {
					t.Errorf("%q saw %s", c.line(), got)
				}
			}
		})
	}
}

// With real Go: a filter in the environment or saved by `go env -w` must not turn a failing test
// into a pass.
func TestLocalRunnerStillRunsTestsThatAFilterWouldSkip(t *testing.T) {
	for _, tool := range []string{"bash", "go", "gcc"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH", tool)
		}
	}
	script, err := os.ReadFile(filepath.Join(repoRoot(t), "test-local.sh"))
	if err != nil {
		t.Fatal(err)
	}
	module := t.TempDir()
	files := map[string]string{
		"test-local.sh":                  string(script),
		"go.mod":                         "module probe\n\ngo 1.27\n",
		"internal/controller/x_test.go":  "package controller\n\nimport \"testing\"\n\nfunc TestMustFail(t *testing.T) { t.Fatal(\"this test ran\") }\n",
		"internal/kubernetes/x.go":       "package kubernetes\n",
		"internal/controllerclient/x.go": "package controllerclient\n",
		"cmd/sandtrap/main.go":           "package main\n\nfunc main() {}\n",
		"saved.env":                      "GOFLAGS=-skip=.\n",
	}
	for name, content := range files {
		path := filepath.Join(module, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, entries := range map[string][]string{
		"in the environment": {"GOFLAGS=-skip=."},
		"saved by go env -w": {"GOFLAGS=", "GOENV=" + filepath.Join(module, "saved.env")},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "bash", filepath.Join(module, "test-local.sh"), "controller")
			cmd.Env = append(os.Environ(), entries...)
			out, _ := cmd.CombinedOutput()
			if code := cmd.ProcessState.ExitCode(); code != 1 || !strings.Contains(string(out), "this test ran") {
				t.Errorf("exit %d\n%s", code, out)
			}
		})
	}
}

func TestLocalRunnerRemovesItsDatabaseWhenSomethingFails(t *testing.T) {
	for name, failing := range map[string]string{
		"the tests":         integrationTests,
		"reading the port":  "docker port",
		"waiting for ready": "docker exec",
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunner(t).set("FAKE_FAIL=" + failing)
			if output, code := r.run("postgres-integration"); code != 1 {
				t.Errorf("exit %d\n%s", code, output)
			}
			if removed := r.matching("docker rm -f -v cid123"); len(removed) != 1 {
				t.Errorf("container removed %d times", len(removed))
			}
		})
	}
}

// interrupt starts a run, waits until it has made the given call and interrupts it as Ctrl-C does:
// the whole process group gets the signal.
func (r *runner) interrupt(once string, jobs ...string) (exitCode int, output string) {
	r.t.Helper()
	cmd, buffer := r.command(jobs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for len(r.matching(once)) == 0 {
		if time.Now().After(deadline) {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			r.t.Fatalf("never ran %q\n%s", once, buffer)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
		r.t.Fatal(err)
	}
	_ = cmd.Wait()
	return cmd.ProcessState.ExitCode(), buffer.String()
}

func TestLocalRunnerRemovesItsDatabaseWhenInterrupted(t *testing.T) {
	r := newRunner(t).set("FAKE_HANG=" + integrationTests)
	code, output := r.interrupt(integrationTests, "postgres-integration")
	if code != 130 {
		t.Errorf("exit %d\n%s", code, output)
	}
	if removed := r.matching("docker rm -f -v cid123"); len(removed) != 1 {
		t.Errorf("container removed %d times\n%s", len(removed), output)
	}
}

func TestLocalRunnerWithoutDockerReportsNotRunInsteadOfUsingAnotherDatabase(t *testing.T) {
	for name, r := range map[string]*runner{
		"no docker command": newRunner(t).without("docker"),
		"daemon down":       newRunner(t).set("FAKE_FAIL=docker info"),
	} {
		t.Run(name, func(t *testing.T) {
			output, code := r.set(inheritedDatabase...).run("postgres-integration")
			if code != 3 || !strings.Contains(output, "NOT RUN  postgres-integration") {
				t.Errorf("exit %d\n%s", code, output)
			}
			if tests := append(r.matching("go test"), r.matching("go run")...); len(tests) != 0 {
				t.Errorf("ran %v", tests)
			}
		})
	}
}

func TestLocalRunnerRejectsAnUnknownJobBeforeRunningAnything(t *testing.T) {
	for _, bad := range []string{"nosuchjob", "build unit"} {
		r := newRunner(t)
		output, code := r.run("unit", bad)
		if code != 2 || !strings.Contains(output, bad) {
			t.Errorf("%q: exit %d\n%s", bad, code, output)
		}
		if calls := r.calls(); len(calls) != 0 {
			t.Errorf("%q: ran %v", bad, calls)
		}
	}
}

// workflowStep runs one workflow step's script the way a hosted runner would, against the fakes.
func (r *runner) workflowStep(j job, s step) {
	r.t.Helper()
	cmd := exec.CommandContext(r.t.Context(), "bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", s.Run)
	cmd.Dir = filepath.Join(r.repo, s.WorkingDirectory)
	cmd.Env = append(slices.Clone(r.environ), "CI=true")
	for _, env := range []map[string]string{j.Env, s.Env} {
		for key, value := range env {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	if output, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("workflow step %q: %v\n%s", s.Run, err, output)
	}
}

// parityKey is what has to match between CI and the local run: the command, where it ran and the
// switches that change what it tests. The coverage profile's location is allowed to differ.
func parityKey(c call) string {
	line := c.dir + "$ " + coverProfile.ReplaceAllString(c.line(), "ops.cover")
	for _, key := range []string{"CI", "SANDTRAP_LOGGATEWAY_DOCKER"} {
		line += " " + key + "=" + c.env[key]
	}
	if c.env["SANDTRAP_TEST_POSTGRES"] != "" {
		line += " with a database"
	}
	return line
}

var coverProfile = regexp.MustCompile(`\S*ops\.cover`)

func TestLocalRunnerRunsEveryCommandOfEachTestWorkflowJob(t *testing.T) {
	for name, j := range loadWorkflow(t, "test.yml").Jobs {
		t.Run(name, func(t *testing.T) {
			hosted := newRunner(t)
			for _, s := range j.Steps {
				if s.Run != "" {
					hosted.workflowStep(j, s)
				}
			}
			local := newRunner(t)
			if output, code := local.run(name); code != 0 {
				t.Fatalf("exit %d\n%s", code, output)
			}
			var ran []string
			for _, c := range local.calls() {
				ran = append(ran, parityKey(c))
			}
			if len(hosted.calls()) == 0 {
				t.Fatal("the workflow job ran nothing")
			}
			for _, c := range hosted.calls() {
				if want := parityKey(c); !slices.Contains(ran, want) {
					t.Errorf("CI runs %q; the local job does not. It ran:\n%s", want, strings.Join(ran, "\n"))
				}
			}
		})
	}
}

func (r *runner) commandsRun() []string {
	r.t.Helper()
	var ran []string
	for _, c := range r.calls() {
		ran = append(ran, c.dir+"$ "+c.line())
	}
	return ran
}

func (r *runner) mustContain(wants ...string) {
	r.t.Helper()
	ran := r.commandsRun()
	for _, want := range wants {
		if !slices.Contains(ran, want) {
			r.t.Errorf("did not run %q. It ran:\n%s", want, strings.Join(ran, "\n"))
		}
	}
}

func TestLocalRunnerRunsTheWebCIWorkflowCommands(t *testing.T) {
	with := loadWorkflow(t, "web-ci.yml").Jobs["web"].With
	r := newRunner(t)
	if output, code := r.run("web"); code != 0 {
		t.Fatalf("exit %d\n%s", code, output)
	}
	r.mustContain("/web$ npm ci")
	for _, key := range []string{"lint-command", "build-command", "test-command"} {
		command, ok := with[key].(string)
		if !ok {
			t.Fatalf("web-ci.yml has no %s", key)
		}
		r.mustContain("/web$ " + command)
	}
}

func TestLocalRunnerRunsTheBrowserSuiteAndTheImageBuild(t *testing.T) {
	r := newRunner(t)
	if output, code := r.run("e2e", "image"); code != 0 {
		t.Fatalf("exit %d\n%s", code, output)
	}
	r.mustContain("/web$ npm ci", "/web/e2e$ npm ci", "/web/e2e$ npx playwright install chromium")
	if len(r.matching("run.sh 3000 8090")) != 1 {
		t.Errorf("web/e2e/run.sh did not run: %v", r.commandsRun())
	}
	build := r.matching("docker buildx build")
	if len(build) != 1 || !strings.Contains(build[0].args, "--output type=cacheonly --file Dockerfile .") {
		t.Errorf("image build = %v", build)
	}
}

func TestLocalRunnerListsAJobForEveryWorkflowJob(t *testing.T) {
	output, code := newRunner(t).run("--list")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, output)
	}
	listed := strings.Fields(output)
	for name := range loadWorkflow(t, "test.yml").Jobs {
		if !slices.Contains(listed, name) {
			t.Errorf("test.yml job %s has no local job", name)
		}
	}
	for _, name := range []string{"build", "image", "web", "e2e"} {
		if !slices.Contains(listed, name) {
			t.Errorf("no local job %s", name)
		}
	}
}

func TestLocalRunnerRunsEveryJobByDefault(t *testing.T) {
	r := newRunner(t)
	output, code := r.run()
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, output)
	}
	listed, _ := newRunner(t).run("--list")
	for _, name := range strings.Fields(listed) {
		if !strings.Contains(output, "PASS     "+name+"\n") {
			t.Errorf("%s is not reported as passed\n%s", name, output)
		}
	}
	if !strings.Contains(output, "HOSTED ONLY") {
		t.Errorf("does not say what it leaves to hosted CI\n%s", output)
	}
}

func TestLocalRunnerReportsWhatItCouldNotRunApartFromWhatPassed(t *testing.T) {
	for name, tc := range map[string]struct {
		job     string
		missing string // tool taken off PATH
		failing string // fake command made to fail
		partial bool   // the rest of the job still runs
		reason  string
	}{
		"no linter":         {job: "build", missing: "golangci-lint", partial: true, reason: "golangci-lint"},
		"no jq":             {job: "unit", missing: "jq", partial: true, reason: "jq"},
		"no kubectl":        {job: "unit", missing: "kubectl", partial: true, reason: "kubectl"},
		"no curl":           {job: "unit", missing: "curl", partial: true, reason: "curl"},
		"no python":         {job: "catalog", missing: "python3", partial: true, reason: "python3"},
		"gateway no docker": {job: "log-gateway", missing: "docker", reason: "docker"},
		"image no buildx":   {job: "image", failing: "docker buildx version", reason: "buildx"},
		"web no node":       {job: "web", missing: "node", reason: "node"},
		"e2e no browser":    {job: "e2e", failing: "node -e", reason: "Chromium"},
		"e2e no curl":       {job: "e2e", missing: "curl", reason: "curl is not installed"},
		"e2e no go":         {job: "e2e", missing: "go", reason: "go is not installed"},
		"no go":             {job: "controller", missing: "go", reason: "go is not installed"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunner(t)
			if tc.missing != "" {
				r.without(tc.missing)
			}
			if tc.failing != "" {
				r.set("FAKE_FAIL=" + tc.failing)
			}
			output, code := r.run(tc.job)
			if code != 3 {
				t.Errorf("exit %d, want 3\n%s", code, output)
			}
			if strings.Contains(output, "PASS     "+tc.job) {
				t.Errorf("reported as passed\n%s", output)
			}
			if got := strings.Contains(output, "PARTIAL  "+tc.job); got != tc.partial {
				t.Errorf("PARTIAL = %v\n%s", got, output)
			}
			if !strings.Contains(output, "NOT RUN  "+tc.job+": ") || !strings.Contains(output, tc.reason) {
				t.Errorf("no reason mentioning %q\n%s", tc.reason, output)
			}
		})
	}
}

func TestLocalRunnerWithoutJqStillRunsTheOtherUnitChecks(t *testing.T) {
	r := newRunner(t).without("jq")
	r.run("unit")
	if len(r.matching("go test ./internal/loggateway -run Readback")) != 0 {
		t.Error("ran the read-back check without jq")
	}
	r.mustContain("$ go test ./...", "/fixtures/http-api$ go test ./...")
	if c := r.matching("go test ./...")[0]; c.env["CI"] != "" {
		t.Errorf("CI=%q would turn the read-back skips into failures", c.env["CI"])
	}
}

func TestLocalRunnerStopsAtTheFirstFailure(t *testing.T) {
	r := newRunner(t).set("FAKE_FAIL=go test -race ./internal/ops")
	output, code := r.run("unit", "catalog")
	if code != 1 {
		t.Errorf("exit %d\n%s", code, output)
	}
	for _, want := range []string{"FAIL     unit", "NOT RUN  catalog: stopped after the failure"} {
		if !strings.Contains(output, want) {
			t.Errorf("missing %q\n%s", want, output)
		}
	}
	if after := r.matching("go test -covermode"); len(after) != 0 {
		t.Error("the job went on after a failing step")
	}
	if after := r.matching("go test ./internal/catalog"); len(after) != 0 {
		t.Error("the next job ran after a failure")
	}
}
