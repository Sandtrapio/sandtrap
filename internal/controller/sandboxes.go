package controller

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/sandtrap/platform/internal/lifecycle"
	"github.com/sandtrap/platform/internal/metadata"
)

var (
	ErrInvalid   = errors.New("invalid sandbox request")
	ErrForbidden = errors.New("sandbox access is forbidden")
	ErrConflict  = errors.New("sandbox lifecycle conflict")
)

var sandboxNamePattern = regexp.MustCompile(`^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$`)

type SandboxRepository interface {
	UpsertActor(context.Context, metadata.Actor) error
	CreateSandbox(context.Context, metadata.Sandbox) error
	Sandbox(context.Context, string) (metadata.Sandbox, error)
	SandboxesByOwner(context.Context, string) ([]metadata.Sandbox, error)
	CreateResource(context.Context, metadata.Resource) error
	ResourcesBySandbox(context.Context, string) ([]metadata.Resource, error)
	EventsBySandbox(context.Context, string) ([]metadata.Event, error)
	TelemetryReferencesBySandbox(context.Context, string) ([]metadata.TelemetryReference, error)
	CreateOperation(context.Context, metadata.Operation) (bool, error)
	OperationByIdempotencyKey(context.Context, string) (metadata.Operation, error)
	ClaimDestroy(context.Context, string, string, string, string) (bool, error)
	CompleteLifecycleOperation(context.Context, string, string, string, string, string, time.Time) error
	FailLifecycleOperation(context.Context, string, string, string, string, string, time.Time) error
	FailOperation(context.Context, string, string, string, string, string, time.Time) error
}

type SandboxView struct {
	Sandbox             metadata.Sandbox              `json:"sandbox"`
	Resources           []metadata.Resource           `json:"resources"`
	Events              []metadata.Event              `json:"events"`
	TelemetryReferences []metadata.TelemetryReference `json:"telemetry_references"`
}

type SandboxService struct {
	Repository SandboxRepository
	Namespaces NamespaceManager
	Workloads  WorkloadProvisioner
	Catalog    CatalogLookup
	Logs       LogQuerier
	Traces     TraceQuerier
	Metrics    MetricsQuerier
	Now        func() time.Time
	NewID      func() (string, error)
}

