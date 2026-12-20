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

func slicesContains(args []string, target string) bool {
	for _, arg := range args {
		if arg == target {
			return true
		}
	}
	return false
}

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

func TestPublishBuildPushBumpAndSync(t *testing.T) {
	root := t.TempDir()
	values := filepath.Join(root, valuesPath)
	if err := os.MkdirAll(filepath.Dir(values), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(values, []byte("image:\n  repository: test\n  tag: \"0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	image := DefaultRepository + ":0.2.0"
	// Pin registry auth inputs so ambient CI/agent env (GITHUB_ACTOR=cursor[bot],
	// etc.) and a host ~/.config/sandtrap/ghcr.token cannot change login behavior.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GITHUB_TOKEN", "token")
	t.Setenv("GITHUB_USER", "")
	t.Setenv("GITHUB_ACTOR", "")
	t.Setenv("SANDTRAP_GHCR_TOKEN_FILE", "")
	r := &opexec.FakeRunner{}
	err := Publish(context.Background(), PublishOptions{
		Runner: r, Root: root, Tag: "0.2.0", Timeout: "5m", SkipSync: true,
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
		{name: "docker", args: []string{"build", "--build-arg", "VERSION=0.2.0", "-t", image, "."}},
		{name: "docker", args: []string{"image", "inspect", image}},
		{name: "docker", args: []string{"login", "ghcr.io", "-u", "stbulmer", "--password-stdin"}},
		{name: "docker", args: []string{"push", image}},
	}
	for _, want := range expected {
		if len(matching(r, want.name, want.args...)) != 1 {
			t.Errorf("missing %s %v; commands %#v", want.name, want.args, r.Commands)
		}
	}
	updated, err := os.ReadFile(values)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(updated), `tag: "0.2.0"`) {
		t.Fatalf("values = %q", updated)
	}
}

func TestPublishUsesIsolatedDockerConfig(t *testing.T) {
	root := t.TempDir()
	dockerConfigDir := filepath.Join(root, "docker-config")
	r := &opexec.FakeRunner{}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GITHUB_TOKEN", "token")
	t.Setenv("GITHUB_USER", "")
	t.Setenv("GITHUB_ACTOR", "")
	t.Setenv("SANDTRAP_GHCR_TOKEN_FILE", "")
	err := Publish(context.Background(), PublishOptions{
		Runner: r, Root: root, Tag: "0.2.0", Timeout: "5m",
		SkipBump: true, SkipSync: true, DockerConfigDir: dockerConfigDir,
		Stdout: io.Discard, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(filepath.Join(dockerConfigDir, "config.json")); err != nil {
		t.Fatal(err)
	}
	for _, command := range r.Commands {
		if command.Name != "docker" {
			continue
		}
		if len(command.Args) > 0 && command.Args[0] == "info" {
			continue
		}
		if !envContains(command.Env, "DOCKER_CONFIG="+dockerConfigDir) {
			t.Fatalf("command %#v missing isolated DOCKER_CONFIG", command)
		}
	}
}

func envContains(env []string, want string) bool {
	for _, entry := range env {
		if entry == want {
			return true
		}
	}
	return false
}

func TestPublishSkipPushAndSync(t *testing.T) {
	root := t.TempDir()
	r := &opexec.FakeRunner{}
	err := Publish(context.Background(), PublishOptions{
		Runner: r, Root: root, SkipBuild: true, SkipPush: true, SkipBump: true, SkipSync: true,
		Stdout: io.Discard, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(matching(r, "docker", "push", DefaultImage())) != 0 {
		t.Fatal("unexpected push")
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
}

func TestPublishValidationAndPrerequisites(t *testing.T) {
	root := t.TempDir()
	tests := []struct {
		name string
		opts PublishOptions
	}{
		{name: "tag", opts: PublishOptions{Tag: "../../bad"}},
		{name: "namespace", opts: PublishOptions{Namespace: "Bad"}},
		{name: "timeout", opts: PublishOptions{Timeout: "0m"}},
		{name: "kubectl", opts: PublishOptions{
			Runner: &opexec.FakeRunner{Look: map[string]string{"kubectl": ""}},
		}},
		{name: "docker daemon", opts: PublishOptions{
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
			if err := Publish(context.Background(), tc.opts); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestPublishFindsRepositoryRootByDefault(t *testing.T) {
	r := &opexec.FakeRunner{}
	err := Publish(context.Background(), PublishOptions{
		// SkipBump: the root is the real repository, and the bump would rewrite
		// its chart values.yaml. This test only checks root resolution.
		Runner: r, SkipBuild: true, SkipPush: true, SkipBump: true, SkipSync: true,
		Stdout: io.Discard, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	inspect := matching(r, "docker", "image", "inspect", DefaultImage())
	if len(inspect) != 1 {
		t.Fatalf("inspect missing: %#v", r.Commands)
	}
	if _, err := os.Stat(filepath.Join(inspect[0].Dir, "go.mod")); err != nil {
		t.Fatalf("resolved dir %q: %v", inspect[0].Dir, err)
	}
}

func TestBumpValuesTag(t *testing.T) {
	path := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(path, []byte("image:\n  tag: \"0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := bumpValuesTag(path, "0.2.0"); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "image:\n  tag: \"0.2.0\"\n" {
		t.Fatalf("content = %q", content)
	}
}

func TestBumpValuesTagMissingTag(t *testing.T) {
	path := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(path, []byte("image:\n  repository: test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := bumpValuesTag(path, "0.2.0"); err == nil {
		t.Fatal("expected error")
	}
}

func TestImportDelegatesToPublish(t *testing.T) {
	root := t.TempDir()
	r := &opexec.FakeRunner{}
	err := Import(context.Background(), ImportOptions{
		Runner: r, Root: root, Image: "registry.example/sandtrap:v3",
		SkipBuild: true, SkipDeploy: true, Stdout: io.Discard, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(matching(r, "docker", "image", "inspect", "registry.example/sandtrap:v3")) != 1 {
		t.Fatalf("commands = %#v", r.Commands)
	}
}

func TestPublishRequiresTokenToPush(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GHCR_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("SANDTRAP_GHCR_TOKEN_FILE", "")
	r := &opexec.FakeRunner{}
	err := Publish(context.Background(), PublishOptions{
		Runner: r, Root: root, SkipBuild: true, SkipBump: true, SkipSync: true,
		Stdout: io.Discard, Stderr: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "GHCR token is required") {
		t.Fatalf("error = %v", err)
	}
}

func TestPublishSyncsThroughArgoCD(t *testing.T) {
	root := t.TempDir()
	values := filepath.Join(root, valuesPath)
	if err := os.MkdirAll(filepath.Dir(values), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(values, []byte("image:\n  tag: \"0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	image := DefaultRepository + ":0.1.0"
	r := &opexec.FakeRunner{
		Outputs: map[string]opexec.OutputResult{
			"kubectl -n argocd get application sandtrap-controller --ignore-not-found -o jsonpath={.status.sync.status} {.status.health.status}": {
				Data: []byte("Synced Healthy"),
			},
		},
	}
	err := Publish(context.Background(), PublishOptions{
		Runner: r, Root: root, RegistryToken: "token", RegistryUsername: "operator",
		SkipBuild: true, SkipPush: true, Stdout: io.Discard, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(matching(r, "docker", "image", "inspect", image)) != 1 {
		t.Fatalf("commands = %#v", r.Commands)
	}
	patched := false
	for _, cmd := range r.Commands {
		if cmd.Name == "kubectl" && slicesContains(cmd.Args, "patch") {
			patched = true
		}
	}
	if !patched {
		t.Fatalf("commands = %#v", r.Commands)
	}
}

func TestDefaultImage(t *testing.T) {
	if got := DefaultImage(); got != DefaultRepository+":"+DefaultTag {
		t.Fatalf("DefaultImage() = %q", got)
	}
}

func TestValidateImageReference(t *testing.T) {
	if err := ValidateImageReference("registry.example/controller:v1"); err != nil {
		t.Fatal(err)
	}
}
