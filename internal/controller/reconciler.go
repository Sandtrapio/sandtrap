package controller

import (
	"context"
	"time"

	"github.com/sandtrap/platform/internal/lifecycle"
)

// Repository is the transactional boundary around PostgreSQL lifecycle state.
// Implementations must claim an idempotency key before mutating Kubernetes.
type Repository interface {
	ExpiredSandboxes(context.Context, time.Time) ([]lifecycle.Sandbox, error)
	ClaimExpiry(context.Context, string) (bool, error)
	MarkTornDown(context.Context, string, time.Time) error
}

// NamespaceDeleter is the Kubernetes boundary. Namespace deletion is idempotent.
type NamespaceDeleter interface {
	DeleteSandboxNamespace(context.Context, lifecycle.Sandbox) error
}

// NamespaceProvisioner creates or repairs the Kubernetes isolation boundary
// for a sandbox. Implementations must be safe to retry.
type NamespaceProvisioner interface {
	EnsureSandboxNamespace(context.Context, lifecycle.Sandbox) error
}

type NamespaceManager interface {
	NamespaceProvisioner
	NamespaceDeleter
}

type Reconciler struct {
	Repository Repository
	Namespaces NamespaceDeleter
	Now        func() time.Time
}

func (r Reconciler) ExpireIdle(ctx context.Context) error {
	now := r.Now().UTC()
	sandboxes, err := r.Repository.ExpiredSandboxes(ctx, now)
	if err != nil {
		return err
	}
	for _, sandbox := range sandboxes {
		claimed, err := r.Repository.ClaimExpiry(ctx, sandbox.ID)
		if err != nil || !claimed {
			if err != nil {
				return err
			}
			continue
		}
		if err := r.Namespaces.DeleteSandboxNamespace(ctx, sandbox); err != nil {
			return err
		}
		if err := r.Repository.MarkTornDown(ctx, sandbox.ID, now); err != nil {
			return err
		}
	}
	return nil
}
