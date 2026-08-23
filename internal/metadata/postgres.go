package metadata

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sandtrap/platform/internal/lifecycle"
)

type row interface {
	Scan(...any) error
}

type rows interface {
	Close()
	Err() error
	Next() bool
	Scan(...any) error
}

type database interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (rows, error)
	QueryRow(context.Context, string, ...any) row
}

type poolDatabase struct {
	pool *pgxpool.Pool
}

func (p poolDatabase) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return p.pool.Exec(ctx, sql, args...)
}

func (p poolDatabase) Query(ctx context.Context, sql string, args ...any) (rows, error) {
	return p.pool.Query(ctx, sql, args...)
}

func (p poolDatabase) QueryRow(ctx context.Context, sql string, args ...any) row {
	return p.pool.QueryRow(ctx, sql, args...)
}

// Store persists platform metadata through the controller's least-privilege
// PostgreSQL connection. Callers retain ownership of the supplied pool.
type Store struct {
	db database
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{db: poolDatabase{pool: pool}}
}

func newStore(db database) *Store {
	return &Store{db: db}
}

func (s *Store) UpsertActor(ctx context.Context, actor Actor) error {
	_, err := s.db.Exec(ctx, `
INSERT INTO actors (id, actor_type)
VALUES ($1, $2)
ON CONFLICT (id) DO UPDATE SET actor_type = EXCLUDED.actor_type`, actor.ID, actor.Type)
	return err
}

func (s *Store) CreateSandbox(ctx context.Context, sandbox Sandbox) error {
	_, err := s.db.Exec(ctx, `
INSERT INTO sandboxes (id, owner_id, namespace, lifecycle_state, last_activity_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6)`, sandbox.ID, sandbox.OwnerID, sandbox.Namespace, sandbox.State, sandbox.LastActivity, sandbox.ExpiresAt)
	return err
}

func (s *Store) Sandbox(ctx context.Context, id string) (Sandbox, error) {
	var sandbox Sandbox
	err := s.db.QueryRow(ctx, `
SELECT id, owner_id, namespace, lifecycle_state, last_activity_at, expires_at, created_at, torn_down_at
FROM sandboxes
WHERE id = $1`, id).Scan(&sandbox.ID, &sandbox.OwnerID, &sandbox.Namespace, &sandbox.State, &sandbox.LastActivity, &sandbox.ExpiresAt, &sandbox.CreatedAt, &sandbox.TornDownAt)
	return sandbox, recordError(err)
}

func (s *Store) SandboxesByOwner(ctx context.Context, ownerID string) ([]Sandbox, error) {
	result, err := s.db.Query(ctx, `
SELECT id, owner_id, namespace, lifecycle_state, last_activity_at, expires_at, created_at, torn_down_at
FROM sandboxes
WHERE owner_id = $1
ORDER BY created_at, id`, ownerID)
	if err != nil {
		return nil, err
	}
	defer result.Close()

	var sandboxes []Sandbox
	for result.Next() {
		var sandbox Sandbox
		if err := result.Scan(&sandbox.ID, &sandbox.OwnerID, &sandbox.Namespace, &sandbox.State, &sandbox.LastActivity, &sandbox.ExpiresAt, &sandbox.CreatedAt, &sandbox.TornDownAt); err != nil {
			return nil, err
		}
		sandboxes = append(sandboxes, sandbox)
	}
	return sandboxes, result.Err()
}

func (s *Store) CreateResource(ctx context.Context, resource Resource) error {
	_, err := s.db.Exec(ctx, `
INSERT INTO resource_instances (id, sandbox_id, resource_kind, lifecycle_state, spec, status)
VALUES ($1, $2, $3, $4, $5, $6)`, resource.ID, resource.SandboxID, resource.Kind, resource.State, jsonValue(resource.Spec), jsonValue(resource.Status))
	return err
}

