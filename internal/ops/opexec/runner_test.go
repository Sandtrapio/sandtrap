package opexec_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandtrap/platform/internal/ops/opexec"
)

func TestRequireCommandMissing(t *testing.T) {
	r := &opexec.FakeRunner{Look: map[string]string{"kubectl": ""}}
	err := opexec.RequireCommand(r, "kubectl")
	if err == nil || !strings.Contains(err.Error(), "kubectl") {
		t.Fatalf("got %v", err)
	}
}

func TestPrivilegedPrefix(t *testing.T) {
	r := &opexec.FakeRunner{Look: map[string]string{"sudo": "/usr/bin/sudo"}}
	got, err := opexec.PrivilegedPrefix(r, 1000)
	if err != nil || len(got) != 1 || got[0] != "sudo" {
		t.Fatalf("got %v %v", got, err)
	}
	got, err = opexec.PrivilegedPrefix(r, 0)
	if err != nil || got != nil {
		t.Fatalf("root prefix = %v %v", got, err)
	}
}

func TestPrefixed(t *testing.T) {
	name, args := opexec.Prefixed([]string{"sudo"}, "k3s", "ctr", "images", "import", "-")
	if name != "sudo" || strings.Join(args, " ") != "k3s ctr images import -" {
		t.Fatalf("%s %v", name, args)
	}
}

