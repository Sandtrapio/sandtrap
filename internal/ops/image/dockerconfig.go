package image

import (
	"fmt"
	"os"
	"path/filepath"
)

func prepareIsolatedDockerConfig(dir string) (string, func(), error) {
	cleanup := func() {}
	if dir == "" {
		var err error
		dir, err = os.MkdirTemp("", "sandtrap-docker.*")
		if err != nil {
			return "", cleanup, fmt.Errorf("create isolated Docker config directory: %w", err)
		}
		cleanup = func() { _ = os.RemoveAll(dir) }
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", cleanup, fmt.Errorf("prepare isolated Docker config directory: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}\n"), 0o600); err != nil {
		cleanup()
		return "", func() {}, fmt.Errorf("write isolated Docker config: %w", err)
	}
	return dir, cleanup, nil
}