func (s *Store) ResourcesBySandbox(ctx context.Context, sandboxID string) ([]Resource, error) {
	result, err := s.db.Query(ctx, `
SELECT id, sandbox_id, resource_kind, lifecycle_state, spec, status, created_at, deleted_at
FROM resource_instances
WHERE sandbox_id = $1
ORDER BY created_at, id`, sandboxID)
	if err != nil {
		return nil, err
	}
	defer result.Close()

	var resources []Resource
	for result.Next() {
		var resource Resource
		if err := result.Scan(&resource.ID, &resource.SandboxID, &resource.Kind, &resource.State, &resource.Spec, &resource.Status, &resource.CreatedAt, &resource.DeletedAt); err != nil {
			return nil, err
		}
		resources = append(resources, resource)
	}
	return resources, result.Err()
}

// CreateOperation returns false when its idempotency key already exists.
func (s *Store) CreateOperation(ctx context.Context, operation Operation) (bool, error) {
	tag, err := s.db.Exec(ctx, `
INSERT INTO lifecycle_operations (id, sandbox_id, operation_type, idempotency_key, state)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (idempotency_key) DO NOTHING`, operation.ID, operation.SandboxID, operation.Type, operation.IdempotencyKey, operation.State)
	return tag.RowsAffected() == 1, err
}

