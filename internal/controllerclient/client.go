// Package controllerclient is the maintainer CLI HTTP client for the controller API.
package controllerclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sandtrap/platform/internal/controller"
	"github.com/sandtrap/platform/internal/metadata"
)

const actorHeader = "X-Sandtrap-Actor-ID"

// Client calls owner-scoped controller endpoints.
type Client struct {
	BaseURL    string
	ActorID    string
	HTTPClient *http.Client
}

// APIError is a controller error payload.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("controller HTTP %d: %s", e.Status, e.Message)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// TelemetryQueryResult is the controller-scoped telemetry response.
type TelemetryQueryResult struct {
	SandboxID     string          `json:"sandbox_id"`
	Signal        string          `json:"signal"`
	AppliedFilter string          `json:"applied_filter"`
	ScopedQuery   string          `json:"scoped_query"`
	Result        json.RawMessage `json:"result"`
}

func (c *Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (c *Client) base() string {
	return strings.TrimRight(c.BaseURL, "/")
}

// Create creates or idempotently reconciles a sandbox.
func (c *Client) Create(ctx context.Context, id, namespace, idempotencyKey string) (controller.SandboxView, int, error) {
	body, err := json.Marshal(struct {
		ID        string `json:"id"`
		Namespace string `json:"namespace,omitempty"`
	}{ID: id, Namespace: namespace})
	if err != nil {
		return controller.SandboxView{}, 0, err
	}
	var view controller.SandboxView
	status, err := c.do(ctx, http.MethodPost, "/api/v1/sandboxes", body, idempotencyKey, &view)
	return view, status, err
}

// List returns sandboxes owned by the configured actor.
func (c *Client) List(ctx context.Context) ([]metadata.Sandbox, error) {
	var payload struct {
		Sandboxes []metadata.Sandbox `json:"sandboxes"`
	}
	_, err := c.do(ctx, http.MethodGet, "/api/v1/sandboxes", nil, "", &payload)
	return payload.Sandboxes, err
}

// Inspect returns one owned sandbox view.
func (c *Client) Inspect(ctx context.Context, id string) (controller.SandboxView, error) {
	var view controller.SandboxView
	_, err := c.do(ctx, http.MethodGet, "/api/v1/sandboxes/"+id, nil, "", &view)
	return view, err
}

// Destroy tears down namespace-owned compute for an owned sandbox.
func (c *Client) Destroy(ctx context.Context, id, idempotencyKey string) (controller.SandboxView, error) {
	var view controller.SandboxView
	_, err := c.do(ctx, http.MethodDelete, "/api/v1/sandboxes/"+id, nil, idempotencyKey, &view)
	return view, err
}

// ProvisionResource admits and deploys a finite catalog kind into an owned sandbox.
func (c *Client) ProvisionResource(ctx context.Context, sandboxID, kind, idempotencyKey string) (controller.SandboxView, int, error) {
	body, err := json.Marshal(struct {
		Kind string `json:"kind"`
	}{Kind: kind})
	if err != nil {
		return controller.SandboxView{}, 0, err
	}
	var view controller.SandboxView
	status, err := c.do(ctx, http.MethodPost, "/api/v1/sandboxes/"+sandboxID+"/resources", body, idempotencyKey, &view)
	return view, status, err
}

// QueryTelemetry runs an ownership-checked, sandbox-scoped telemetry query.
func (c *Client) QueryTelemetry(ctx context.Context, sandboxID, signal, query string) (TelemetryQueryResult, error) {
	body, err := json.Marshal(struct {
		Signal string `json:"signal"`
		Query  string `json:"query"`
	}{Signal: signal, Query: query})
	if err != nil {
		return TelemetryQueryResult{}, err
	}
	var result TelemetryQueryResult
	_, err = c.do(ctx, http.MethodPost, "/api/v1/sandboxes/"+sandboxID+"/telemetry/query", body, "", &result)
	return result, err
}

func (c *Client) do(ctx context.Context, method, path string, body []byte, idempotencyKey string, out any) (int, error) {
	if strings.TrimSpace(c.BaseURL) == "" {
		return 0, fmt.Errorf("controller URL is required")
	}
	if strings.TrimSpace(c.ActorID) == "" {
		return 0, fmt.Errorf("actor id is required")
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base()+path, reader)
	if err != nil {
		return 0, fmt.Errorf("invalid controller URL")
	}
	req.Header.Set(actorHeader, c.ActorID)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return 0, fmt.Errorf("controller is unavailable: %w", err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("controller response could not be read")
	}
	if resp.StatusCode >= 300 {
		return resp.StatusCode, decodeAPIError(resp.StatusCode, payload)
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return resp.StatusCode, nil
	}
	if err := json.Unmarshal(payload, out); err != nil {
		return resp.StatusCode, fmt.Errorf("controller returned an invalid JSON response")
	}
	return resp.StatusCode, nil
}

func decodeAPIError(status int, payload []byte) error {
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(payload, &envelope); err == nil && (envelope.Error.Code != "" || envelope.Error.Message != "") {
		return &APIError{Status: status, Code: envelope.Error.Code, Message: envelope.Error.Message}
	}
	message := strings.TrimSpace(string(payload))
	if message == "" {
		message = http.StatusText(status)
	}
	return &APIError{Status: status, Message: message}
}
