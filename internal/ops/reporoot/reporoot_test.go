package reporoot_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sandtrap/platform/internal/ops/reporoot"
)

func TestFind(t *testing.T) {
	root, err := reporoot.Find(".")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "internal", "ops")
	got, err := reporoot.Find(nested)
	if err != nil || got != root {
		t.Fatalf("got %q %v want %q", got, err, root)
	}
}
