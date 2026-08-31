package fixture

import (
	"archive/tar"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOCIDigestFromDockerArchive(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "image.tar")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(file)
	payload := []byte(`{"schemaVersion":2,"manifests":[{"digest":"sha256:` + strings.Repeat("c", 64) + `","mediaType":"application/vnd.oci.image.manifest.v1+json"}]}`)
	if err := tw.WriteHeader(&tar.Header{Name: "index.json", Mode: 0o644, Size: int64(len(payload))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	digest, err := ociDigestFromDockerArchive(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "sha256:" + strings.Repeat("c", 64)
	if digest != want {
		t.Fatalf("digest = %q, want %q", digest, want)
	}
}

func TestOCIDigestFromDockerArchiveRejectsMissingIndex(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "image.tar")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(file)
	payload := []byte("{}")
	if err := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(payload))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = file.Close()

	if _, err := ociDigestFromDockerArchive(path); err == nil || !strings.Contains(err.Error(), "index.json") {
		t.Fatalf("error = %v, want missing index.json", err)
	}
}
