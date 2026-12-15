package ghcr

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResolveTokenExplicit(t *testing.T) {
	token, err := ResolveToken(TokenResolveOptions{Token: " inline "})
	if err != nil || token != "inline" {
		t.Fatalf("token = %q, err = %v", token, err)
	}
}

func TestResolveTokenFromFile(t *testing.T) {
	token, err := ResolveToken(TokenResolveOptions{
		TokenFile: "/secrets/ghcr.token",
		ReadFile: func(path string) ([]byte, error) {
			if path != "/secrets/ghcr.token" {
				t.Fatalf("path = %q", path)
			}
			return []byte("file-token\n"), nil
		},
		Stat: func(path string) (os.FileInfo, error) {
			return fileInfoStub{mode: 0o600}, nil
		},
	})
	if err != nil || token != "file-token" {
		t.Fatalf("token = %q, err = %v", token, err)
	}
}

func TestResolveTokenRejectsWorldReadableFile(t *testing.T) {
	_, err := ResolveToken(TokenResolveOptions{
		TokenFile: "/secrets/ghcr.token",
		ReadFile:  func(string) ([]byte, error) { return []byte("secret"), nil },
		Stat: func(string) (os.FileInfo, error) {
			return fileInfoStub{mode: 0o644}, nil
		},
	})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestResolveTokenUsesDefaultPath(t *testing.T) {
	token, err := ResolveToken(TokenResolveOptions{
		HomeDir: func() (string, error) { return "/home/operator", nil },
		Stat: func(path string) (os.FileInfo, error) {
			if path == "/home/operator/.config/sandtrap/ghcr.token" {
				return fileInfoStub{mode: 0o600}, nil
			}
			return nil, fs.ErrNotExist
		},
		ReadFile: func(path string) ([]byte, error) {
			return []byte("default-path-token"), nil
		},
	})
	if err != nil || token != "default-path-token" {
		t.Fatalf("token = %q, err = %v", token, err)
	}
}

func TestResolveTokenEnvironmentFallback(t *testing.T) {
	token, err := ResolveToken(TokenResolveOptions{
		Getenv: func(key string) string {
			if key == "GHCR_TOKEN" {
				return "env-token"
			}
			return ""
		},
		HomeDir: func() (string, error) { return "", os.ErrInvalid },
	})
	if err != nil || token != "env-token" {
		t.Fatalf("token = %q, err = %v", token, err)
	}
}

func TestLoadTokenFileRejectsPermissiveMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ghcr.token")
	if err := os.WriteFile(path, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := LoadTokenFile(path)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestLoadTokenFileReadsOwnerOnlyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ghcr.token")
	if err := os.WriteFile(path, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	token, err := LoadTokenFile(path)
	if err != nil || token != "secret" {
		t.Fatalf("token = %q, err = %v", token, err)
	}
}

func TestDefaultTokenPath(t *testing.T) {
	path, err := DefaultTokenPath()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(path, ".config/sandtrap/ghcr.token") {
		t.Fatalf("path = %q", path)
	}
}

func TestResolveTokenMissing(t *testing.T) {
	_, err := ResolveToken(TokenResolveOptions{
		Getenv:  func(string) string { return "" },
		HomeDir: func() (string, error) { return "/home/operator", nil },
		Stat:    func(string) (os.FileInfo, error) { return nil, fs.ErrNotExist },
	})
	if err == nil {
		t.Fatal("expected error")
	}
}

type fileInfoStub struct {
	mode fs.FileMode
}

func (f fileInfoStub) Name() string       { return "ghcr.token" }
func (f fileInfoStub) Size() int64        { return 0 }
func (f fileInfoStub) Mode() fs.FileMode  { return f.mode }
func (f fileInfoStub) ModTime() time.Time { return time.Time{} }
func (f fileInfoStub) IsDir() bool        { return false }
func (f fileInfoStub) Sys() any           { return nil }
