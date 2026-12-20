package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sandtrap/platform/internal/catalog"
	"github.com/sandtrap/platform/internal/lifecycle"
	"github.com/sandtrap/platform/internal/metadata"
)

// CatalogLookup resolves finite resource kinds for admission.
type CatalogLookup interface {
	Entry(kind string) (catalog.Entry, error)
}

// WorkloadProvisioner applies an admitted catalog workload into a sandbox
// namespace that already has the platform isolation contract.
type WorkloadProvisioner interface {
	EnsureCatalogWorkload(ctx context.Context, sandbox lifecycle.Sandbox, entry catalog.Entry, imageRef string) error
}

// ProvisionResource admits and deploys one catalog resource into an owned
// running sandbox. Teardown is namespace deletion (sandbox destroy / idle expiry).
func (s SandboxService) ProvisionResource(ctx context.Context, actorID, sandboxID, kind, idempotencyKey string) (SandboxView, bool, error) {
	if s.Catalog == nil || s.Workloads == nil {
		return SandboxView{}, false, fmt.Errorf("%w: catalog workload provisioning is unavailable", ErrInvalid)
	}
	actorID = strings.TrimSpace(actorID)
	sandboxID = strings.TrimSpace(sandboxID)
	kind = strings.TrimSpace(kind)
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if actorID == "" || sandboxID == "" || kind == "" || idempotencyKey == "" {
		return SandboxView{}, false, fmt.Errorf("%w: actor, sandbox, kind, and idempotency key are required", ErrInvalid)
	}

	sandbox, err := s.Repository.Sandbox(ctx, sandboxID)
	if err != nil {
		return SandboxView{}, false, err
	}
	if sandbox.OwnerID != actorID {
		return SandboxView{}, false, ErrForbidden
	}
	if sandbox.State != "running" && sandbox.State != "idle" {
		return SandboxView{}, false, fmt.Errorf("%w: sandbox must be running to provision resources (state %s)", ErrConflict, sandbox.State)
	}

	existing, err := s.Repository.ResourcesBySandbox(ctx, sandboxID)
	if err != nil {
		return SandboxView{}, false, err
	}
	for _, resource := range existing {
		if resource.Kind == kind && resource.DeletedAt == nil && (resource.State == "running" || resource.State == "ready") {
			view, err := s.Inspect(ctx, actorID, sandboxID)
			return view, false, err
		}
	}

	entry, err := s.Catalog.Entry(kind)
	if err != nil {
		return SandboxView{}, false, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	imageRef, err := entry.AdmittedImageRef()
	if err != nil {
		return SandboxView{}, false, fmt.Errorf("%w: %v", ErrInvalid, err)
	}

	operationKey := "resource:" + kind + ":" + idempotencyKey
	operationID, err := s.newID()
	if err != nil {
		return SandboxView{}, false, err
	}
	claimed, err := s.Repository.CreateOperation(ctx, metadata.Operation{
		ID:             operationID,
		SandboxID:      sandboxID,
		Type:           "provision_resource",
		IdempotencyKey: operationKey,
		State:          "running",
	})
	if err != nil {
		return SandboxView{}, false, err
	}
	if !claimed {
		view, err := s.Inspect(ctx, actorID, sandboxID)
		return view, false, err
	}

	domainSandbox := lifecycle.Sandbox{
		ID:        sandbox.ID,
		OwnerID:   sandbox.OwnerID,
		Namespace: sandbox.Namespace,
		State:     lifecycle.State(sandbox.State),
	}
	if err := s.Workloads.EnsureCatalogWorkload(ctx, domainSandbox, entry, imageRef); err != nil {
		_ = s.Repository.FailOperation(ctx, sandboxID, operationKey, "resource_provision_failed", actorID, safeDiagnostic(err), s.now())
		return SandboxView{}, false, fmt.Errorf("provision catalog workload: %w", err)
	}

	resourceID, err := s.newID()
	if err != nil {
		return SandboxView{}, false, err
	}
	spec, _ := json.Marshal(map[string]any{
		"kind":      entry.Kind,
		"version":   entry.Version,
		"image":     imageRef,
		"limits":    entry.Limits,
		"telemetry": entry.Telemetry,
	})
	status, _ := json.Marshal(map[string]any{"deployment": "sandtrap-http-fixture", "service": "sandtrap-http-fixture"})
	if err := s.Repository.CreateResource(ctx, metadata.Resource{
		ID:        resourceID,
		SandboxID: sandboxID,
		Kind:      entry.Kind,
		State:     "running",
		Spec:      spec,
		Status:    status,
	}); err != nil {
		_ = s.Repository.FailOperation(ctx, sandboxID, operationKey, "resource_provision_failed", actorID, safeDiagnostic(err), s.now())
		return SandboxView{}, false, err
	}

	// Preserve sandbox lifecycle state; resource provision is not a sandbox state transition.
	if err := s.Repository.CompleteLifecycleOperation(ctx, sandboxID, operationKey, sandbox.State, "resource_provisioned", actorID, s.now()); err != nil {
		return SandboxView{}, false, err
	}
	view, err := s.Inspect(ctx, actorID, sandboxID)
	return view, true, err
}
