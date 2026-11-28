package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sandtrap/platform/internal/lifecycle"
	"github.com/sandtrap/platform/internal/metadata"
)

type sandboxRepositoryFake struct {
	sandboxes  map[string]metadata.Sandbox
	operations map[string]metadata.Operation
	events     map[string][]metadata.Event
	resources  map[string][]metadata.Resource
}

func newSandboxRepositoryFake() *sandboxRepositoryFake {
	return &sandboxRepositoryFake{
		sandboxes:  map[string]metadata.Sandbox{},
		operations: map[string]metadata.Operation{},
		events:     map[string][]metadata.Event{},
		resources:  map[string][]metadata.Resource{},
	}
}

func (f *sandboxRepositoryFake) UpsertActor(context.Context, metadata.Actor) error { return nil }
func (f *sandboxRepositoryFake) CreateSandbox(_ context.Context, sandbox metadata.Sandbox) error {
	if _, exists := f.sandboxes[sandbox.ID]; exists {
		return errors.New("duplicate sandbox")
	}
	f.sandboxes[sandbox.ID] = sandbox
	return nil
}
func (f *sandboxRepositoryFake) Sandbox(_ context.Context, id string) (metadata.Sandbox, error) {
	sandbox, exists := f.sandboxes[id]
	if !exists {
		return metadata.Sandbox{}, metadata.ErrNotFound
	}
	return sandbox, nil
}
func (f *sandboxRepositoryFake) SandboxesByOwner(_ context.Context, ownerID string) ([]metadata.Sandbox, error) {
	var result []metadata.Sandbox
	for _, sandbox := range f.sandboxes {
		if sandbox.OwnerID == ownerID {
			result = append(result, sandbox)
		}
	}
	return result, nil
}
func (f *sandboxRepositoryFake) CreateResource(_ context.Context, resource metadata.Resource) error {
	f.resources[resource.SandboxID] = append(f.resources[resource.SandboxID], resource)
	return nil
}
func (f *sandboxRepositoryFake) ResourcesBySandbox(_ context.Context, id string) ([]metadata.Resource, error) {
	return f.resources[id], nil
}
func (f *sandboxRepositoryFake) EventsBySandbox(_ context.Context, id string) ([]metadata.Event, error) {
	return f.events[id], nil
}
func (f *sandboxRepositoryFake) TelemetryReferencesBySandbox(context.Context, string) ([]metadata.TelemetryReference, error) {
	return nil, nil
}
func (f *sandboxRepositoryFake) CreateOperation(_ context.Context, operation metadata.Operation) (bool, error) {
	if _, exists := f.operations[operation.IdempotencyKey]; exists {
		return false, nil
	}
	f.operations[operation.IdempotencyKey] = operation
	return true, nil
}
func (f *sandboxRepositoryFake) OperationByIdempotencyKey(_ context.Context, key string) (metadata.Operation, error) {
	operation, exists := f.operations[key]
	if !exists {
		return metadata.Operation{}, metadata.ErrNotFound
	}
	return operation, nil
}
func (f *sandboxRepositoryFake) ClaimDestroy(_ context.Context, sandboxID, ownerID, operationID, key string) (bool, error) {
	if _, exists := f.operations[key]; exists {
		return false, nil
	}
	sandbox, exists := f.sandboxes[sandboxID]
	if !exists || sandbox.OwnerID != ownerID || sandbox.State == "tearing_down" || sandbox.State == "torn_down" {
		return false, nil
	}
	f.operations[key] = metadata.Operation{ID: operationID, SandboxID: sandboxID, Type: "destroy", IdempotencyKey: key, State: "running"}
	sandbox.State = "tearing_down"
	f.sandboxes[sandboxID] = sandbox
	return true, nil
}
func (f *sandboxRepositoryFake) CompleteLifecycleOperation(_ context.Context, sandboxID, key, state, eventType, actorID string, at time.Time) error {
	sandbox, exists := f.sandboxes[sandboxID]
	if !exists {
		return metadata.ErrNotFound
	}
	operation, exists := f.operations[key]
	if !exists {
		return metadata.ErrNotFound
	}
	operation.State = "succeeded"
	operation.FinishedAt = &at
	f.operations[key] = operation
	sandbox.State = state
	if state == "torn_down" {
		sandbox.TornDownAt = &at
	}
	f.sandboxes[sandboxID] = sandbox
	f.events[sandboxID] = append(f.events[sandboxID], metadata.Event{SandboxID: sandboxID, Type: eventType, ActorID: &actorID, OccurredAt: at, Details: json.RawMessage(`{}`)})
	return nil
}
func (f *sandboxRepositoryFake) FailLifecycleOperation(_ context.Context, sandboxID, key, eventType, actorID, message string, at time.Time) error {
	sandbox := f.sandboxes[sandboxID]
	sandbox.State = "failed"
	f.sandboxes[sandboxID] = sandbox
	operation := f.operations[key]
	operation.State = "failed"
	operation.ErrorMessage = &message
	f.operations[key] = operation
	f.events[sandboxID] = append(f.events[sandboxID], metadata.Event{SandboxID: sandboxID, Type: eventType, ActorID: &actorID, OccurredAt: at, Details: json.RawMessage(`{}`)})
	return nil
}
func (f *sandboxRepositoryFake) FailOperation(_ context.Context, sandboxID, key, eventType, actorID, message string, at time.Time) error {
	operation := f.operations[key]
	operation.State = "failed"
	operation.ErrorMessage = &message
	f.operations[key] = operation
	f.events[sandboxID] = append(f.events[sandboxID], metadata.Event{SandboxID: sandboxID, Type: eventType, ActorID: &actorID, OccurredAt: at, Details: json.RawMessage(`{}`)})
	return nil
}

