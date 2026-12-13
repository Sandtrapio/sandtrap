// Package controllerclient is the maintainer CLI HTTP client for the controller API.
package controllerclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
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

// Agent Memory Methods

// AgentSessionResult is the response for session operations.
type AgentSessionResult struct {
	Session metadata.AgentSession `json:"session"`
	Resumed bool                  `json:"resumed,omitempty"`
}

// StartAgentSession starts or resumes an agent session in a sandbox.
func (c *Client) StartAgentSession(ctx context.Context, sandboxID string, triggerContext json.RawMessage) (AgentSessionResult, int, error) {
	body, err := json.Marshal(struct {
		TriggerContext json.RawMessage `json:"trigger_context,omitempty"`
	}{TriggerContext: triggerContext})
	if err != nil {
		return AgentSessionResult{}, 0, err
	}
	var result AgentSessionResult
	status, err := c.do(ctx, http.MethodPost, "/api/v1/sandboxes/"+sandboxID+"/agent/sessions", body, "", &result)
	return result, status, err
}

// ListAgentSessions lists all sessions for a sandbox.
func (c *Client) ListAgentSessions(ctx context.Context, sandboxID string) ([]metadata.AgentSession, error) {
	var payload struct {
		Sessions []metadata.AgentSession `json:"sessions"`
	}
	_, err := c.do(ctx, http.MethodGet, "/api/v1/sandboxes/"+sandboxID+"/agent/sessions", nil, "", &payload)
	return payload.Sessions, err
}

// EndAgentSession ends an agent session.
func (c *Client) EndAgentSession(ctx context.Context, sandboxID, sessionID, state string) error {
	body, err := json.Marshal(struct {
		State string `json:"state,omitempty"`
	}{State: state})
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodPost, "/api/v1/sandboxes/"+sandboxID+"/agent/sessions/"+sessionID+"/end", body, "", nil)
	return err
}

// StoreMemoryInput defines the input for storing a memory.
type StoreMemoryInput struct {
	SessionID       *string  `json:"session_id,omitempty"`
	Domain          string   `json:"domain"`
	MemoryType      string   `json:"memory_type"`
	Title           string   `json:"title"`
	Content         string   `json:"content"`
	Tags            []string `json:"tags,omitempty"`
	ImportanceScore float64  `json:"importance_score,omitempty"`
	ExpiresIn       string   `json:"expires_in,omitempty"`
	GenerateEmbed   bool     `json:"generate_embed,omitempty"`
}

// StoreMemory stores a memory in a sandbox.
func (c *Client) StoreMemory(ctx context.Context, sandboxID string, input StoreMemoryInput) (metadata.AgentMemoryEntry, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return metadata.AgentMemoryEntry{}, err
	}
	var payload struct {
		Memory metadata.AgentMemoryEntry `json:"memory"`
	}
	_, err = c.do(ctx, http.MethodPost, "/api/v1/sandboxes/"+sandboxID+"/agent/memories", body, "", &payload)
	return payload.Memory, err
}

// QueryMemoriesInput defines filters for querying memories.
type QueryMemoriesInput struct {
	SessionID       string
	Domain          string
	MemoryType      string
	Tags            string
	IncludePlatform bool
	Limit           int
}

// QueryMemories queries memories in a sandbox.
func (c *Client) QueryMemories(ctx context.Context, sandboxID string, input QueryMemoriesInput) ([]metadata.AgentMemoryEntry, error) {
	path := "/api/v1/sandboxes/" + sandboxID + "/agent/memories"
	params := []string{}
	if input.SessionID != "" {
		params = append(params, "session_id="+input.SessionID)
	}
	if input.Domain != "" {
		params = append(params, "domain="+input.Domain)
	}
	if input.MemoryType != "" {
		params = append(params, "memory_type="+input.MemoryType)
	}
	if input.Tags != "" {
		params = append(params, "tags="+input.Tags)
	}
	if input.IncludePlatform {
		params = append(params, "include_platform=true")
	}
	if input.Limit > 0 {
		params = append(params, fmt.Sprintf("limit=%d", input.Limit))
	}
	if len(params) > 0 {
		path += "?" + strings.Join(params, "&")
	}
	var payload struct {
		Memories []metadata.AgentMemoryEntry `json:"memories"`
	}
	_, err := c.do(ctx, http.MethodGet, path, nil, "", &payload)
	return payload.Memories, err
}

// SearchSimilarInput defines input for similarity search.
type SearchSimilarInput struct {
	Query           string `json:"query"`
	Domain          string `json:"domain,omitempty"`
	MinSimilarity   float64 `json:"min_similarity,omitempty"`
	IncludePlatform bool   `json:"include_platform,omitempty"`
	Limit           int    `json:"limit,omitempty"`
}

// SearchSimilar searches for similar memories.
func (c *Client) SearchSimilar(ctx context.Context, sandboxID string, input SearchSimilarInput) ([]metadata.AgentMemoryEntry, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Memories []metadata.AgentMemoryEntry `json:"memories"`
	}
	_, err = c.do(ctx, http.MethodPost, "/api/v1/sandboxes/"+sandboxID+"/agent/memories/search", body, "", &payload)
	return payload.Memories, err
}

// PromoteMemory promotes a memory to platform scope.
func (c *Client) PromoteMemory(ctx context.Context, sandboxID, memoryID string) error {
	_, err := c.do(ctx, http.MethodPost, "/api/v1/sandboxes/"+sandboxID+"/agent/memories/"+memoryID+"/promote", nil, "", nil)
	return err
}

// ArchiveMemory archives a memory.
func (c *Client) ArchiveMemory(ctx context.Context, sandboxID, memoryID string) error {
	_, err := c.do(ctx, http.MethodDelete, "/api/v1/sandboxes/"+sandboxID+"/agent/memories/"+memoryID, nil, "", nil)
	return err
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
		return 0, transportError(err)
	}
	defer func() { _ = resp.Body.Close() }()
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

// transportError describes a failed HTTP round trip without credentials.
// net/http wraps the failure in a *url.Error that carries a request URL, which
// after a redirect is the redirect target, and any of user information, query
// string or fragment can hold a token. The error is rebuilt from the operation,
// the URL reduced to scheme, host and path, and the underlying cause.
func transportError(err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return fmt.Errorf("controller is unavailable: %s", RedactURLs(err.Error()))
	}
	return fmt.Errorf("controller is unavailable: %s %q: %w", urlErr.Op, redactURL(urlErr.URL), redactedCause{urlErr.Err})
}

// redactedCause keeps the cause chain usable with errors.Is while scrubbing
// URLs from its text.
type redactedCause struct{ err error }

func (r redactedCause) Error() string { return RedactURLs(r.err.Error()) }
func (r redactedCause) Unwrap() error { return r.err }

var urlInText = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s"'<>]+`)

// redactURL keeps scheme, host and path. User information, the query string
// and the fragment can carry credentials and are dropped.
func redactURL(raw string) string {
	trimmed := strings.TrimRight(raw, ":.,;)")
	suffix := raw[len(trimmed):]
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return "<unparseable URL>" + suffix
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""
	parsed.RawFragment = ""
	return parsed.String() + suffix
}

// RedactURLs reduces every URL in text to scheme, host and path.
func RedactURLs(text string) string {
	return urlInText.ReplaceAllStringFunc(text, redactURL)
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
