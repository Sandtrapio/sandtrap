package kubernetes

import "fmt"

// The OpenTelemetry collector Service name is set explicitly as
// fullnameOverride in infra/values/otel-collector.yaml. Keep the two in step;
// collector_test.go fails when they differ.
const (
	// CollectorServiceName is the collector Service and Deployment name.
	CollectorServiceName = "otel-collector"
	// CollectorNamespace is the namespace the collector runs in.
	CollectorNamespace = "sandtrap-system"
	// CollectorSandboxHTTPPort is the sandbox OTLP/HTTP receiver port.
	CollectorSandboxHTTPPort = 4318
	// CollectorHealthPort is the collector health_check extension port.
	CollectorHealthPort = 13133
)

// CollectorSandboxEndpoint is the OTLP/HTTP endpoint injected into sandbox workloads.
var CollectorSandboxEndpoint = fmt.Sprintf("http://%s.%s.svc.cluster.local:%d", CollectorServiceName, CollectorNamespace, CollectorSandboxHTTPPort)

// CollectorHealthURL is the default controller health probe URL. It uses the
// short in-namespace name, as the controller runs in the same namespace.
var CollectorHealthURL = fmt.Sprintf("http://%s:%d/", CollectorServiceName, CollectorHealthPort)