func TestFakeRunnerRecordsStdin(t *testing.T) {
	r := &opexec.FakeRunner{StdinCapture: true}
	err := r.Run(context.Background(), opexec.Spec{
		Name:  "kubectl",
		Args:  []string{"apply", "-f", "-"},
		Stdin: strings.NewReader("kind: Job\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Commands) != 1 || r.Commands[0].Stdin != "kind: Job\n" {
		t.Fatalf("%#v", r.Commands)
	}
}

func TestPipePropagatesLeftError(t *testing.T) {
	r := &opexec.FakeRunner{
		RunResults: map[string]error{
			"docker save img": errors.New("save failed"),
		},
	}
	err := opexec.Pipe(context.Background(), r,
		opexec.Spec{Name: "docker", Args: []string{"save", "img"}},
		opexec.Spec{Name: "k3s", Args: []string{"ctr", "images", "import", "-"}},
	)
	if err == nil || !strings.Contains(err.Error(), "save failed") {
		t.Fatalf("got %v", err)
	}
}

func TestRealRunnerRunsCommandsAndCapturesOutput(t *testing.T) {
	runner := opexec.RealRunner{}
	directory := t.TempDir()
	var stdout, stderr bytes.Buffer
	err := runner.Run(context.Background(), opexec.Spec{
		Name:   "sh",
		Args:   []string{"-c", `read value; printf '%s:%s' "$VALUE" "$value"; printf 'warning' >&2`},
		Dir:    directory,
		Env:    []string{"VALUE=environment"},
		Stdin:  strings.NewReader("input\n"),
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	if stdout.String() != "environment:input" || stderr.String() != "warning" {
		t.Fatalf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
	}

	output, err := runner.Output(context.Background(), "sh", []string{"-c", "printf output"})
	if err != nil || string(output) != "output" {
		t.Fatalf("Output() = %q, %v", output, err)
	}
	if path, err := runner.LookPath("sh"); err != nil || filepath.Base(path) != "sh" {
		t.Fatalf("LookPath() = %q, %v", path, err)
	}
}

func TestCommandAndPrivilegeHelpers(t *testing.T) {
	runner := &opexec.FakeRunner{Look: map[string]string{
		"kubectl": "/bin/kubectl",
		"sudo":    "",
	}}
	if err := opexec.RequireCommand(runner, "kubectl"); err != nil {
		t.Fatal(err)
	}
	if _, err := opexec.PrivilegedPrefix(runner, 1000); err == nil {
		t.Fatal("PrivilegedPrefix() succeeded without sudo")
	}
	name, args := opexec.Prefixed(nil, "kubectl", "get", "nodes")
	if name != "kubectl" || strings.Join(args, " ") != "get nodes" {
		t.Fatalf("Prefixed() = %q %v", name, args)
	}
}

func TestEnvironWithReplacesOverridesCaseInsensitively(t *testing.T) {
	t.Setenv("SANDTRAP_OPEXEC_TEST", "old")
	env := opexec.EnvironWith(map[string]string{
		"sandtrap_opexec_test": "new",
		"ADDED_FOR_TEST":       "value",
	})
	matches := 0
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if strings.EqualFold(key, "SANDTRAP_OPEXEC_TEST") {
			matches++
			if !ok || value != "new" {
				t.Fatalf("override entry = %q", entry)
			}
		}
	}
	if matches != 1 {
		t.Fatalf("override appeared %d times in %v", matches, env)
	}
	if len(opexec.EnvironWith(nil)) == 0 || len(os.Environ()) == 0 {
		t.Fatal("empty process environment")
	}
}

func TestFakeRunnerScriptedResultsAndWriters(t *testing.T) {
	runner := &opexec.FakeRunner{
		Outputs: map[string]opexec.OutputResult{
			"kubectl version": {Data: []byte("specific")},
			"":                {Data: []byte("default")},
			"kubectl apply":   {Data: []byte("applied")},
		},
		RunResults: map[string]error{"kubectl fail": errors.New("failed")},
	}
	output, err := runner.Output(context.Background(), "kubectl", []string{"version"})
	if err != nil || string(output) != "specific" {
		t.Fatalf("specific Output() = %q, %v", output, err)
	}
	output, err = runner.Output(context.Background(), "other", nil)
	if err != nil || string(output) != "default" {
		t.Fatalf("default Output() = %q, %v", output, err)
	}

	var stdout bytes.Buffer
	if err := runner.Run(context.Background(), opexec.Spec{
		Name: "kubectl", Args: []string{"apply"}, Stdout: &stdout, Stdin: strings.NewReader("ignored"),
	}); err != nil {
		t.Fatal(err)
	}
	if stdout.String() != "applied" {
		t.Fatalf("Run() stdout = %q", stdout.String())
	}
	if err := runner.Run(context.Background(), opexec.Spec{Name: "kubectl", Args: []string{"fail"}}); err == nil {
		t.Fatal("scripted Run() succeeded")
	}

	withoutDefault := &opexec.FakeRunner{}
	if _, err := withoutDefault.Output(context.Background(), "missing", nil); err == nil {
		t.Fatal("unconfigured Output() succeeded")
	}
	if path, err := withoutDefault.LookPath("tool"); err != nil || path != "/usr/bin/tool" {
		t.Fatalf("default LookPath() = %q, %v", path, err)
	}

	stdoutWriter, stderrWriter := opexec.DiscardWriters()
	if stdoutWriter != io.Discard || stderrWriter != io.Discard {
		t.Fatal("DiscardWriters() did not return io.Discard")
	}
	stdoutBuffer, stderrBuffer := opexec.BufferWriters()
	_, _ = stdoutBuffer.WriteString("out")
	_, _ = stderrBuffer.WriteString("err")
	if stdoutBuffer.String() != "out" || stderrBuffer.String() != "err" {
		t.Fatal("BufferWriters() did not capture output")
	}
}

func TestPipePropagatesRightError(t *testing.T) {
	runner := &opexec.FakeRunner{
		RunResults: map[string]error{
			"k3s ctr images import -": errors.New("import failed"),
		},
	}
	err := opexec.Pipe(context.Background(), runner,
		opexec.Spec{Name: "docker", Args: []string{"save", "img"}},
		opexec.Spec{Name: "k3s", Args: []string{"ctr", "images", "import", "-"}},
	)
	if err == nil || !strings.Contains(err.Error(), "import failed") {
		t.Fatalf("Pipe() error = %v", err)
	}
}
