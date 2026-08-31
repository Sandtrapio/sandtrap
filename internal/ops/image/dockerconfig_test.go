package image

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareIsolatedDockerConfigCreatesEmptyConfig(t *testing.T) {
	dir := t.TempDir()
	path, cleanup, err := prepareIsolatedDockerConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	cleanup()
	if path != dir {
		t.Fatalf("path = %q, want %q", path, dir)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "{}\n" {
		t.Fatalf("config.json = %q", raw)
	}
}

func TestPrepareIsolatedDockerConfigRemovesTempDir(t *testing.T) {
	path, cleanup, err := prepareIsolatedDockerConfig("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("temp dir still exists: %v", err)
	}
}