func (s SandboxService) Create(ctx context.Context, actorID, sandboxID, namespace, idempotencyKey string) (SandboxView, bool, error) {
	if err := validateRequest(actorID, sandboxID, namespace, idempotencyKey); err != nil {
		return SandboxView{}, false, err
	}
	if namespace == "" {
		namespace = sandboxID
	}
	now := s.now()

	existing, err := s.Repository.Sandbox(ctx, sandboxID)
	sandboxExists := err == nil
	if err != nil && !errors.Is(err, metadata.ErrNotFound) {
		return SandboxView{}, false, err
	}
	if sandboxExists {
		if existing.OwnerID != actorID {
			return SandboxView{}, false, ErrForbidden
		}
		if existing.Namespace != namespace {
			return SandboxView{}, false, fmt.Errorf("%w: sandbox namespace cannot be changed", ErrConflict)
		}
		switch existing.State {
		case "running", "idle":
			view, err := s.Inspect(ctx, actorID, sandboxID)
			return view, false, err
		case "torn_down", "tearing_down":
			return SandboxView{}, false, fmt.Errorf("%w: sandbox cannot be recreated in state %s", ErrConflict, existing.State)
		}
	}

	if err := s.Repository.UpsertActor(ctx, metadata.Actor{ID: actorID, Type: "human"}); err != nil {
		return SandboxView{}, false, err
	}
	if !sandboxExists {
		existing = metadata.Sandbox{
			ID:           sandboxID,
			OwnerID:      actorID,
			Namespace:    namespace,
			State:        "draft",
			LastActivity: now,
			ExpiresAt:    now.Add(lifecycle.IdleTimeout),
		}
		if err := s.Repository.CreateSandbox(ctx, existing); err != nil {
			return SandboxView{}, false, err
		}
	}

	operationKey := "create:" + idempotencyKey
	operationID, err := s.newID()
	if err != nil {
		return SandboxView{}, false, err
	}
	claimed, err := s.Repository.CreateOperation(ctx, metadata.Operation{ID: operationID, SandboxID: sandboxID, Type: "create", IdempotencyKey: operationKey, State: "running"})
	if err != nil {
		return SandboxView{}, false, err
	}
	if !claimed {
		operation, err := s.Repository.OperationByIdempotencyKey(ctx, operationKey)
		if err != nil {
			return SandboxView{}, false, err
		}
		if operation.SandboxID != sandboxID || operation.Type != "create" {
			return SandboxView{}, false, ErrConflict
		}
		switch operation.State {
		case "succeeded":
			view, err := s.Inspect(ctx, actorID, sandboxID)
			return view, false, err
		case "failed":
			return SandboxView{}, false, fmt.Errorf("%w: failed idempotency key cannot be reused", ErrConflict)
		}
	}

	domain := lifecycle.Sandbox{ID: sandboxID, OwnerID: actorID, Namespace: namespace, State: lifecycle.Draft, LastActivity: existing.LastActivity, ExpiresAt: existing.ExpiresAt}
	if err := s.Namespaces.EnsureSandboxNamespace(ctx, domain); err != nil {
		failure := s.Repository.FailLifecycleOperation(ctx, sandboxID, operationKey, "sandbox_create_failed", actorID, safeDiagnostic(err), s.now())
		return SandboxView{}, false, errors.Join(fmt.Errorf("provision sandbox namespace: %w", err), failure)
	}
	if err := s.Repository.CompleteLifecycleOperation(ctx, sandboxID, operationKey, "running", "sandbox_created", actorID, s.now()); err != nil {
		return SandboxView{}, false, err
	}
	view, err := s.Inspect(ctx, actorID, sandboxID)
	return view, true, err
}

func (s SandboxService) Inspect(ctx context.Context, actorID, sandboxID string) (SandboxView, error) {
	if err := validateActorAndSandbox(actorID, sandboxID); err != nil {
		return SandboxView{}, err
	}
	sandbox, err := s.Repository.Sandbox(ctx, sandboxID)
	if err != nil {
		return SandboxView{}, err
	}
	if sandbox.OwnerID != actorID {
		return SandboxView{}, ErrForbidden
	}
	resources, err := s.Repository.ResourcesBySandbox(ctx, sandboxID)
	if err != nil {
		return SandboxView{}, err
	}
	events, err := s.Repository.EventsBySandbox(ctx, sandboxID)
	if err != nil {
		return SandboxView{}, err
	}
	references, err := s.Repository.TelemetryReferencesBySandbox(ctx, sandboxID)
	if err != nil {
		return SandboxView{}, err
	}
	return SandboxView{
		Sandbox:             sandbox,
		Resources:           nonNil(resources),
		Events:              nonNil(events),
		TelemetryReferences: nonNil(references),
	}, nil
}

func (s SandboxService) List(ctx context.Context, actorID string) ([]metadata.Sandbox, error) {
	if err := validateActor(actorID); err != nil {
		return nil, err
	}
	sandboxes, err := s.Repository.SandboxesByOwner(ctx, actorID)
	if err != nil {
		return nil, err
	}
	return nonNil(sandboxes), nil
}

