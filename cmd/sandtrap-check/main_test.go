package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

type recordedCommand struct {
	name string
	args []string
}

type fakeRunner struct {
	commands  []recordedCommand
	output    []byte
	outputErr error
	runErr    error
}

func (f *fakeRunner) Run(_ context.Context, name string, args []string, _, _ io.Writer) error {
	f.commands = append(f.commands, recordedCommand{name: name, args: append([]string(nil), args...)})
	return f.runErr
}

func (f *fakeRunner) Output(_ context.Context, name string, args []string) ([]byte, error) {
	f.commands = append(f.commands, recordedCommand{name: name, args: append([]string(nil), args...)})
	return f.output, f.outputErr
}

func TestWSLUsesOnlyFixedCommands(t *testing.T) {
	runner := &fakeRunner{}
	if code := run([]string{"wsl"}, runner, io.Discard, io.Discard); code != 0 {
		t.Fatalf("run returned %d", code)
	}
	want := []recordedCommand{
		{name: "wsl.exe", args: []string{"--status"}},
		{name: "wsl.exe", args: []string{"--list", "--verbose"}},
		{name: "wsl.exe", args: []string{"-e", "uname", "-a"}},
	}
	if !reflect.DeepEqual(runner.commands, want) {
		t.Fatalf("commands = %#v, want %#v", runner.commands, want)
	}
}

func TestCleanupRejectsContainerWithoutDisposableLabel(t *testing.T) {
	runner := &fakeRunner{output: []byte(`[{"Id":"immutable-id","Name":"/test","Config":{"Labels":{}}}]`)}
	if code := run([]string{"cleanup", "test"}, runner, io.Discard, io.Discard); code != 1 {
		t.Fatalf("run returned %d", code)
	}
	if len(runner.commands) != 1 || runner.commands[0].args[0] != "inspect" {
		t.Fatalf("unexpected commands: %#v", runner.commands)
	}
}

func TestCleanupRemovesInspectedImmutableID(t *testing.T) {
	runner := &fakeRunner{output: []byte(`[{"Id":"immutable-id","Name":"/test","Config":{"Labels":{"com.sandtrap.disposable-test":"true"}}}]`)}
	if code := run([]string{"cleanup", "--force", "test"}, runner, io.Discard, io.Discard); code != 0 {
		t.Fatalf("run returned %d", code)
	}
	wantRemove := recordedCommand{name: "docker", args: []string{"rm", "--force", "--", "immutable-id"}}
	if len(runner.commands) != 2 || !reflect.DeepEqual(runner.commands[1], wantRemove) {
		t.Fatalf("commands = %#v, want final command %#v", runner.commands, wantRemove)
	}
}

func TestReadRepoFileRejectsTraversal(t *testing.T) {
	root := tempRepo(t)
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readRepoFile(root, filepath.Join("..", "outside")); err == nil {
		t.Fatal("expected traversal to be rejected")
	}
}

func TestReadRepoFileReturnsBoundedRepositoryFile(t *testing.T) {
	root := tempRepo(t)
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := []byte("hello\n")
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), want, 0o600); err != nil {
		t.Fatal(err)
	}
	got, relative, err := readRepoFile(root, "notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) || relative != "notes.txt" {
		t.Fatalf("got %q at %q", got, relative)
	}
}

func tempRepo(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp(".", ".sandtrap-check-test-")
	if err != nil {
		t.Fatal(err)
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if filepath.Dir(absolute) != mustWorkingDirectory(t) {
			t.Errorf("refusing to remove unexpected test path %s", absolute)
			return
		}
		if err := os.RemoveAll(absolute); err != nil {
			t.Errorf("remove test repository: %v", err)
		}
	})
	return absolute
}

func mustWorkingDirectory(t *testing.T) string {
	t.Helper()
	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return workingDirectory
}

func TestCheckFailureProducesNonzeroExit(t *testing.T) {
	runner := &fakeRunner{runErr: errors.New("failed")}
	if code := run([]string{"wsl"}, runner, io.Discard, io.Discard); code != 1 {
		t.Fatalf("run returned %d", code)
	}
}
