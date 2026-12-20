package fixture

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

func matchingPrefix(r *opexec.FakeRunner, name string, argPrefix ...string) []opexec.Recorded {
	var found []opexec.Recorded
	for _, command := range r.Commands {
		if command.Name != name || len(command.Args) < len(argPrefix) {
			continue
		}
		match := true
		for i, arg := range argPrefix {
			if command.Args[i] != arg {
				match = false
				break
			}
		}
		if match {
			found = append(found, command)
		}
	}
	return found
}

func stubOCIDigest(t *testing.T, digest string) {
	t.Helper()
	previous := readOCIDigest
	readOCIDigest = func(string) (string, error) { return digest, nil }
	t.Cleanup(func() { readOCIDigest = previous })
}

func TestPrepareBuildsImportsAndSetsDigestEnv(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "fixtures", "http-api"), 0o755); err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("e", 64)
	stubOCIDigest(t, digest)
	r := &opexec.FakeRunner{}
	var stdout strings.Builder
	err := Prepare(context.Background(), PrepareOptions{
		Runner: r, Root: root, EUID: 0, Stdout: &stdout, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(matching(r, "docker", "build", "-t", "sandtrap/http-api-fixture:0.1.0", ".")) != 1 {
		t.Errorf("missing build; commands=%#v", r.Commands)
	}
	if len(matching(r, "docker", "image", "inspect", "sandtrap/http-api-fixture:0.1.0")) != 1 {
		t.Errorf("missing inspect; commands=%#v", r.Commands)
	}
	saves := matchingPrefix(r, "docker", "save", "-o")
	if len(saves) != 1 || len(saves[0].Args) != 4 || saves[0].Args[3] != "sandtrap/http-api-fixture:0.1.0" {
		t.Errorf("missing docker save -o; commands=%#v", r.Commands)
	}
	imports := matchingPrefix(r, "k3s", "ctr", "images", "import")
	if len(imports) != 1 || len(imports[0].Args) != 4 || imports[0].Args[3] == "-" {
		t.Errorf("missing ctr import from archive path; commands=%#v", r.Commands)
	}
	tags := matchingPrefix(r, "k3s", "ctr", "images", "tag")
	if len(tags) != 1 || len(tags[0].Args) != 5 || !strings.HasSuffix(tags[0].Args[4], "@"+digest) {
		t.Errorf("missing ctr digest tag; commands=%#v", r.Commands)
	}
	if len(matching(r, "kubectl", "-n", "sandtrap-system", "set", "env", "deployment/sandtrap-controller", "SANDTRAP_CATALOG_DIGEST_http_api_fixture="+digest)) != 1 {
		t.Errorf("missing digest env; commands=%#v", r.Commands)
	}
	if !strings.Contains(stdout.String(), "export SANDTRAP_CATALOG_DIGEST_http_api_fixture="+digest) {
		t.Fatalf("stdout missing export: %s", stdout.String())
	}
}

func TestPrepareRejectsMalformedDigest(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "fixtures", "http-api"), 0o755); err != nil {
		t.Fatal(err)
	}
	previous := readOCIDigest
	readOCIDigest = func(string) (string, error) {
		return "", errors.New(`fixture image digest "not-a-digest" is not sha256:<64-hex>`)
	}
	t.Cleanup(func() { readOCIDigest = previous })
	r := &opexec.FakeRunner{}
	err := Prepare(context.Background(), PrepareOptions{
		Runner: r, Root: root, SkipImport: true, SkipControllerEnv: true, EUID: 0,
		Stdout: io.Discard, Stderr: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("error = %v", err)
	}
}