func (s SandboxService) Destroy(ctx context.Context, actorID, sandboxID, idempotencyKey string) (SandboxView, error) {
	if err := validateRequest(actorID, sandboxID, sandboxID, idempotencyKey); err != nil {
		return SandboxView{}, err
	}
	sandbox, err := s.Repository.Sandbox(ctx, sandboxID)
	if err != nil {
		return SandboxView{}, err
	}
	if sandbox.OwnerID != actorID {
		return SandboxView{}, ErrForbidden
	}
	if sandbox.State == "torn_down" {
		return s.Inspect(ctx, actorID, sandboxID)
	}

	operationKey := "destroy:" + idempotencyKey
	operationID, err := s.newID()
	if err != nil {
		return SandboxView{}, err
	}
	claimed, err := s.Repository.ClaimDestroy(ctx, sandboxID, actorID, operationID, operationKey)
	if err != nil {
		return SandboxView{}, err
	}
	if !claimed {
		operation, err := s.Repository.OperationByIdempotencyKey(ctx, operationKey)
		if err != nil {
			return SandboxView{}, ErrConflict
		}
		if operation.SandboxID != sandboxID || operation.Type != "destroy" {
			return SandboxView{}, ErrConflict
		}
		switch operation.State {
		case "succeeded":
			return s.Inspect(ctx, actorID, sandboxID)
		case "failed":
			return SandboxView{}, fmt.Errorf("%w: failed idempotency key cannot be reused", ErrConflict)
		}
	}

	domain := lifecycle.Sandbox{ID: sandbox.ID, OwnerID: sandbox.OwnerID, Namespace: sandbox.Namespace, State: lifecycle.State(sandbox.State), LastActivity: sandbox.LastActivity, ExpiresAt: sandbox.ExpiresAt}
	if err := s.Namespaces.DeleteSandboxNamespace(ctx, domain); err != nil {
		failure := s.Repository.FailLifecycleOperation(ctx, sandboxID, operationKey, "sandbox_destroy_failed", actorID, safeDiagnostic(err), s.now())
		return SandboxView{}, errors.Join(fmt.Errorf("delete sandbox namespace: %w", err), failure)
	}
	if err := s.Repository.CompleteLifecycleOperation(ctx, sandboxID, operationKey, "torn_down", "sandbox_destroyed", actorID, s.now()); err != nil {
		return SandboxView{}, err
	}
	return s.Inspect(ctx, actorID, sandboxID)
}

func (s SandboxService) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s SandboxService) newID() (string, error) {
	if s.NewID != nil {
		return s.NewID()
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate lifecycle operation ID: %w", err)
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	encoded := make([]byte, 36)
	hex.Encode(encoded[0:8], raw[0:4])
	encoded[8] = '-'
	hex.Encode(encoded[9:13], raw[4:6])
	encoded[13] = '-'
	hex.Encode(encoded[14:18], raw[6:8])
	encoded[18] = '-'
	hex.Encode(encoded[19:23], raw[8:10])
	encoded[23] = '-'
	hex.Encode(encoded[24:36], raw[10:16])
	return string(encoded), nil
}

func validateRequest(actorID, sandboxID, namespace, idempotencyKey string) error {
	if err := validateActorAndSandbox(actorID, sandboxID); err != nil {
		return err
	}
	if namespace != "" && (len(namespace) > 63 || !sandboxNamePattern.MatchString(namespace)) {
		return fmt.Errorf("%w: namespace must be a DNS label", ErrInvalid)
	}
	if len(idempotencyKey) == 0 || len(idempotencyKey) > 128 || strings.IndexFunc(idempotencyKey, func(r rune) bool { return r < 0x21 || r > 0x7e }) >= 0 {
		return fmt.Errorf("%w: Idempotency-Key must contain 1-128 visible ASCII characters", ErrInvalid)
	}
	return nil
}

func validateActorAndSandbox(actorID, sandboxID string) error {
	if err := validateActor(actorID); err != nil {
		return err
	}
	if len(sandboxID) > 63 || !sandboxNamePattern.MatchString(sandboxID) {
		return fmt.Errorf("%w: sandbox ID must be a DNS label", ErrInvalid)
	}
	return nil
}

func validateActor(actorID string) error {
	if len(actorID) == 0 || len(actorID) > 128 || strings.IndexFunc(actorID, func(r rune) bool { return r < 0x20 || r > 0x7e }) >= 0 {
		return fmt.Errorf("%w: actor ID must contain 1-128 printable characters", ErrInvalid)
	}
	return nil
}

func safeDiagnostic(err error) string {
	message := strings.Join(strings.Fields(err.Error()), " ")
	if len(message) > 512 {
		message = message[:512]
	}
	return message
}

func nonNil[T any](values []T) []T {
	if values == nil {
		return []T{}
	}
	return values
}
