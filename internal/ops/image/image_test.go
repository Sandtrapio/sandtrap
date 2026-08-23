package image

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandtrap/platform/internal/ops/opexec"
)

func commandKey(name string, args ...string) string {
	return strings.TrimSpace(name + " " + strings.Join(args, " "))
}

func matching(r *opexec.FakeRunner, name string, args ...string) []opexec.Recorded {
	var found []opexec.Recorded
	for _, command := range r.Commands {
		if command.Name == name && strings.Join(command.Args, "\x00") == strings.Join(args, "\x00") {
			found = append(found, command)
		}
	}
	return found
}

func TestImportNativeDockerBuildImportAndDeploy(t *testing.T) {
	root := t.TempDir()
	r := &opexec.FakeRunner{
		Outputs: map[string]opexec.OutputResult{
			commandKey("docker", "save", "registry.example/sandtrap:v1"): {Data: []byte("image archive")},
		},
	}
	err := Import(context.Background(), ImportOptions{
		Runner: r, Root: root, Image: "registry.example/sandtrap:v1",
		Namespace: "custom-system", Timeout: "5m", EUID: 0,
		Stdout: io.Discard, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	expected := []struct {
		name string
		args []string
	}{
		{name: "docker", args: []string{"info"}},
		{name: "docker", args: []string{"build", "-t", "registry.example/sandtrap:v1", "."}},
		{name: "docker", args: []string{"image", "inspect", "registry.example/sandtrap:v1"}},
		{name: "docker", args: []string{"save", "registry.example/sandtrap:v1"}},
		{name: "k3s", args: []string{"ctr", "images", "import", "-"}},
		{name: "kubectl", args: []string{"apply", "-k", "deploy/controller"}},
		{name: "kubectl", args: []string{"-n", "custom-system", "rollout", "restart", "deployment/sandtrap-controller"}},
		{name: "kubectl", args: []string{"-n", "custom-system", "rollout", "status", "deployment/sandtrap-controller", "--timeout=5m"}},
	}
	for _, want := range expected {
		got := matching(r, want.name, want.args...)
		if len(got) != 1 {
			t.Errorf("%s %v count = %d; commands %#v", want.name, want.args, len(got), r.Commands)
			continue
		}
		if want.name != "docker" || (len(want.args) > 0 && want.args[0] != "info") {
			if got[0].Dir != root {
				t.Errorf("%s %v dir = %q, want %q", want.name, want.args, got[0].Dir, root)
			}
		}
	}
}

func TestImportUsesDockerDesktopAndSudo(t *testing.T) {
	root := t.TempDir()
	desktop := filepath.Join(root, "docker.exe")
	r := &opexec.FakeRunner{
		Look: map[string]string{
			"docker": "",
			desktop:  desktop,
			"sudo":   "/usr/bin/sudo",
		},
	}
	err := Import(context.Background(), ImportOptions{
		Runner: r, Root: root, EUID: 1000, DockerDesktopPath: desktop,
		SkipBuild: true, SkipDeploy: true, Stdout: io.Discard, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(matching(r, desktop, "info")) != 1 {
		t.Fatalf("desktop Docker info missing: %#v", r.Commands)
	}
	if len(matching(r, desktop, "image", "inspect", defaultImage)) != 1 {
		t.Fatal("desktop Docker inspect missing")
	}
	if len(matching(r, desktop, "save", defaultImage)) != 1 {
		t.Fatal("desktop Docker save missing")
	}
	if len(matching(r, "sudo", "k3s", "ctr", "images", "import", "-")) != 1 {
		t.Fatalf("privileged import missing: %#v", r.Commands)
	}
	if len(matching(r, "kubectl", "apply", "-k", "deploy/controller")) != 0 {
		t.Fatal("skip deploy still applied manifests")
	}
}

func TestSelectDockerFallsBackAfterNativeDaemonFailure(t *testing.T) {
	desktop := "/test/docker.exe"
	r := &opexec.FakeRunner{
		Look: map[string]string{"docker": "/usr/bin/docker", desktop: desktop},
		RunResults: map[string]error{
			commandKey("docker", "info"): errors.New("daemon down"),
		},
	}
	got, err := SelectDocker(context.Background(), r, desktop)
	if err != nil {
		t.Fatal(err)
	}
	if got != desktop {
		t.Fatalf("docker = %q, want %q", got, desktop)
	}
	if len(matching(r, "docker", "info")) != 1 || len(matching(r, desktop, "info")) != 1 {
		t.Fatalf("fallback commands = %#v", r.Commands)
	}
}

func TestImportValidationAndPrerequisites(t *testing.T) {
	root := t.TempDir()
	tests := []struct {
		name string
		opts ImportOptions
	}{
		{name: "image", opts: ImportOptions{Image: "bad image"}},
		{name: "namespace", opts: ImportOptions{Namespace: "Bad"}},
		{name: "timeout", opts: ImportOptions{Timeout: "0m"}},
		{name: "sudo", opts: ImportOptions{
			EUID: 1000, Runner: &opexec.FakeRunner{Look: map[string]string{"sudo": ""}},
		}},
		{name: "k3s", opts: ImportOptions{
			Runner: &opexec.FakeRunner{Look: map[string]string{"k3s": ""}},
		}},
		{name: "kubectl", opts: ImportOptions{
			Runner: &opexec.FakeRunner{Look: map[string]string{"kubectl": ""}},
		}},
		{name: "docker daemon", opts: ImportOptions{
			Runner: &opexec.FakeRunner{
				Look: map[string]string{"docker": "", defaultDesktopDocker: ""},
			},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.opts.Root = root
			if tc.opts.Runner == nil {
				tc.opts.Runner = &opexec.FakeRunner{}
			}
			if err := Import(context.Background(), tc.opts); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestImportCommandFailures(t *testing.T) {
	root := t.TempDir()
	tests := []struct {
		name       string
		skipBuild  bool
		runResults map[string]error
		want       string
	}{
		{
			name: "build",
			runResults: map[string]error{
				commandKey("docker", "build", "-t", defaultImage, "."): errors.New("build"),
			},
			want: "build controller",
		},
		{
			name:      "inspect",
			skipBuild: true,
			runResults: map[string]error{
				commandKey("docker", "image", "inspect", defaultImage): errors.New("missing"),
			},
			want: "not found",
		},
		{
			name:      "save",
			skipBuild: true,
			runResults: map[string]error{
				commandKey("docker", "save", defaultImage): errors.New("save"),
			},
			want: "import controller",
		},
		{
			name:      "apply",
			skipBuild: true,
			runResults: map[string]error{
				commandKey("kubectl", "apply", "-k", "deploy/controller"): errors.New("apply"),
			},
			want: "kubectl apply",
		},
		{
			name:      "restart",
			skipBuild: true,
			runResults: map[string]error{
				commandKey("kubectl", "-n", defaultNamespace, "rollout", "restart", "deployment/sandtrap-controller"): errors.New("restart"),
			},
			want: "kubectl -n",
		},
		{
			name:      "status",
			skipBuild: true,
			runResults: map[string]error{
				commandKey("kubectl", "-n", defaultNamespace, "rollout", "status", "deployment/sandtrap-controller", "--timeout=2m"): errors.New("status"),
			},
			want: "kubectl -n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := &opexec.FakeRunner{RunResults: tc.runResults}
			err := Import(context.Background(), ImportOptions{
				Runner: r, Root: root, SkipBuild: tc.skipBuild,
				Stdout: io.Discard, Stderr: io.Discard,
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestImportFindsRepositoryRootByDefault(t *testing.T) {
	r := &opexec.FakeRunner{}
	err := Import(context.Background(), ImportOptions{
		Runner: r, SkipBuild: true, SkipDeploy: true,
		Stdout: io.Discard, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	inspect := matching(r, "docker", "image", "inspect", defaultImage)
	if len(inspect) != 1 {
		t.Fatalf("inspect missing: %#v", r.Commands)
	}
	if _, err := os.Stat(filepath.Join(inspect[0].Dir, "go.mod")); err != nil {
		t.Fatalf("resolved dir %q: %v", inspect[0].Dir, err)
	}
}
