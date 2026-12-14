package image

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sandtrap/platform/internal/ops/reporoot"
)

// TestMain fails the package when its tests change the real chart values.yaml.
// A test that resolves the default repository root and bumps the tag rewrites
// the working tree, which is how the tag once went from 0.1.1 to 0.1.0.
func TestMain(m *testing.M) {
	path, before, err := realValuesDigest()
	code := m.Run()
	if err == nil {
		after, afterErr := fileDigest(path)
		if afterErr != nil || after != before {
			fmt.Fprintf(os.Stderr, "FAIL: the tests changed %s; point them at a temp root or set SkipBump\n", path)
			code = 1
		}
	}
	os.Exit(code)
}

func realValuesDigest() (string, string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", "", err
	}
	root, err := reporoot.Find(wd)
	if err != nil {
		return "", "", err
	}
	path := filepath.Join(root, "deploy", "charts", "sandtrap-controller", "values.yaml")
	digest, err := fileDigest(path)
	return path, digest, err
}

func fileDigest(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}