func TestPrepareSkipBuildImportAndControllerEnv(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "fixtures", "http-api"), 0o755); err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("f", 64)
	stubOCIDigest(t, digest)
	r := &opexec.FakeRunner{}
	err := Prepare(context.Background(), PrepareOptions{
		Runner: r, Root: root, Tag: "0.2.0", SkipBuild: true, SkipImport: true, SkipControllerEnv: true, EUID: 0,
		Stdout: io.Discard, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []struct {
		name string
		args []string
	}{
		{name: "docker", args: []string{"build", "-t", "sandtrap/http-api-fixture:0.2.0", "."}},
		{name: "k3s", args: []string{"ctr", "images", "import"}},
	} {
		if banned.name == "k3s" {
			if len(matchingPrefix(r, banned.name, banned.args...)) != 0 {
				t.Errorf("unexpected %#v %#v", banned.name, banned.args)
			}
			continue
		}
		if len(matching(r, banned.name, banned.args...)) != 0 {
			t.Errorf("unexpected %#v %#v", banned.name, banned.args)
		}
	}
	if len(matchingPrefix(r, "docker", "save", "-o")) != 1 {
		t.Errorf("expected digest save even when skipping import; commands=%#v", r.Commands)
	}
}

func TestPrepareRequiresExistingImageWhenSkipBuild(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "fixtures", "http-api"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &opexec.FakeRunner{
		RunResults: map[string]error{
			commandKey("docker", "image", "inspect", "sandtrap/http-api-fixture:0.1.0"): errors.New("missing"),
		},
	}
	err := Prepare(context.Background(), PrepareOptions{
		Runner: r, Root: root, SkipBuild: true, EUID: 0, Stdout: io.Discard, Stderr: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("error = %v", err)
	}
}

func TestPrepareResolvesRepoRootWhenRootEmpty(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	// internal/ops/fixture -> repo root is ../..
	if _, err := os.Stat(filepath.Join(repo, "go.mod")); err != nil {
		repo = wd
		for {
			if _, err := os.Stat(filepath.Join(repo, "go.mod")); err == nil {
				break
			}
			parent := filepath.Dir(repo)
			if parent == repo {
				t.Fatal("go.mod not found")
			}
			repo = parent
		}
	}
	if err := os.Chdir(filepath.Join(repo, "internal", "ops", "fixture")); err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	stubOCIDigest(t, digest)
	r := &opexec.FakeRunner{}
	err = Prepare(context.Background(), PrepareOptions{
		Runner: r, SkipBuild: true, SkipImport: true, SkipControllerEnv: true, EUID: 0,
		Stdout: io.Discard, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPrepareRejectsUnknownKind(t *testing.T) {
	err := Prepare(context.Background(), PrepareOptions{
		Runner: &opexec.FakeRunner{}, Root: t.TempDir(), Kind: "not_a_fixture", EUID: 0,
		Stdout: io.Discard, Stderr: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "unsupported fixture kind") {
		t.Fatalf("error = %v", err)
	}
}

func TestPrepareDependencyEmulatorKind(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "fixtures", "dependency-emulator"), 0o755); err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("b", 64)
	stubOCIDigest(t, digest)
	r := &opexec.FakeRunner{}
	var stdout strings.Builder
	err := Prepare(context.Background(), PrepareOptions{
		Runner: r, Root: root, Kind: "dependency_emulator", EUID: 0, Stdout: &stdout, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(matching(r, "docker", "build", "-t", "sandtrap/dependency-emulator:0.1.0", ".")) != 1 {
		t.Fatalf("missing dependency-emulator build; commands=%#v", r.Commands)
	}
	if !strings.Contains(stdout.String(), "SANDTRAP_CATALOG_DIGEST_dependency_emulator="+digest) {
		t.Fatalf("stdout missing digest export: %s", stdout.String())
	}
	if !strings.Contains(stdout.String(), `name="fixture.dependency.call"`) {
		t.Fatalf("stdout missing dependency trace query: %s", stdout.String())
	}
}

func TestPrepareRejectsInvalidNamespace(t *testing.T) {
	err := Prepare(context.Background(), PrepareOptions{
		Runner: &opexec.FakeRunner{}, Root: t.TempDir(), Namespace: "INVALID", EUID: 0,
		Stdout: io.Discard, Stderr: io.Discard,
	})
	if err == nil {
		t.Fatal("expected namespace validation error")
	}
}
