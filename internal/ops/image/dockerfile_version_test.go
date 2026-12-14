package image

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The controller version must come from the build (ARG VERSION), not from a
// literal in the Dockerfile. A literal reported the same version for every
// published tag (SB-206).
func TestDockerfileDoesNotHardCodeControllerVersion(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "Dockerfile"))
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	content := string(data)
	if m := regexp.MustCompile(`main\.version=\d`).FindString(content); m != "" {
		t.Errorf("Dockerfile hard-codes the controller version (%q); use -X main.version=${VERSION}", m)
	}
	if !strings.Contains(content, "ARG VERSION") {
		t.Error("Dockerfile does not declare ARG VERSION")
	}
	if !strings.Contains(content, "main.version=${VERSION}") {
		t.Error("Dockerfile does not pass ${VERSION} to -X main.version")
	}
}
