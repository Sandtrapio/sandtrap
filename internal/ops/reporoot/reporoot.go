// Package reporoot locates the Sandtrap repository root.
package reporoot

import (
	"fmt"
	"os"
	"path/filepath"
)

// Find walks parents of start until go.mod is found.
func Find(start string) (string, error) {
	current, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	for {
		info, statErr := os.Stat(filepath.Join(current, "go.mod"))
		if statErr == nil && info.Mode().IsRegular() {
			return current, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", fmt.Errorf("could not locate repository root")
		}
		current = parent
	}
}
