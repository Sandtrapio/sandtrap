// Package controllertest builds the real Sandtrap sandbox HTTP handler on
// in-memory dependencies. It exists so other repositories can run their
// client contract tests against Sandtrap's actual routes, request validation
// and response shapes without Postgres, Kubernetes or telemetry backends.
// It must never be wired into the production controller.
package controllertest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sandtrap/platform/internal/catalog"
	"github.com/sandtrap/platform/internal/controller"
	"github.com/sandtrap/platform/internal/lifecycle"
	"github.com/sandtrap/platform/internal/metadata"
)

// Handler returns a mux serving the real sandbox API routes.
func Handler() http.Handler {
	service := controller.SandboxService{
		Repository: newRepository(),
		Namespaces: noopNamespaces{},
		Workloads:  noopWorkloads{},
		Catalog:    fixtureCatalog{},
		Logs:       querier{},
		Traces:     querier{},
		Metrics:    querier{},
	}
	mux := http.NewServeMux()
	controller.SandboxHandler{Service: &service}.Register(mux)
	return mux
}

type noopNamespaces struct{}

func (noopNamespaces) EnsureSandboxNamespace(context.Context, lifecycle.Sandbox) error { return nil }
func (noopNamespaces) DeleteSandboxNamespace(context.Context, lifecycle.Sandbox) error { return nil }

type noopWorkloads struct{}

func (noopWorkloads) EnsureCatalogWorkload(context.Context, lifecycle.Sandbox, catalog.Entry, string) error {
	return nil
}

// fixtureCatalog admits only http_api_fixture, the one kind Sandtrap supports.
type fixtureCatalog struct{}

func (fixtureCatalog) Entry(kind string) (catalog.Entry, error) {
	if kind != "http_api_fixture" {
		return catalog.Entry{}, fmt.Errorf("resource kind %q is not in the catalog", kind)
	}
	return catalog.Entry{
		Kind:    kind,
		Version: "0.1.0",
		Image: catalog.Image{
			Repository: "sandtrap/http-api-fixture",
			Tag:        "0.1.0",
			Digest:     "sha256:" + strings.Repeat("c", 64),
		},
		Limits:    catalog.Limits{CPURequest: "25m", CPULimit: "100m", MemoryRequest: "32Mi", MemoryLimit: "96Mi", Replicas: 1},
		Telemetry: catalog.Telemetry{Origin: "sandbox"},
		Lifecycle: catalog.Lifecycle{Provisioner: "controller", Teardown: "namespace_delete", Ownership: "platform"},
		Admission: catalog.Admission{RequireDigest: true},
	}, nil
}

type querier struct{}

var emptyResult = json.RawMessage(`{"status":"success","data":{"result":[]}}`)

func (querier) QueryLogs(context.Context, string, time.Time, time.Time, int) (json.RawMessage, error) {
	return emptyResult, nil
}
func (querier) QueryTraces(context.Context, string, time.Time, time.Time, int) (json.RawMessage, error) {
	return emptyResult, nil
}
func (querier) QueryMetrics(context.Context, string, time.Time, time.Time, time.Duration) (json.RawMessage, error) {
	return emptyResult, nil
}

// repository is a mutex-guarded in-memory controller.SandboxRepository.
type repository struct {
	mu         sync.Mutex
	sandboxes  map[string]metadata.Sandbox
	operations map[string]metadata.Operation
	events     map[string][]metadata.Event
	resources  map[string][]metadata.Resource
}

func newRepository() *repository {
	return &repository{
		sandboxes:  map[string]metadata.Sandbox{},
		operations: map[string]metadata.Operation{},
		events:     map[string][]metadata.Event{},
		resources:  map[string][]metadata.Resource{},
	}
}

func (r *repository) UpsertActor(context.Context, metadata.Actor) error { return nil }

func (r *repository) CreateSandbox(_ context.Context, sandbox metadata.Sandbox) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.sandboxes[sandbox.ID]; exists {
		return errors.New("duplicate sandbox")
	}
	r.sandboxes[sandbox.ID] = sandbox
	return nil
}

