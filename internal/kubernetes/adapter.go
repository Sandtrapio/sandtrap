package kubernetes

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sandtrap/platform/internal/lifecycle"
)

const (
	serviceAccountDirectory = "/var/run/secrets/kubernetes.io/serviceaccount"
	fieldManager            = "sandtrap-controller"
)

var namespacePattern = regexp.MustCompile(`^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$`)

type httpDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// Adapter reconciles the namespace-level Kubernetes isolation contract. It
// uses server-side apply so interrupted or repeated provisioning repairs drift.
type Adapter struct {
	baseURL string
	token   string
	client  httpDoer
}

// NewInCluster creates an adapter from the mounted Kubernetes service-account
// token and CA certificate. It is intended for the controller Deployment.
func NewInCluster() (*Adapter, error) {
	host := os.Getenv("KUBERNETES_SERVICE_HOST")
	port := os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, errors.New("in-cluster Kubernetes service environment is unavailable")
	}

	token, err := os.ReadFile(filepath.Join(serviceAccountDirectory, "token"))
	if err != nil {
		return nil, fmt.Errorf("read Kubernetes service-account token: %w", err)
	}
	ca, err := os.ReadFile(filepath.Join(serviceAccountDirectory, "ca.crt"))
	if err != nil {
		return nil, fmt.Errorf("read Kubernetes service CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, errors.New("invalid Kubernetes service CA")
	}

	transport := &http.Transport{
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
	}
	return New("https://"+net.JoinHostPort(host, port), &http.Client{Transport: transport, Timeout: 30 * time.Second}, strings.TrimSpace(string(token)))
}

// New creates an adapter with explicit transport configuration. Production
// controller code should normally call NewInCluster.
func New(baseURL string, client httpDoer, token string) (*Adapter, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, errors.New("invalid Kubernetes API base URL")
	}
	loopbackHTTP := parsed.Scheme == "http" && (parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "localhost" || parsed.Hostname() == "::1")
	if parsed.Scheme != "https" && !loopbackHTTP {
		return nil, errors.New("the Kubernetes API base URL must use HTTPS")
	}
	if client == nil {
		return nil, errors.New("a Kubernetes HTTP client is required")
	}
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("a Kubernetes bearer token is required")
	}
	return &Adapter{baseURL: strings.TrimRight(baseURL, "/"), client: client, token: token}, nil
}

// EnsureSandboxNamespace creates or repairs the namespace, workload service
// account, resource quota, default-deny policy, and DNS/OTLP egress policy.
func (a *Adapter) EnsureSandboxNamespace(ctx context.Context, sandbox lifecycle.Sandbox) error {
	namespace, err := sandboxNamespace(sandbox)
	if err != nil {
		return err
	}
	if strings.TrimSpace(sandbox.ID) == "" || strings.TrimSpace(sandbox.OwnerID) == "" {
		return errors.New("sandbox and owner identifiers are required")
	}

	resources := []struct {
		path string
		body any
	}{
		{path: "/api/v1/namespaces/" + namespace, body: namespaceResource(sandbox, namespace)},
		{path: "/api/v1/namespaces/" + namespace + "/serviceaccounts/sandbox-workload", body: serviceAccountResource(namespace)},
		{path: "/api/v1/namespaces/" + namespace + "/resourcequotas/sandbox-default", body: quotaResource(namespace)},
		{path: "/apis/networking.k8s.io/v1/namespaces/" + namespace + "/networkpolicies/default-deny", body: defaultDenyResource(namespace)},
		{path: "/apis/networking.k8s.io/v1/namespaces/" + namespace + "/networkpolicies/allow-dns-and-otel", body: egressResource(namespace)},
	}
	for _, resource := range resources {
		if err := a.apply(ctx, resource.path, resource.body); err != nil {
			return err
		}
	}
	return nil
}

// DeleteSandboxNamespace requests namespace deletion. A missing or already
// deleting namespace is a successful idempotent outcome.
func (a *Adapter) DeleteSandboxNamespace(ctx context.Context, sandbox lifecycle.Sandbox) error {
	namespace, err := sandboxNamespace(sandbox)
	if err != nil {
		return err
	}
	request, err := a.request(ctx, http.MethodDelete, "/api/v1/namespaces/"+namespace, nil, "application/json")
	if err != nil {
		return err
	}
	response, err := a.client.Do(request)
	if err != nil {
		return fmt.Errorf("delete namespace %q: %w", namespace, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusOK || response.StatusCode == http.StatusAccepted || response.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return nil
	}
	return responseError("delete", namespace, response)
}

func (a *Adapter) apply(ctx context.Context, path string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode Kubernetes resource: %w", err)
	}
	request, err := a.request(ctx, http.MethodPatch, path, body, "application/apply-patch+yaml")
	if err != nil {
		return err
	}
	query := request.URL.Query()
	query.Set("fieldManager", fieldManager)
	query.Set("force", "true")
	request.URL.RawQuery = query.Encode()

	response, err := a.client.Do(request)
	if err != nil {
		return fmt.Errorf("apply %q: %w", path, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusOK || response.StatusCode == http.StatusCreated {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return nil
	}
	return responseError("apply", path, response)
}

func (a *Adapter) request(ctx context.Context, method, path string, body []byte, contentType string) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+a.token)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", contentType)
	return request, nil
}

