package platformstatus

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
)

type KubernetesClient struct {
	BaseURL, Namespace, Token string
	HTTP                      *http.Client
}

func InClusterKubernetesClient() (*KubernetesClient, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, fmt.Errorf("Kubernetes service environment is unavailable")
	}
	token, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/token")
	if err != nil {
		return nil, fmt.Errorf("service account token unavailable")
	}
	ca, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/ca.crt")
	if err != nil {
		return nil, fmt.Errorf("Kubernetes CA unavailable")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, fmt.Errorf("Kubernetes CA is invalid")
	}
	ns, _ := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace")
	return &KubernetesClient{BaseURL: "https://" + host + ":" + port, Namespace: strings.TrimSpace(string(ns)), Token: strings.TrimSpace(string(token)), HTTP: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}}, nil
}

func (k *KubernetesClient) get(ctx context.Context, path string, out any) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, k.BaseURL+path, nil)
	req.Header.Set("Authorization", "Bearer "+k.Token)
	resp, err := k.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("Kubernetes API unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return fmt.Errorf("Kubernetes API permission denied")
	}
	if resp.StatusCode == 404 {
		return fmt.Errorf("required Kubernetes resource is missing")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Kubernetes API returned HTTP %d", resp.StatusCode)
	}
	if out != nil && json.NewDecoder(resp.Body).Decode(out) != nil {
		return fmt.Errorf("invalid Kubernetes API response")
	}
	return nil
}

func (k *KubernetesClient) Probes() []Probe {
	ns := k.Namespace
	workloads := []struct{ name, release string }{
		{"kubernetes.postgresql", "sandtrap-postgresql"},
		{"kubernetes.loki", "loki"},
		{"kubernetes.tempo", "tempo"},
		{"kubernetes.prometheus", "prometheus"},
		{"kubernetes.otel_collector", "otel-collector"},
	}
	probes := []Probe{{Name: "kubernetes.api", Critical: true, Run: func(ctx context.Context) error { return k.get(ctx, "/version", &map[string]any{}) }}}
	for _, workload := range workloads {
		w := workload
		probes = append(probes, Probe{Name: w.name, Critical: w.name == "kubernetes.postgresql", Run: func(ctx context.Context) error {
			type condition struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			}
			type pod struct {
				Status struct {
					Conditions []condition `json:"conditions"`
				} `json:"status"`
			}
			var result struct {
				Items []pod `json:"items"`
			}
			path := "/api/v1/namespaces/" + ns + "/pods?labelSelector=" + url.QueryEscape("app.kubernetes.io/instance="+w.release)
			if err := k.get(ctx, path, &result); err != nil {
				return err
			}
			if len(result.Items) == 0 {
				return fmt.Errorf("required workload has no pods")
			}
			ready := 0
			for _, pod := range result.Items {
				for _, condition := range pod.Status.Conditions {
					if condition.Type == "Ready" && condition.Status == "True" {
						ready++
						break
					}
				}
			}
			if ready < len(result.Items) {
				return fmt.Errorf("workload is not ready (%d/%d pods)", ready, len(result.Items))
			}
			return nil
		}})
	}
	return probes
}
