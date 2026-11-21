package ghcr

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// TokenFileEnvVar overrides the default GHCR token file path.
	TokenFileEnvVar = "SANDTRAP_GHCR_TOKEN_FILE"
	defaultTokenRel = ".config/sandtrap/ghcr.token"
)

// TokenResolveOptions configures ResolveToken.
type TokenResolveOptions struct {
	Token     string
	TokenFile string
	Getenv    func(string) string
	HomeDir   func() (string, error)
	ReadFile  func(string) ([]byte, error)
	Stat      func(string) (os.FileInfo, error)
}

// DefaultTokenPath returns ~/.config/sandtrap/ghcr.token.
func DefaultTokenPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, defaultTokenRel), nil
}

// LoadTokenFile reads a GHCR token from path and rejects group/world-readable files.
func LoadTokenFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("read GHCR token file %s: %w", path, err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("GHCR token file %s must be readable only by its owner (chmod 600)", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read GHCR token file %s: %w", path, err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", fmt.Errorf("GHCR token file %s is empty", path)
	}
	return token, nil
}

// ResolveToken returns a GHCR token from explicit input, a token file, or the environment.
func ResolveToken(opts TokenResolveOptions) (string, error) {
	if token := strings.TrimSpace(opts.Token); token != "" {
		return token, nil
	}
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	readFile := opts.ReadFile
	if readFile == nil {
		readFile = os.ReadFile
	}
	stat := opts.Stat
	if stat == nil {
		stat = os.Stat
	}
	homeDir := opts.HomeDir
	if homeDir == nil {
		homeDir = os.UserHomeDir
	}

	candidates := make([]string, 0, 2)
	if path := strings.TrimSpace(opts.TokenFile); path != "" {
		candidates = append(candidates, path)
	}
	if path := strings.TrimSpace(getenv(TokenFileEnvVar)); path != "" {
		candidates = append(candidates, path)
	}
	defaultPath, err := defaultTokenPathFromHome(homeDir)
	if err == nil {
		if _, err := stat(defaultPath); err == nil {
			candidates = append(candidates, defaultPath)
		}
	}
	// Prefer the highest-priority candidate only; env token fallbacks follow.
	if len(candidates) > 0 {
		return loadTokenFileWith(stat, readFile, candidates[0])
	}
	if token := strings.TrimSpace(getenv("GHCR_TOKEN")); token != "" {
		return token, nil
	}
	if token := strings.TrimSpace(getenv("GITHUB_TOKEN")); token != "" {
		return token, nil
	}
	return "", fmt.Errorf("GHCR token is required: set %s, export GHCR_TOKEN, or create %s (chmod 600)", TokenFileEnvVar, defaultTokenRel)
}

func defaultTokenPathFromHome(homeDir func() (string, error)) (string, error) {
	home, err := homeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, defaultTokenRel), nil
}

func loadTokenFileWith(stat func(string) (os.FileInfo, error), readFile func(string) ([]byte, error), path string) (string, error) {
	info, err := stat(path)
	if err != nil {
		return "", fmt.Errorf("read GHCR token file %s: %w", path, err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("GHCR token file %s must be readable only by its owner (chmod 600)", path)
	}
	raw, err := readFile(path)
	if err != nil {
		return "", fmt.Errorf("read GHCR token file %s: %w", path, err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", fmt.Errorf("GHCR token file %s is empty", path)
	}
	return token, nil
}