func responseError(operation, resource string, response *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	message := ""
	var status struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &status) == nil {
		message = status.Message
	}
	message = strings.Join(strings.Fields(message), " ")
	if len(message) > 512 {
		message = message[:512]
	}
	if message == "" {
		message = http.StatusText(response.StatusCode)
	}
	return fmt.Errorf("kubernetes: %s %q failed with status %d: %s", operation, resource, response.StatusCode, message)
}

func sandboxNamespace(sandbox lifecycle.Sandbox) (string, error) {
	namespace := sandbox.Namespace
	if namespace == "" {
		namespace = sandbox.ID
	}
	if len(namespace) > 63 || !namespacePattern.MatchString(namespace) {
		return "", fmt.Errorf("sandbox namespace %q is not a valid DNS label", namespace)
	}
	return namespace, nil
}

func objectMeta(name, namespace string) map[string]any {
	metadata := map[string]any{
		"name": name,
		"labels": map[string]string{
			"app.kubernetes.io/managed-by": "sandtrap-controller",
			"sandtrap.dev/component":       "sandbox-boundary",
		},
	}
	if namespace != "" {
		metadata["namespace"] = namespace
	}
	return metadata
}

func namespaceResource(sandbox lifecycle.Sandbox, namespace string) map[string]any {
	metadata := objectMeta(namespace, "")
	metadata["annotations"] = map[string]string{
		"sandtrap.dev/sandbox-id": sandbox.ID,
		"sandtrap.dev/owner-id":   sandbox.OwnerID,
	}
	labels := metadata["labels"].(map[string]string)
	labels["pod-security.kubernetes.io/enforce"] = "restricted"
	labels["pod-security.kubernetes.io/audit"] = "restricted"
	labels["pod-security.kubernetes.io/warn"] = "restricted"
	return map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": metadata}
}

func serviceAccountResource(namespace string) map[string]any {
	return map[string]any{
		"apiVersion":                   "v1",
		"kind":                         "ServiceAccount",
		"metadata":                     objectMeta("sandbox-workload", namespace),
		"automountServiceAccountToken": false,
	}
}

func quotaResource(namespace string) map[string]any {
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "ResourceQuota",
		"metadata":   objectMeta("sandbox-default", namespace),
		"spec": map[string]any{"hard": map[string]string{
			"requests.cpu":           "500m",
			"requests.memory":        "512Mi",
			"limits.cpu":             "1",
			"limits.memory":          "1Gi",
			"pods":                   "10",
			"services":               "5",
			"persistentvolumeclaims": "2",
			"requests.storage":       "5Gi",
		}},
	}
}

func defaultDenyResource(namespace string) map[string]any {
	return map[string]any{
		"apiVersion": "networking.k8s.io/v1",
		"kind":       "NetworkPolicy",
		"metadata":   objectMeta("default-deny", namespace),
		"spec": map[string]any{
			"podSelector": map[string]any{},
			"policyTypes": []string{"Ingress", "Egress"},
		},
	}
}

func egressResource(namespace string) map[string]any {
	return map[string]any{
		"apiVersion": "networking.k8s.io/v1",
		"kind":       "NetworkPolicy",
		"metadata":   objectMeta("allow-dns-and-otel", namespace),
		"spec": map[string]any{
			"podSelector": map[string]any{},
			"policyTypes": []string{"Egress"},
			"egress": []any{
				map[string]any{
					"to": []any{map[string]any{
						"namespaceSelector": map[string]any{"matchLabels": map[string]string{"kubernetes.io/metadata.name": "kube-system"}},
						"podSelector":       map[string]any{"matchLabels": map[string]string{"k8s-app": "kube-dns"}},
					}},
					"ports": []any{
						map[string]any{"protocol": "UDP", "port": 53},
						map[string]any{"protocol": "TCP", "port": 53},
					},
				},
				map[string]any{
					"to": []any{map[string]any{
						"namespaceSelector": map[string]any{"matchLabels": map[string]string{"kubernetes.io/metadata.name": "sandtrap-system"}},
					}},
					"ports": []any{
						map[string]any{"protocol": "TCP", "port": 4317},
						map[string]any{"protocol": "TCP", "port": 4318},
					},
				},
			},
		},
	}
}