type namespaceManagerFake struct {
	ensured   []lifecycle.Sandbox
	deleted   []lifecycle.Sandbox
	ensureErr error
	deleteErr error
}

func (f *namespaceManagerFake) EnsureSandboxNamespace(_ context.Context, sandbox lifecycle.Sandbox) error {
	f.ensured = append(f.ensured, sandbox)
	return f.ensureErr
}
func (f *namespaceManagerFake) DeleteSandboxNamespace(_ context.Context, sandbox lifecycle.Sandbox) error {
	f.deleted = append(f.deleted, sandbox)
	return f.deleteErr
}

func testSandboxService(repository *sandboxRepositoryFake, namespaces *namespaceManagerFake) SandboxService {
	now := time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)
	return SandboxService{
		Repository: repository,
		Namespaces: namespaces,
		Now:        func() time.Time { return now },
		NewID:      func() (string, error) { return "72ce22e0-16be-4e5d-9735-a3f56395ba29", nil },
	}
}

func TestSandboxServiceCreateProvisionsAndCompletesMetadata(t *testing.T) {
	repository := newSandboxRepositoryFake()
	namespaces := &namespaceManagerFake{}
	service := testSandboxService(repository, namespaces)

	view, created, err := service.Create(context.Background(), "owner-1", "sbx-1", "", "request-1")
	if err != nil {
		t.Fatal(err)
	}
	if !created || view.Sandbox.State != "running" || view.Sandbox.Namespace != "sbx-1" {
		t.Fatalf("Create() = created:%v view:%#v", created, view)
	}
	if len(namespaces.ensured) != 1 || repository.operations["create:request-1"].State != "succeeded" {
		t.Fatalf("namespace calls=%d operation=%#v", len(namespaces.ensured), repository.operations["create:request-1"])
	}
	if len(view.Events) != 1 || view.Events[0].Type != "sandbox_created" {
		t.Fatalf("events = %#v", view.Events)
	}
}

func TestSandboxServiceCreateFailureIsRecorded(t *testing.T) {
	repository := newSandboxRepositoryFake()
	namespaces := &namespaceManagerFake{ensureErr: errors.New("Kubernetes apply failed")}
	service := testSandboxService(repository, namespaces)

	_, _, err := service.Create(context.Background(), "owner-1", "sbx-1", "", "request-1")
	if err == nil {
		t.Fatal("Create() succeeded")
	}
	if repository.sandboxes["sbx-1"].State != "failed" || repository.operations["create:request-1"].State != "failed" {
		t.Fatalf("sandbox=%#v operation=%#v", repository.sandboxes["sbx-1"], repository.operations["create:request-1"])
	}
}

func TestSandboxServiceEnforcesOwnerScope(t *testing.T) {
	repository := newSandboxRepositoryFake()
	repository.sandboxes["sbx-1"] = metadata.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1", State: "running"}
	service := testSandboxService(repository, &namespaceManagerFake{})

	if _, err := service.Inspect(context.Background(), "owner-2", "sbx-1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("Inspect() error = %v, want ErrForbidden", err)
	}
	if _, err := service.Destroy(context.Background(), "owner-2", "sbx-1", "request-1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("Destroy() error = %v, want ErrForbidden", err)
	}
}

func TestSandboxServiceDestroyDeletesAndRetainsRecord(t *testing.T) {
	repository := newSandboxRepositoryFake()
	repository.sandboxes["sbx-1"] = metadata.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "custom-sbx-1", State: "running"}
	namespaces := &namespaceManagerFake{}
	service := testSandboxService(repository, namespaces)

	view, err := service.Destroy(context.Background(), "owner-1", "sbx-1", "request-1")
	if err != nil {
		t.Fatal(err)
	}
	if view.Sandbox.State != "torn_down" || view.Sandbox.TornDownAt == nil {
		t.Fatalf("Destroy() view = %#v", view)
	}
	if len(namespaces.deleted) != 1 || namespaces.deleted[0].Namespace != "custom-sbx-1" {
		t.Fatalf("deleted = %#v", namespaces.deleted)
	}
	if _, exists := repository.sandboxes["sbx-1"]; !exists {
		t.Fatal("Destroy() removed retained metadata")
	}
}

