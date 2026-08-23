package kubernetes

import (
	"context"
	"fmt"
	"strings"

	"github.com/sandtrap/platform/internal/catalog"
	"github.com/sandtrap/platform/internal/lifecycle"
)

// EnsureCatalogWorkload server-side-applies a finite catalog workload into an
// already-isolated sandbox namespace. imageRef must be repository@sha256:….
func (a *Adapter) EnsureCatalogWorkload(ctx context.Context, sandbox lifecycle.Sandbox, entry catalog.Entry, imageRef string) error {
	namespace, err := sandboxNamespace(sandbox)
	if err != nil {
		return err
	}
	if strings.TrimSpace(sandbox.ID) == "" || strings.TrimSpace(sandbox.OwnerID) == "" {
		return fmt.Errorf("sandbox and owner identifiers are required")
	}
	if err := validateAdmittedImage(imageRef); err != nil {
		return err
	}
	switch entry.Kind {
	case "http_api_fixture":
		resources := []struct {
			path string
			body any
		}{
			{path: "/apis/apps/v1/namespaces/" + namespace + "/deployments/sandtrap-http-fixture", body: httpAPIFixtureDeployment(namespace, sandbox, entry, imageRef)},
			{path: "/api/v1/namespaces/" + namespace + "/services/sandtrap-http-fixture", body: httpAPIFixtureService(namespace)},
		}
		for _, resource := range resources {
			if err := a.apply(ctx, resource.path, resource.body); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("catalog kind %q has no Kubernetes provisioner", entry.Kind)
	}
}

func validateAdmittedImage(imageRef string) error {
	repo, digest, ok := strings.Cut(imageRef, "@")
	if !ok || strings.TrimSpace(repo) == "" || !strings.HasPrefix(digest, "sha256:") || len(digest) != len("sha256:")+64 {
		return fmt.Errorf("admitted image must be repository@sha256:<64-hex>, got %q", imageRef)
	}
	for _, r := range digest[len("sha256:"):] {
		if (r < 'a' || r > 'f') && (r < '0' || r > '9') {
			return fmt.Errorf("admitted image digest is invalid: %q", imageRef)
		}
	}
	return nil
}

func fixtureObjectMeta(name, namespace, sandboxID string) map[string]any {
	return map[string]any{
		"name":      name,
		"namespace": namespace,
		"labels": map[string]string{
			"app.kubernetes.io/name":       name,
			"app.kubernetes.io/component":  "fixture",
			"app.kubernetes.io/managed-by": "sandtrap-controller",
			"sandtrap.dev/sandbox-id":      sandboxID,
			"sandtrap.dev/catalog-kind":    "http_api_fixture",
		},
	}
}

func httpAPIFixtureDeployment(namespace string, sandbox lifecycle.Sandbox, entry catalog.Entry, imageRef string) map[string]any {
	return map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata":   fixtureObjectMeta("sandtrap-http-fixture", namespace, sandbox.ID),
		"spec": map[string]any{
			"replicas": entry.Limits.Replicas,
			"selector": map[string]any{"matchLabels": map[string]string{"app.kubernetes.io/name": "sandtrap-http-fixture"}},
			"template": map[string]any{
				"metadata": map[string]any{
					"labels": map[string]string{
						"app.kubernetes.io/name":      "sandtrap-http-fixture",
						"app.kubernetes.io/component": "fixture",
						"sandtrap.dev/sandbox-id":     sandbox.ID,
					},
				},
				"spec": map[string]any{
					"serviceAccountName":           "sandbox-workload",
					"automountServiceAccountToken": false,
					"securityContext":              map[string]any{"runAsNonRoot": true, "seccompProfile": map[string]any{"type": "RuntimeDefault"}},
					"containers": []any{
						map[string]any{
							"name":            "http-api",
							"image":           imageRef,
							"imagePullPolicy": "IfNotPresent",
							"ports":           []any{map[string]any{"name": "http", "containerPort": 8080}},
							"env": []any{
								map[string]any{"name": "OTEL_SERVICE_NAME", "value": "sandtrap-http-fixture"},
								map[string]any{"name": "OTEL_EXPORTER_OTLP_ENDPOINT", "value": "http://otel-collector.sandtrap-system.svc.cluster.local:4318"},
								map[string]any{"name": "OTEL_EXPORTER_OTLP_PROTOCOL", "value": "http/protobuf"},
								map[string]any{"name": "SYNTHETIC_INTERVAL", "value": "30s"},
							},
							"resources": map[string]any{
								"requests": map[string]string{"cpu": entry.Limits.CPURequest, "memory": entry.Limits.MemoryRequest},
								"limits":   map[string]string{"cpu": entry.Limits.CPULimit, "memory": entry.Limits.MemoryLimit},
							},
							"readinessProbe": map[string]any{"httpGet": map[string]any{"path": "/readyz", "port": "http"}, "periodSeconds": 5, "timeoutSeconds": 2, "failureThreshold": 3},
							"livenessProbe":  map[string]any{"httpGet": map[string]any{"path": "/healthz", "port": "http"}, "periodSeconds": 10, "timeoutSeconds": 2, "failureThreshold": 3},
							"securityContext": map[string]any{
								"allowPrivilegeEscalation": false,
								"readOnlyRootFilesystem":   true,
								"capabilities":             map[string]any{"drop": []string{"ALL"}},
							},
						},
					},
				},
			},
		},
	}
}

func httpAPIFixtureService(namespace string) map[string]any {
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Service",
		"metadata": map[string]any{
			"name":      "sandtrap-http-fixture",
			"namespace": namespace,
			"labels": map[string]string{
				"app.kubernetes.io/name":       "sandtrap-http-fixture",
				"app.kubernetes.io/component":  "fixture",
				"app.kubernetes.io/managed-by": "sandtrap-controller",
			},
		},
		"spec": map[string]any{
			"type":     "ClusterIP",
			"selector": map[string]string{"app.kubernetes.io/name": "sandtrap-http-fixture"},
			"ports":    []any{map[string]any{"name": "http", "port": 80, "targetPort": "http"}},
		},
	}
}
