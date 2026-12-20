package controller

import (
	"context"
	"testing"
	"time"

	"github.com/sandtrap/platform/internal/lifecycle"
)

type repositoryFake struct {
	sandboxes []lifecycle.Sandbox
	claimed   int
	tornDown  int
}

func (f *repositoryFake) ExpiredSandboxes(context.Context, time.Time) ([]lifecycle.Sandbox, error) {
	return f.sandboxes, nil
}
func (f *repositoryFake) ClaimExpiry(context.Context, string) (bool, error) {
	f.claimed++
	return true, nil
}
func (f *repositoryFake) MarkTornDown(context.Context, string, time.Time) error {
	f.tornDown++
	return nil
}

type namespacesFake struct{ deleted int }

func (f *namespacesFake) DeleteSandboxNamespace(context.Context, lifecycle.Sandbox) error {
	f.deleted++
	return nil
}

func TestExpireIdleClaimsBeforeDeleting(t *testing.T) {
	now := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	repo := &repositoryFake{sandboxes: []lifecycle.Sandbox{{ID: "sbx-1"}}}
	namespaces := &namespacesFake{}
	reconciler := Reconciler{Repository: repo, Namespaces: namespaces, Now: func() time.Time { return now }}
	if err := reconciler.ExpireIdle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if repo.claimed != 1 || namespaces.deleted != 1 || repo.tornDown != 1 {
		t.Fatalf("got claimed=%d deleted=%d tornDown=%d", repo.claimed, namespaces.deleted, repo.tornDown)
	}
}

func TestExpireIdleSkipsUnclaimedSandboxes(t *testing.T) {
	repo := &skipClaimRepository{sandboxes: []lifecycle.Sandbox{{ID: "sbx-1"}, {ID: "sbx-2"}}}
	namespaces := &namespacesFake{}
	reconciler := Reconciler{
		Repository: repo,
		Namespaces: namespaces,
		Now:        func() time.Time { return time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC) },
	}
	if err := reconciler.ExpireIdle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if namespaces.deleted != 1 || repo.tornDown != 1 {
		t.Fatalf("expected one claimed expiry, got deleted=%d tornDown=%d", namespaces.deleted, repo.tornDown)
	}
}

type skipClaimRepository struct {
	sandboxes []lifecycle.Sandbox
	attempts  int
	tornDown  int
}

func (f *skipClaimRepository) ExpiredSandboxes(context.Context, time.Time) ([]lifecycle.Sandbox, error) {
	return f.sandboxes, nil
}
func (f *skipClaimRepository) ClaimExpiry(_ context.Context, id string) (bool, error) {
	f.attempts++
	return id == "sbx-2", nil
}
func (f *skipClaimRepository) MarkTornDown(context.Context, string, time.Time) error {
	f.tornDown++
	return nil
}
