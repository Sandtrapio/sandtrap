package fixture

import (
	"archive/tar"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

// ociDigestFromDockerArchive reads the OCI image index from a `docker save`
// archive and returns the first manifest digest (sha256:…). This is the digest
// containerd/K3s indexes after `ctr images import`, not Docker's local image ID.
func ociDigestFromDockerArchive(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()

	reader := tar.NewReader(file)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("read docker archive: %w", err)
		}
		name := strings.TrimPrefix(header.Name, "./")
		if name != "index.json" {
			continue
		}
		var index struct {
			Manifests []struct {
				Digest string `json:"digest"`
			} `json:"manifests"`
		}
		if err := json.NewDecoder(reader).Decode(&index); err != nil {
			return "", fmt.Errorf("decode index.json: %w", err)
		}
		if len(index.Manifests) == 0 || strings.TrimSpace(index.Manifests[0].Digest) == "" {
			return "", fmt.Errorf("index.json has no manifest digest")
		}
		digest := strings.TrimSpace(index.Manifests[0].Digest)
		if !strings.HasPrefix(digest, "sha256:") || len(digest) != len("sha256:")+64 {
			return "", fmt.Errorf("fixture image digest %q is not sha256:<64-hex>", digest)
		}
		return digest, nil
	}
	return "", fmt.Errorf("docker archive is missing index.json")
}
