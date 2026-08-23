package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sandtrap/platform/internal/lifecycle"
)

func TestExpirySchedulerRunsImmediatelyAndOnInterval(t *testing.T) {
	repo := &repositoryFake{sandboxes: []lifecycle.Sandbox{{ID: "sbx-1"}}}
	namespaces := &namespacesFake{}
	scheduler := ExpiryScheduler{
		Reconciler: Reconciler{
			Repository: repo,
			Namespaces: namespaces,
			Now:        func() time.Time { return time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC) },
		},
		Interval: 20 * time.Millisecond,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Millisecond)
	defer cancel()
	scheduler.Run(ctx)
	if repo.claimed < 2 || namespaces.deleted < 2 || repo.tornDown < 2 {
		t.Fatalf("expected multiple ticks, got claimed=%d deleted=%d tornDown=%d", repo.claimed, namespaces.deleted, repo.tornDown)
	}
}

func TestExpirySchedulerLogsReconcileFailures(t *testing.T) {
	var saw string
	scheduler := ExpiryScheduler{
		Reconciler: Reconciler{
			Repository: &failingExpiryRepository{},
			Namespaces: &namespacesFake{},
			Now:        time.Now,
		},
		Logf: func(format string, values ...any) {
			saw = format
			_ = values
		},
	}
	scheduler.tick(context.Background())
	if !strings.Contains(saw, "expiry reconcile failed") {
		t.Fatalf("log = %q", saw)
	}
}

func TestExpirySchedulerStopsOnCancel(t *testing.T) {
	repo := &repositoryFake{}
	scheduler := ExpiryScheduler{
		Reconciler: Reconciler{Repository: repo, Namespaces: &namespacesFake{}, Now: time.Now},
		Interval:   time.Hour,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		scheduler.Run(ctx)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("scheduler did not stop")
	}
}

type failingExpiryRepository struct{}

func (f *failingExpiryRepository) ExpiredSandboxes(context.Context, time.Time) ([]lifecycle.Sandbox, error) {
	return nil, context.DeadlineExceeded
}
func (f *failingExpiryRepository) ClaimExpiry(context.Context, string) (bool, error) {
	return false, nil
}
func (f *failingExpiryRepository) MarkTornDown(context.Context, string, time.Time) error {
	return nil
}
