package lifecycle

import (
	"testing"
	"time"
)

func TestReconcileMarksSandboxIdleAtTimeout(t *testing.T) {
	now := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	sandbox := New("sbx-1", "alex", now)
	if sandbox.Namespace != "sbx-1" {
		t.Fatalf("namespace = %q, want sandbox ID", sandbox.Namespace)
	}
	if got := sandbox.Reconcile(now.Add(IdleTimeout)); got != Idle {
		t.Fatalf("state = %s, want %s", got, Idle)
	}
}

func TestDestroyedSandboxStaysTornDown(t *testing.T) {
	now := time.Now().UTC()
	sandbox := New("sbx-1", "alex", now).Destroy()
	if got := sandbox.Reconcile(now); got != TornDown {
		t.Fatalf("state = %s, want %s", got, TornDown)
	}
}
