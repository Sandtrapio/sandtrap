package catalog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Fixture-domain guards for http-api: catalog entry + namespace-neutral bounded
// manifests stay aligned. Controller digest admission is a separate domain.
func TestHTTPAPIManifestsAreNamespaceNeutralAndBounded(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	entry, err := LoadFile(filepath.Join(root, "fixtures", "http-api", "catalog.json"))
	if err != nil {
		t.Fatalf("LoadFile() error = %v", err)
	}

	dir := filepath.Join(root, entry.Manifests.Path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s) error = %v", dir, err)
	}

	foundDeployment := false
	for _, file := range entries {
		if file.IsDir() || !strings.HasSuffix(file.Name(), ".yaml") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, file.Name()))
		if err != nil {
			t.Fatalf("ReadFile(%s) error = %v", file.Name(), err)
		}
		text := string(raw)
		for _, forbidden := range []string{
			"\nkind: Namespace\n",
			"\nkind: NetworkPolicy\n",
			"\nkind: ResourceQuota\n",
			"\nkind: Ingress\n",
			"\nkind: PersistentVolumeClaim\n",
		} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("%s contains forbidden kind %s", file.Name(), strings.TrimSpace(forbidden))
			}
		}
		if !strings.Contains(text, "kind: Deployment") {
			continue
		}
		foundDeployment = true
		for _, want := range []string{
			"cpu: 25m",
			"memory: 32Mi",
			"cpu: 100m",
			"memory: 96Mi",
			"serviceAccountName: sandbox-workload",
			"runAsNonRoot: true",
			"runAsUser: 65532",
			"imagePullPolicy: Never",
			entry.LocalDevImageRef(),
		} {
			if !strings.Contains(text, want) {
				t.Fatalf("deployment missing %q", want)
			}
		}
	}
	if !foundDeployment {
		t.Fatal("deployment.yaml not found")
	}

	for _, want := range []string{"fixture.kind", "fixture.work", "sandtrap.fixture.requests", "sandtrap.fixture.request.duration"} {
		if !telemetryMentions(entry, want) {
			t.Fatalf("catalog telemetry missing %q", want)
		}
	}
}

func telemetryMentions(entry Entry, want string) bool {
	for _, value := range entry.Telemetry.ResourceAttributes {
		if value == want {
			return true
		}
	}
	for _, value := range entry.Telemetry.Spans {
		if value == want {
			return true
		}
	}
	for _, value := range entry.Telemetry.Metrics {
		if value == want {
			return true
		}
	}
	for _, value := range entry.Telemetry.Logs {
		if value == want {
			return true
		}
	}
	return false
}