// ClaimDestroy atomically claims a destroy operation and moves an eligible,
// owner-matched sandbox to tearing_down. It returns false if no claim was made.
func (s *Store) ClaimDestroy(ctx context.Context, sandboxID, ownerID, operationID, idempotencyKey string) (bool, error) {
	var claimed bool
	err := s.db.QueryRow(ctx, `
WITH claimed AS (
    INSERT INTO lifecycle_operations (id, sandbox_id, operation_type, idempotency_key, state)
    SELECT $3, id, 'destroy', $4, 'running'
    FROM sandboxes
    WHERE id = $1 AND owner_id = $2 AND lifecycle_state IN ('running', 'idle', 'failed')
    ON CONFLICT (idempotency_key) DO NOTHING
    RETURNING sandbox_id
)
UPDATE sandboxes
SET lifecycle_state = 'tearing_down'
WHERE id = $1 AND EXISTS (SELECT 1 FROM claimed)
RETURNING true`, sandboxID, ownerID, operationID, idempotencyKey).Scan(&claimed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return claimed, err
}

func (s *Store) OperationByIdempotencyKey(ctx context.Context, key string) (Operation, error) {
	var operation Operation
	err := s.db.QueryRow(ctx, `
SELECT id, sandbox_id, operation_type, idempotency_key, state, error_message, started_at, finished_at
FROM lifecycle_operations
WHERE idempotency_key = $1`, key).Scan(&operation.ID, &operation.SandboxID, &operation.Type, &operation.IdempotencyKey, &operation.State, &operation.ErrorMessage, &operation.StartedAt, &operation.FinishedAt)
	return operation, recordError(err)
}

func (s *Store) SetSandboxState(ctx context.Context, sandboxID, state string) error {
	tag, err := s.db.Exec(ctx, `
UPDATE sandboxes
SET lifecycle_state = $2
WHERE id = $1`, sandboxID, state)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// CompleteLifecycleOperation atomically updates sandbox state, completes the
// claimed operation, and appends its owner-attributed lifecycle event.
func (s *Store) CompleteLifecycleOperation(ctx context.Context, sandboxID, idempotencyKey, sandboxState, eventType, actorID string, at time.Time) error {
	tag, err := s.db.Exec(ctx, `
WITH updated AS (
    UPDATE sandboxes
    SET lifecycle_state = $3,
        torn_down_at = CASE WHEN $3 = 'torn_down' THEN $6 ELSE torn_down_at END
    WHERE id = $1
    RETURNING id
), finished AS (
    UPDATE lifecycle_operations
    SET state = 'succeeded', finished_at = $6
    WHERE sandbox_id = $1 AND idempotency_key = $2 AND state IN ('pending', 'running')
      AND EXISTS (SELECT 1 FROM updated)
    RETURNING id
)
INSERT INTO lifecycle_events (sandbox_id, event_type, actor_id, details, occurred_at)
SELECT $1, $4, $5, '{}'::jsonb, $6
FROM finished`, sandboxID, idempotencyKey, sandboxState, eventType, actorID, at)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// FailLifecycleOperation records a bounded diagnostic while preserving the
// sandbox metadata for inspection and a later retry with a new idempotency key.
func (s *Store) FailLifecycleOperation(ctx context.Context, sandboxID, idempotencyKey, eventType, actorID, message string, at time.Time) error {
	tag, err := s.db.Exec(ctx, `
WITH updated AS (
    UPDATE sandboxes
    SET lifecycle_state = 'failed'
    WHERE id = $1
    RETURNING id
), finished AS (
    UPDATE lifecycle_operations
    SET state = 'failed', error_message = $5, finished_at = $6
    WHERE sandbox_id = $1 AND idempotency_key = $2 AND state IN ('pending', 'running')
      AND EXISTS (SELECT 1 FROM updated)
    RETURNING id
)
INSERT INTO lifecycle_events (sandbox_id, event_type, actor_id, details, occurred_at)
SELECT $1, $3, $4, '{}'::jsonb, $6
FROM finished`, sandboxID, idempotencyKey, eventType, actorID, message, at)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// FailOperation marks a claimed operation failed and appends an event without
// changing sandbox lifecycle state (used for in-sandbox resource provision).
func (s *Store) FailOperation(ctx context.Context, sandboxID, idempotencyKey, eventType, actorID, message string, at time.Time) error {
	tag, err := s.db.Exec(ctx, `
WITH finished AS (
    UPDATE lifecycle_operations
    SET state = 'failed', error_message = $5, finished_at = $6
    WHERE sandbox_id = $1 AND idempotency_key = $2 AND state IN ('pending', 'running')
    RETURNING id
)
INSERT INTO lifecycle_events (sandbox_id, event_type, actor_id, details, occurred_at)
SELECT $1, $3, $4, '{}'::jsonb, $6
FROM finished`, sandboxID, idempotencyKey, eventType, actorID, message, at)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) AppendEvent(ctx context.Context, event Event) (Event, error) {
	err := s.db.QueryRow(ctx, `
INSERT INTO lifecycle_events (sandbox_id, event_type, actor_id, details)
VALUES ($1, $2, $3, $4)
RETURNING id, occurred_at`, event.SandboxID, event.Type, event.ActorID, jsonValue(event.Details)).Scan(&event.ID, &event.OccurredAt)
	return event, err
}

func (s *Store) EventsBySandbox(ctx context.Context, sandboxID string) ([]Event, error) {
	result, err := s.db.Query(ctx, `
SELECT id, sandbox_id, event_type, actor_id, details, occurred_at
FROM lifecycle_events
WHERE sandbox_id = $1
ORDER BY occurred_at, id`, sandboxID)
	if err != nil {
		return nil, err
	}
	defer result.Close()

	var events []Event
	for result.Next() {
		var event Event
		if err := result.Scan(&event.ID, &event.SandboxID, &event.Type, &event.ActorID, &event.Details, &event.OccurredAt); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, result.Err()
}

func (s *Store) AddTelemetryReference(ctx context.Context, reference TelemetryReference) (TelemetryReference, error) {
	err := s.db.QueryRow(ctx, `
INSERT INTO telemetry_references (sandbox_id, signal_type, backend_name, retention_until, correlation_attributes)
VALUES ($1, $2, $3, $4, $5)
RETURNING id, created_at`, reference.SandboxID, reference.SignalType, reference.BackendName, reference.RetentionUntil, jsonValue(reference.CorrelationAttributes)).Scan(&reference.ID, &reference.CreatedAt)
	return reference, err
}

func (s *Store) TelemetryReferencesBySandbox(ctx context.Context, sandboxID string) ([]TelemetryReference, error) {
	result, err := s.db.Query(ctx, `
SELECT id, sandbox_id, signal_type, backend_name, retention_until, correlation_attributes, created_at
FROM telemetry_references
WHERE sandbox_id = $1
ORDER BY created_at, id`, sandboxID)
	if err != nil {
		return nil, err
	}
	defer result.Close()

	var references []TelemetryReference
	for result.Next() {
		var reference TelemetryReference
		if err := result.Scan(&reference.ID, &reference.SandboxID, &reference.SignalType, &reference.BackendName, &reference.RetentionUntil, &reference.CorrelationAttributes, &reference.CreatedAt); err != nil {
			return nil, err
		}
		references = append(references, reference)
	}
	return references, result.Err()
}

// ExpiredSandboxes implements controller.Repository.
func (s *Store) ExpiredSandboxes(ctx context.Context, now time.Time) ([]lifecycle.Sandbox, error) {
	result, err := s.db.Query(ctx, `
SELECT id, owner_id, namespace, lifecycle_state, last_activity_at, expires_at
FROM sandboxes
WHERE lifecycle_state IN ('running', 'idle') AND expires_at <= $1
ORDER BY expires_at, id`, now)
	if err != nil {
		return nil, err
	}
	defer result.Close()

	var sandboxes []lifecycle.Sandbox
	for result.Next() {
		var sandbox lifecycle.Sandbox
		var state string
		if err := result.Scan(&sandbox.ID, &sandbox.OwnerID, &sandbox.Namespace, &state, &sandbox.LastActivity, &sandbox.ExpiresAt); err != nil {
			return nil, err
		}
		sandbox.State = lifecycle.State(state)
		sandboxes = append(sandboxes, sandbox)
	}
	return sandboxes, result.Err()
}

// ClaimExpiry atomically creates the idempotent expiry operation and moves an
// eligible sandbox to tearing_down. It returns false if another worker won.
func (s *Store) ClaimExpiry(ctx context.Context, sandboxID string) (bool, error) {
	operationID, err := newUUID()
	if err != nil {
		return false, err
	}
	key := "expire:" + sandboxID
	var claimed bool
	err = s.db.QueryRow(ctx, `
WITH claimed AS (
    INSERT INTO lifecycle_operations (id, sandbox_id, operation_type, idempotency_key, state)
    SELECT $1, id, 'expire', $3, 'running'
    FROM sandboxes
    WHERE id = $2 AND lifecycle_state IN ('running', 'idle') AND expires_at <= now()
    ON CONFLICT (idempotency_key) DO NOTHING
    RETURNING sandbox_id
)
UPDATE sandboxes
SET lifecycle_state = 'tearing_down'
WHERE id = $2 AND EXISTS (SELECT 1 FROM claimed)
RETURNING true`, operationID, sandboxID, key).Scan(&claimed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return claimed, err
}

// MarkTornDown completes the sandbox and expiry operation and records the
// lifecycle event in one PostgreSQL statement.
func (s *Store) MarkTornDown(ctx context.Context, sandboxID string, at time.Time) error {
	key := "expire:" + sandboxID
	tag, err := s.db.Exec(ctx, `
WITH updated AS (
    UPDATE sandboxes
    SET lifecycle_state = 'torn_down', torn_down_at = $2
    WHERE id = $1 AND lifecycle_state = 'tearing_down'
    RETURNING id
), finished AS (
    UPDATE lifecycle_operations
    SET state = 'succeeded', finished_at = $2
    WHERE idempotency_key = $3 AND state = 'running' AND EXISTS (SELECT 1 FROM updated)
)
INSERT INTO lifecycle_events (sandbox_id, event_type, details, occurred_at)
SELECT id, 'sandbox_torn_down', '{}'::jsonb, $2
FROM updated`, sandboxID, at, key)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func jsonValue(value json.RawMessage) json.RawMessage {
	if len(value) == 0 {
		return json.RawMessage(`{}`)
	}
	return value
}

func recordError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func newUUID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate operation id: %w", err)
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
