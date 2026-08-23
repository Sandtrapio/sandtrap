package metadata

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sandtrap/platform/internal/migration"
)

func TestStorePostgresIntegration(t *testing.T) {
	connectionString := os.Getenv("SANDTRAP_TEST_POSTGRES")
	if connectionString == "" {
		t.Skip("SANDTRAP_TEST_POSTGRES is not set")
	}
	ctx := context.Background()
	connectionConfig, err := pgx.ParseConfig(connectionString)
	if err != nil {
		t.Fatal(err)
	}
	migrationDirectory := filepath.Join("..", "..", "migrations")
	if err := migration.Run(ctx, connectionConfig.Copy(), migration.Config{Directory: migrationDirectory, LockTimeout: time.Second}); err != nil {
		t.Fatal(err)
	}

	pool, err := pgxpool.New(ctx, connectionString)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	conn, err := pgx.Connect(ctx, connectionString)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `
DELETE FROM lifecycle_events;
DELETE FROM lifecycle_operations;
DELETE FROM telemetry_references;
DELETE FROM resource_instances;
DELETE FROM sandboxes;
DELETE FROM actors;`); err != nil {
		t.Fatal(err)
	}

	store := NewStore(pool)
	now := time.Date(2026, 8, 22, 4, 0, 0, 0, time.UTC)
	actorID := "integration-owner"
	if err := store.UpsertActor(ctx, Actor{ID: actorID, Type: "human"}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateSandbox(ctx, Sandbox{
		ID: "sbx-integration", OwnerID: actorID, Namespace: "sbx-integration", State: "draft",
		LastActivity: now, ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	operationID := "11111111-1111-4111-8111-111111111111"
	created, err := store.CreateOperation(ctx, Operation{
		ID: operationID, SandboxID: "sbx-integration", Type: "create",
		IdempotencyKey: "create:integration-1", State: "running",
	})
	if err != nil || !created {
		t.Fatalf("CreateOperation() = (%v, %v)", created, err)
	}
	created, err = store.CreateOperation(ctx, Operation{
		ID: "22222222-2222-4222-8222-222222222222", SandboxID: "sbx-integration", Type: "create",
		IdempotencyKey: "create:integration-1", State: "running",
	})
	if err != nil || created {
		t.Fatalf("duplicate CreateOperation() = (%v, %v)", created, err)
	}

	if err := store.CompleteLifecycleOperation(ctx, "sbx-integration", "create:integration-1", "running", "sandbox_created", actorID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendEvent(ctx, Event{SandboxID: "sbx-integration", Type: "manual_note", ActorID: &actorID, Details: json.RawMessage(`{"note":"integration"}`)}); err != nil {
		t.Fatal(err)
	}
	retention := now.Add(24 * time.Hour)
	if _, err := store.AddTelemetryReference(ctx, TelemetryReference{
		SandboxID: "sbx-integration", SignalType: "logs", BackendName: "loki",
		RetentionUntil: retention, CorrelationAttributes: json.RawMessage(`{"sandbox_id":"sbx-integration"}`),
	}); err != nil {
		t.Fatal(err)
	}

	sandbox, err := store.Sandbox(ctx, "sbx-integration")
	if err != nil || sandbox.State != "running" {
		t.Fatalf("Sandbox() = %#v err=%v", sandbox, err)
	}
	events, err := store.EventsBySandbox(ctx, "sbx-integration")
	if err != nil || len(events) < 2 {
		t.Fatalf("EventsBySandbox() = %#v err=%v", events, err)
	}
	references, err := store.TelemetryReferencesBySandbox(ctx, "sbx-integration")
	if err != nil || len(references) != 1 || references[0].BackendName != "loki" {
		t.Fatalf("TelemetryReferencesBySandbox() = %#v err=%v", references, err)
	}
	operation, err := store.OperationByIdempotencyKey(ctx, "create:integration-1")
	if err != nil || operation.State != "succeeded" {
		t.Fatalf("OperationByIdempotencyKey() = %#v err=%v", operation, err)
	}

	claimed, err := store.ClaimDestroy(ctx, "sbx-integration", actorID, "33333333-3333-4333-8333-333333333333", "destroy:integration-1")
	if err != nil || !claimed {
		t.Fatalf("ClaimDestroy() = (%v, %v)", claimed, err)
	}
	if err := store.CompleteLifecycleOperation(ctx, "sbx-integration", "destroy:integration-1", "torn_down", "sandbox_destroyed", actorID, now); err != nil {
		t.Fatal(err)
	}
	sandbox, err = store.Sandbox(ctx, "sbx-integration")
	if err != nil || sandbox.State != "torn_down" || sandbox.TornDownAt == nil {
		t.Fatalf("destroyed sandbox = %#v err=%v", sandbox, err)
	}
}