func TestSandboxHandlerCreateContract(t *testing.T) {
	repository := newSandboxRepositoryFake()
	service := testSandboxService(repository, &namespaceManagerFake{})
	mux := http.NewServeMux()
	SandboxHandler{Service: &service, Logf: func(string, ...any) {}}.Register(mux)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/sandboxes", bytes.NewBufferString(`{"id":"sbx-1"}`))
	request.Header.Set(actorHeader, "owner-1")
	request.Header.Set("Idempotency-Key", "request-1")
	response := httptest.NewRecorder()

	mux.ServeHTTP(response, request)

	if response.Code != http.StatusCreated {
		t.Fatalf("status = %d body=%s", response.Code, response.Body.String())
	}
	if !bytes.Contains(response.Body.Bytes(), []byte(`"owner_id":"owner-1"`)) || !bytes.Contains(response.Body.Bytes(), []byte(`"resources":[]`)) {
		t.Fatalf("response = %s", response.Body.String())
	}
}

func TestSandboxHandlerRequiresActorAndIdempotency(t *testing.T) {
	repository := newSandboxRepositoryFake()
	service := testSandboxService(repository, &namespaceManagerFake{})
	mux := http.NewServeMux()
	SandboxHandler{Service: &service, Logf: func(string, ...any) {}}.Register(mux)

	missingActor := httptest.NewRecorder()
	mux.ServeHTTP(missingActor, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/sandboxes", nil))
	if missingActor.Code != http.StatusUnauthorized {
		t.Fatalf("missing actor status = %d", missingActor.Code)
	}

	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/sandboxes", bytes.NewBufferString(`{"id":"sbx-1"}`))
	request.Header.Set(actorHeader, "owner-1")
	missingKey := httptest.NewRecorder()
	mux.ServeHTTP(missingKey, request)
	if missingKey.Code != http.StatusBadRequest || !bytes.Contains(missingKey.Body.Bytes(), []byte("Idempotency-Key")) {
		t.Fatalf("missing key = %d %s", missingKey.Code, missingKey.Body.String())
	}
}

func TestSandboxServiceCreateReplaysSucceededIdempotencyKey(t *testing.T) {
	repository := newSandboxRepositoryFake()
	repository.sandboxes["sbx-1"] = metadata.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1", State: "draft"}
	repository.operations["create:request-1"] = metadata.Operation{
		ID: "op-1", SandboxID: "sbx-1", Type: "create", IdempotencyKey: "create:request-1", State: "succeeded",
	}
	namespaces := &namespaceManagerFake{}
	service := testSandboxService(repository, namespaces)

	view, created, err := service.Create(context.Background(), "owner-1", "sbx-1", "", "request-1")
	if err != nil || created {
		t.Fatalf("replay Create() = created:%v err:%v", created, err)
	}
	if view.Sandbox.ID != "sbx-1" || len(namespaces.ensured) != 0 {
		t.Fatalf("view=%#v ensures=%d", view, len(namespaces.ensured))
	}
}

func TestSandboxServiceCreateOnRunningSandboxSkipsProvision(t *testing.T) {
	repository := newSandboxRepositoryFake()
	repository.sandboxes["sbx-1"] = metadata.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1", State: "running"}
	namespaces := &namespaceManagerFake{}
	service := testSandboxService(repository, namespaces)

	view, created, err := service.Create(context.Background(), "owner-1", "sbx-1", "", "request-1")
	if err != nil || created {
		t.Fatalf("Create() on running sandbox = created:%v err:%v", created, err)
	}
	if view.Sandbox.State != "running" || len(namespaces.ensured) != 0 {
		t.Fatalf("view=%#v ensures=%d", view, len(namespaces.ensured))
	}
}

func TestSandboxServiceCreateRejectsNamespaceChange(t *testing.T) {
	repository := newSandboxRepositoryFake()
	repository.sandboxes["sbx-1"] = metadata.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1", State: "running"}
	service := testSandboxService(repository, &namespaceManagerFake{})

	_, _, err := service.Create(context.Background(), "owner-1", "sbx-1", "other-ns", "request-1")
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("Create() error = %v, want ErrConflict", err)
	}
}

