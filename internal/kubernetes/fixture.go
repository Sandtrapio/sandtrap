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
		return a.applyFixturePair(ctx, namespace, sandbox, entry, imageRef, httpAPIFixtureSpec())
	case "dependency_emulator":
		return a.applyFixturePair(ctx, namespace, sandbox, entry, imageRef, dependencyEmulatorFixtureSpec())
	default:
		return fmt.Errorf("catalog kind %q has no Kubernetes provisioner", entry.Kind)
	}
}

func (a *Adapter) applyFixturePair(ctx context.Context, namespace string, sandbox lifecycle.Sandbox, entry catalog.Entry, imageRef string, spec fixtureWorkloadSpec) error {
	resources := []struct {
		path string
		body any
	}{
		{path: "/apis/apps/v1/namespaces/" + namespace + "/deployments/" + spec.name, body: fixtureDeployment(namespace, sandbox, entry, imageRef, spec)},
		{path: "/api/v1/namespaces/" + namespace + "/services/" + spec.name, body: fixtureService(namespace, spec)},
	}
	for _, resource := range resources {
		if err := a.apply(ctx, resource.path, resource.body); err != nil {
			return err
		}
	}
	return nil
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

type fixtureWorkloadSpec struct {
	kind            string
	name            string
	containerName   string
	otelServiceName string
	extraEnv        []map[string]any
}

func httpAPIFixtureSpec() fixtureWorkloadSpec {
	return fixtureWorkloadSpec{
		kind:            "http_api_fixture",
		name:            "sandtrap-http-fixture",
		containerName:   "http-api",
		otelServiceName: "sandtrap-http-fixture",
		extraEnv: []map[string]any{
			{"name": "SYNTHETIC_INTERVAL", "value": "30s"},
		},
	}
}

func dependencyEmulatorFixtureSpec() fixtureWorkloadSpec {
	return fixtureWorkloadSpec{
		kind:            "dependency_emulator",
		name:            "sandtrap-dependency-emulator",
		containerName:   "dependency-emulator",
		otelServiceName: "sandtrap-dependency-emulator",
		extraEnv: []map[string]any{
			{"name": "SYNTHETIC_INTERVAL", "value": "30s"},
			{"name": "LATENCY_MS", "value": "0"},
			{"name": "FAILURE_RATE", "value": "0"},
		},
	}
}

func fixtureObjectMeta(name, namespace, sandboxID, kind string) map[string]any {
	return map[string]any{
		"name":      name,
		"namespace": namespace,
		"labels": map[string]string{
			"app.kubernetes.io/name":       name,
			"app.kubernetes.io/component":  "fixture",
			"app.kubernetes.io/managed-by": "sandtrap-controller",
			"sandtrap.dev/sandbox-id":      sandboxID,
			"sandtrap.dev/catalog-kind":    kind,
		},
	}
}

func fixtureDeployment(namespace string, sandbox lifecycle.Sandbox, entry catalog.Entry, imageRef string, spec fixtureWorkloadSpec) map[string]any {
	env := []any{
		map[string]any{"name": "OTEL_SERVICE_NAME", "value": spec.otelServiceName},
		map[string]any{"name": "OTEL_EXPORTER_OTLP_ENDPOINT", "value": "http://otel-collector.sandtrap-system.svc.cluster.local:4318"},
		map[string]any{"name": "OTEL_EXPORTER_OTLP_PROTOCOL", "value": "http/protobuf"},
	}
	for _, item := range spec.extraEnv {
		env = append(env, item)
	}
	return map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata":   fixtureObjectMeta(spec.name, namespace, sandbox.ID, spec.kind),
		"spec": map[string]any{
			"replicas": entry.Limits.Replicas,
			"selector": map[string]any{"matchLabels": map[string]string{"app.kubernetes.io/name": spec.name}},
			"template": map[string]any{
				"metadata": map[string]any{
					"labels": map[string]string{
						"app.kubernetes.io/name":      spec.name,
						"app.kubernetes.io/component": "fixture",
						"sandtrap.dev/sandbox-id":     sandbox.ID,
					},
				},
				"spec": map[string]any{
					"serviceAccountName":           "sandbox-workload",
					"automountServiceAccountToken": false,
					"securityContext": map[string]any{
						"runAsNonRoot": true,
						"runAsUser":    65532,
						"seccompProfile": map[string]any{"type": "RuntimeDefault"},
					},
					"containers": []any{
						map[string]any{
							"name":            spec.containerName,
							"image":           imageRef,
							"imagePullPolicy": "IfNotPresent",
							"ports":           []any{map[string]any{"name": "http", "containerPort": 8080}},
							"env":             env,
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

func fixtureService(namespace string, spec fixtureWorkloadSpec) map[string]any {
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Service",
		"metadata": map[string]any{
			"name":      spec.name,
			"namespace": namespace,
			"labels": map[string]string{
				"app.kubernetes.io/name":       spec.name,
				"app.kubernetes.io/component":  "fixture",
				"app.kubernetes.io/managed-by": "sandtrap-controller",
			},
		},
		"spec": map[string]any{
			"type":     "ClusterIP",
			"selector": map[string]string{"app.kubernetes.io/name": spec.name},
			"ports":    []any{map[string]any{"name": "http", "port": 80, "targetPort": "http"}},
		},
	}
}