func (r *repository) Sandbox(_ context.Context, id string) (metadata.Sandbox, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sandbox, exists := r.sandboxes[id]
	if !exists {
		return metadata.Sandbox{}, metadata.ErrNotFound
	}
	return sandbox, nil
}

func (r *repository) SandboxesByOwner(_ context.Context, ownerID string) ([]metadata.Sandbox, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var result []metadata.Sandbox
	for _, sandbox := range r.sandboxes {
		if sandbox.OwnerID == ownerID {
			result = append(result, sandbox)
		}
	}
	return result, nil
}

func (r *repository) CreateResource(_ context.Context, resource metadata.Resource) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resources[resource.SandboxID] = append(r.resources[resource.SandboxID], resource)
	return nil
}

func (r *repository) ResourcesBySandbox(_ context.Context, id string) ([]metadata.Resource, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]metadata.Resource(nil), r.resources[id]...), nil
}

func (r *repository) EventsBySandbox(_ context.Context, id string) ([]metadata.Event, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]metadata.Event(nil), r.events[id]...), nil
}

func (r *repository) TelemetryReferencesBySandbox(context.Context, string) ([]metadata.TelemetryReference, error) {
	return nil, nil
}

func (r *repository) CreateOperation(_ context.Context, operation metadata.Operation) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.operations[operation.IdempotencyKey]; exists {
		return false, nil
	}
	r.operations[operation.IdempotencyKey] = operation
	return true, nil
}

func (r *repository) OperationByIdempotencyKey(_ context.Context, key string) (metadata.Operation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	operation, exists := r.operations[key]
	if !exists {
		return metadata.Operation{}, metadata.ErrNotFound
	}
	return operation, nil
}

func (r *repository) ClaimDestroy(_ context.Context, sandboxID, ownerID, operationID, key string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.operations[key]; exists {
		return false, nil
	}
	sandbox, exists := r.sandboxes[sandboxID]
	if !exists || sandbox.OwnerID != ownerID || sandbox.State == "tearing_down" || sandbox.State == "torn_down" {
		return false, nil
	}
	r.operations[key] = metadata.Operation{ID: operationID, SandboxID: sandboxID, Type: "destroy", IdempotencyKey: key, State: "running"}
	sandbox.State = "tearing_down"
	r.sandboxes[sandboxID] = sandbox
	return true, nil
}

func (r *repository) CompleteLifecycleOperation(_ context.Context, sandboxID, key, state, eventType, actorID string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	sandbox, exists := r.sandboxes[sandboxID]
	if !exists {
		return metadata.ErrNotFound
	}
	operation, exists := r.operations[key]
	if !exists {
		return metadata.ErrNotFound
	}
	operation.State = "succeeded"
	operation.FinishedAt = &at
	r.operations[key] = operation
	sandbox.State = state
	if state == "torn_down" {
		sandbox.TornDownAt = &at
	}
	r.sandboxes[sandboxID] = sandbox
	r.addEvent(sandboxID, eventType, actorID, at)
	return nil
}

func (r *repository) FailLifecycleOperation(_ context.Context, sandboxID, key, eventType, actorID, message string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	sandbox := r.sandboxes[sandboxID]
	sandbox.State = "failed"
	r.sandboxes[sandboxID] = sandbox
	r.failOperation(sandboxID, key, eventType, actorID, message, at)
	return nil
}

func (r *repository) FailOperation(_ context.Context, sandboxID, key, eventType, actorID, message string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failOperation(sandboxID, key, eventType, actorID, message, at)
	return nil
}

func (r *repository) failOperation(sandboxID, key, eventType, actorID, message string, at time.Time) {
	operation := r.operations[key]
	operation.State = "failed"
	operation.ErrorMessage = &message
	r.operations[key] = operation
	r.addEvent(sandboxID, eventType, actorID, at)
}

func (r *repository) addEvent(sandboxID, eventType, actorID string, at time.Time) {
	r.events[sandboxID] = append(r.events[sandboxID], metadata.Event{
		SandboxID: sandboxID, Type: eventType, ActorID: &actorID, OccurredAt: at, Details: json.RawMessage(`{}`),
	})
}

var _ controller.SandboxRepository = (*repository)(nil)