func TestSandboxServiceCreateRejectsFailedIdempotencyKeyReuse(t *testing.T) {
	repository := newSandboxRepositoryFake()
	repository.sandboxes["sbx-1"] = metadata.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1", State: "failed"}
	repository.operations["create:request-1"] = metadata.Operation{
		ID: "op-1", SandboxID: "sbx-1", Type: "create", IdempotencyKey: "create:request-1", State: "failed",
	}
	service := testSandboxService(repository, &namespaceManagerFake{})

	_, _, err := service.Create(context.Background(), "owner-1", "sbx-1", "", "request-1")
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("Create() error = %v, want ErrConflict", err)
	}
}

func TestSandboxServiceCreateRejectsTornDownSandbox(t *testing.T) {
	repository := newSandboxRepositoryFake()
	repository.sandboxes["sbx-1"] = metadata.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1", State: "torn_down"}
	service := testSandboxService(repository, &namespaceManagerFake{})

	_, _, err := service.Create(context.Background(), "owner-1", "sbx-1", "", "request-1")
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("Create() error = %v, want ErrConflict", err)
	}
}

func TestSandboxServiceCreateRejectsInvalidRequest(t *testing.T) {
	service := testSandboxService(newSandboxRepositoryFake(), &namespaceManagerFake{})

	_, _, err := service.Create(context.Background(), "owner-1", "INVALID", "", "request-1")
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid sandbox ID error = %v, want ErrInvalid", err)
	}
	_, _, err = service.Create(context.Background(), "owner-1", "sbx-1", "INVALID", "request-1")
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid namespace error = %v, want ErrInvalid", err)
	}
	_, _, err = service.Create(context.Background(), "owner-1", "sbx-1", "", "")
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing idempotency key error = %v, want ErrInvalid", err)
	}
}

func TestSandboxServiceDestroyReplaysSucceededIdempotencyKey(t *testing.T) {
	repository := newSandboxRepositoryFake()
	repository.sandboxes["sbx-1"] = metadata.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1", State: "tearing_down"}
	repository.operations["destroy:request-1"] = metadata.Operation{
		ID: "op-1", SandboxID: "sbx-1", Type: "destroy", IdempotencyKey: "destroy:request-1", State: "succeeded",
	}
	namespaces := &namespaceManagerFake{}
	service := testSandboxService(repository, namespaces)

	view, err := service.Destroy(context.Background(), "owner-1", "sbx-1", "request-1")
	if err != nil || view.Sandbox.State != "tearing_down" {
		t.Fatalf("replay Destroy() = %#v err:%v", view, err)
	}
	if len(namespaces.deleted) != 0 {
		t.Fatalf("replay should not delete namespace again, got %d deletes", len(namespaces.deleted))
	}
}

func TestSandboxServiceDestroyOnTornDownSandboxIsIdempotent(t *testing.T) {
	repository := newSandboxRepositoryFake()
	now := time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)
	repository.sandboxes["sbx-1"] = metadata.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1", State: "torn_down", TornDownAt: &now}
	namespaces := &namespaceManagerFake{}
	service := testSandboxService(repository, namespaces)

	view, err := service.Destroy(context.Background(), "owner-1", "sbx-1", "request-1")
	if err != nil || view.Sandbox.State != "torn_down" {
		t.Fatalf("Destroy() on torn_down sandbox = %#v err:%v", view, err)
	}
	if len(namespaces.deleted) != 0 {
		t.Fatalf("Destroy() on torn_down sandbox should not delete namespace")
	}
}

func TestSandboxServiceDestroyRejectsFailedIdempotencyKeyReuse(t *testing.T) {
	repository := newSandboxRepositoryFake()
	repository.sandboxes["sbx-1"] = metadata.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1", State: "running"}
	repository.operations["destroy:request-1"] = metadata.Operation{
		ID: "op-1", SandboxID: "sbx-1", Type: "destroy", IdempotencyKey: "destroy:request-1", State: "failed",
	}
	service := testSandboxService(repository, &namespaceManagerFake{})

	_, err := service.Destroy(context.Background(), "owner-1", "sbx-1", "request-1")
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("Destroy() error = %v, want ErrConflict", err)
	}
}

func TestSandboxHandlerUnavailableDependenciesReturn503(t *testing.T) {
	mux := http.NewServeMux()
	SandboxHandler{}.Register(mux)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/sandboxes", bytes.NewBufferString(`{"id":"sbx-1"}`))
	request.Header.Set(actorHeader, "owner-1")
	request.Header.Set("Idempotency-Key", "request-1")
	response := httptest.NewRecorder()

	mux.ServeHTTP(response, request)

	if response.Code != http.StatusServiceUnavailable || !bytes.Contains(response.Body.Bytes(), []byte("controller_unavailable")) {
		t.Fatalf("unavailable response = %d %s", response.Code, response.Body.String())
	}
}
