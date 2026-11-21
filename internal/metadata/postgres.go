package metadata

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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

// Agent Session Methods

func (s *Store) CreateAgentSession(ctx context.Context, session AgentSession) (AgentSession, error) {
	if session.ID == "" {
		id, err := newUUID()
		if err != nil {
			return AgentSession{}, err
		}
		session.ID = id
	}
	err := s.db.QueryRow(ctx, `
INSERT INTO agent_sessions (id, sandbox_id, actor_id, working_memory, trigger_context)
VALUES ($1, $2, $3, $4, $5)
RETURNING started_at, last_active_at, session_state`,
		session.ID, session.SandboxID, session.ActorID,
		jsonValue(session.WorkingMemory), jsonValue(session.TriggerContext),
	).Scan(&session.StartedAt, &session.LastActiveAt, &session.State)
	return session, err
}

func (s *Store) AgentSession(ctx context.Context, id string) (AgentSession, error) {
	var session AgentSession
	err := s.db.QueryRow(ctx, `
SELECT id, sandbox_id, actor_id, session_state, working_memory, trigger_context,
       started_at, last_active_at, ended_at
FROM agent_sessions
WHERE id = $1`, id).Scan(
		&session.ID, &session.SandboxID, &session.ActorID, &session.State,
		&session.WorkingMemory, &session.TriggerContext,
		&session.StartedAt, &session.LastActiveAt, &session.EndedAt,
	)
	return session, recordError(err)
}

func (s *Store) ActiveSessionBySandbox(ctx context.Context, sandboxID, actorID string) (AgentSession, error) {
	var session AgentSession
	err := s.db.QueryRow(ctx, `
SELECT id, sandbox_id, actor_id, session_state, working_memory, trigger_context,
       started_at, last_active_at, ended_at
FROM agent_sessions
WHERE sandbox_id = $1 AND actor_id = $2 AND session_state = 'active'
ORDER BY started_at DESC
LIMIT 1`, sandboxID, actorID).Scan(
		&session.ID, &session.SandboxID, &session.ActorID, &session.State,
		&session.WorkingMemory, &session.TriggerContext,
		&session.StartedAt, &session.LastActiveAt, &session.EndedAt,
	)
	return session, recordError(err)
}

func (s *Store) UpdateSessionWorkingMemory(ctx context.Context, sessionID string, workingMemory json.RawMessage) error {
	tag, err := s.db.Exec(ctx, `
UPDATE agent_sessions
SET working_memory = $2, last_active_at = now()
WHERE id = $1 AND session_state = 'active'`, sessionID, jsonValue(workingMemory))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) EndAgentSession(ctx context.Context, sessionID, state string) error {
	tag, err := s.db.Exec(ctx, `
UPDATE agent_sessions
SET session_state = $2, ended_at = now(), last_active_at = now()
WHERE id = $1 AND session_state = 'active'`, sessionID, state)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) SessionsBySandbox(ctx context.Context, sandboxID string) ([]AgentSession, error) {
	result, err := s.db.Query(ctx, `
SELECT id, sandbox_id, actor_id, session_state, working_memory, trigger_context,
       started_at, last_active_at, ended_at
FROM agent_sessions
WHERE sandbox_id = $1
ORDER BY started_at DESC`, sandboxID)
	if err != nil {
		return nil, err
	}
	defer result.Close()

	var sessions []AgentSession
	for result.Next() {
		var session AgentSession
		if err := result.Scan(
			&session.ID, &session.SandboxID, &session.ActorID, &session.State,
			&session.WorkingMemory, &session.TriggerContext,
			&session.StartedAt, &session.LastActiveAt, &session.EndedAt,
		); err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	return sessions, result.Err()
}

// Agent Memory Methods

func (s *Store) CreateMemory(ctx context.Context, memory AgentMemoryEntry) (AgentMemoryEntry, error) {
	if memory.ID == "" {
		id, err := newUUID()
		if err != nil {
			return AgentMemoryEntry{}, err
		}
		memory.ID = id
	}
	if memory.Tags == nil {
		memory.Tags = []string{}
	}

	var embeddingArg any
	if len(memory.Embedding) > 0 {
		embeddingArg = pgVectorString(memory.Embedding)
	}

	err := s.db.QueryRow(ctx, `
INSERT INTO agent_memory_entries (
    id, scope, sandbox_id, session_id, actor_id, domain, memory_type,
    title, content, tags, embedding, importance_score, expires_at
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
RETURNING created_at, last_accessed_at, access_count`,
		memory.ID, memory.Scope, memory.SandboxID, memory.SessionID, memory.ActorID,
		memory.Domain, memory.MemoryType, memory.Title, memory.Content, memory.Tags,
		embeddingArg, memory.ImportanceScore, memory.ExpiresAt,
	).Scan(&memory.CreatedAt, &memory.LastAccessedAt, &memory.AccessCount)
	return memory, err
}

func (s *Store) Memory(ctx context.Context, id string) (AgentMemoryEntry, error) {
	var memory AgentMemoryEntry
	var embeddingStr *string
	err := s.db.QueryRow(ctx, `
SELECT id, scope, sandbox_id, session_id, actor_id, domain, memory_type,
       title, content, tags, embedding, importance_score, access_count,
       created_at, last_accessed_at, expires_at, archived_at
FROM agent_memory_entries
WHERE id = $1`, id).Scan(
		&memory.ID, &memory.Scope, &memory.SandboxID, &memory.SessionID, &memory.ActorID,
		&memory.Domain, &memory.MemoryType, &memory.Title, &memory.Content, &memory.Tags,
		&embeddingStr, &memory.ImportanceScore, &memory.AccessCount,
		&memory.CreatedAt, &memory.LastAccessedAt, &memory.ExpiresAt, &memory.ArchivedAt,
	)
	if err != nil {
		return memory, recordError(err)
	}
	if embeddingStr != nil {
		memory.Embedding = parsePgVector(*embeddingStr)
	}
	return memory, nil
}

func (s *Store) TouchMemory(ctx context.Context, id string) error {
	tag, err := s.db.Exec(ctx, `
UPDATE agent_memory_entries
SET last_accessed_at = now(), access_count = access_count + 1
WHERE id = $1 AND archived_at IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) UpdateMemoryEmbedding(ctx context.Context, id string, embedding []float32) error {
	tag, err := s.db.Exec(ctx, `
UPDATE agent_memory_entries
SET embedding = $2
WHERE id = $1 AND archived_at IS NULL`, id, pgVectorString(embedding))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ArchiveMemory(ctx context.Context, id string) error {
	tag, err := s.db.Exec(ctx, `
UPDATE agent_memory_entries
SET archived_at = now()
WHERE id = $1 AND archived_at IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) PromoteToplatform(ctx context.Context, id string) error {
	tag, err := s.db.Exec(ctx, `
UPDATE agent_memory_entries
SET scope = 'platform'
WHERE id = $1 AND scope = 'sandbox' AND archived_at IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) QueryMemories(ctx context.Context, query MemoryQuery) ([]AgentMemoryEntry, error) {
	sql := `
SELECT id, scope, sandbox_id, session_id, actor_id, domain, memory_type,
       title, content, tags, embedding, importance_score, access_count,
       created_at, last_accessed_at, expires_at, archived_at
FROM agent_memory_entries
WHERE 1=1`
	args := []any{}
	argNum := 1

	if query.SandboxID != nil {
		sql += fmt.Sprintf(" AND sandbox_id = $%d", argNum)
		args = append(args, *query.SandboxID)
		argNum++
	}
	if query.SessionID != nil {
		sql += fmt.Sprintf(" AND session_id = $%d", argNum)
		args = append(args, *query.SessionID)
		argNum++
	}
	if query.ActorID != nil {
		sql += fmt.Sprintf(" AND actor_id = $%d", argNum)
		args = append(args, *query.ActorID)
		argNum++
	}
	if query.Scope != nil {
		sql += fmt.Sprintf(" AND scope = $%d", argNum)
		args = append(args, *query.Scope)
		argNum++
	}
	if query.Domain != nil {
		sql += fmt.Sprintf(" AND domain = $%d", argNum)
		args = append(args, *query.Domain)
		argNum++
	}
	if query.MemoryType != nil {
		sql += fmt.Sprintf(" AND memory_type = $%d", argNum)
		args = append(args, *query.MemoryType)
		argNum++
	}
	if len(query.Tags) > 0 {
		sql += fmt.Sprintf(" AND tags @> $%d", argNum)
		args = append(args, query.Tags)
	}
	if !query.IncludeArchived {
		sql += " AND archived_at IS NULL"
	}

	sql += " ORDER BY importance_score DESC, last_accessed_at DESC"

	if query.Limit > 0 {
		sql += fmt.Sprintf(" LIMIT %d", query.Limit)
	}
	if query.Offset > 0 {
		sql += fmt.Sprintf(" OFFSET %d", query.Offset)
	}

	result, err := s.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer result.Close()

	return scanMemories(result)
}

func (s *Store) SimilarMemories(ctx context.Context, query SimilarityQuery) ([]AgentMemoryEntry, error) {
	if len(query.Embedding) == 0 {
		return nil, errors.New("embedding required for similarity query")
	}
	if query.Limit == 0 {
		query.Limit = 10
	}
	if query.MinSimilarity == 0 {
		query.MinSimilarity = 0.7
	}

	// Fetch memories with embeddings; similarity filtering done in application code
	// since pgvector may not be available. When pgvector is installed, this query
	// can be optimized with vector operators.
	sql := `
SELECT id, scope, sandbox_id, session_id, actor_id, domain, memory_type,
       title, content, tags, embedding, importance_score, access_count,
       created_at, last_accessed_at, expires_at, archived_at
FROM agent_memory_entries
WHERE embedding IS NOT NULL AND archived_at IS NULL`

	args := []any{}
	argNum := 1

	if query.SandboxID != nil && !query.IncludePlatform {
		sql += fmt.Sprintf(" AND sandbox_id = $%d", argNum)
		args = append(args, *query.SandboxID)
		argNum++
	} else if query.SandboxID != nil && query.IncludePlatform {
		sql += fmt.Sprintf(" AND (sandbox_id = $%d OR scope = 'platform')", argNum)
		args = append(args, *query.SandboxID)
		argNum++
	} else if query.Scope != nil {
		sql += fmt.Sprintf(" AND scope = $%d", argNum)
		args = append(args, *query.Scope)
		argNum++
	}

	if query.Domain != nil {
		sql += fmt.Sprintf(" AND domain = $%d", argNum)
		args = append(args, *query.Domain)
	}

	sql += " ORDER BY importance_score DESC, last_accessed_at DESC"

	result, err := s.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer result.Close()

	var candidates []AgentMemoryEntry
	for result.Next() {
		var memory AgentMemoryEntry
		var embeddingStr *string
		if err := result.Scan(
			&memory.ID, &memory.Scope, &memory.SandboxID, &memory.SessionID, &memory.ActorID,
			&memory.Domain, &memory.MemoryType, &memory.Title, &memory.Content, &memory.Tags,
			&embeddingStr, &memory.ImportanceScore, &memory.AccessCount,
			&memory.CreatedAt, &memory.LastAccessedAt, &memory.ExpiresAt, &memory.ArchivedAt,
		); err != nil {
			return nil, err
		}
		if embeddingStr != nil {
			memory.Embedding = parsePgVector(*embeddingStr)
		}
		candidates = append(candidates, memory)
	}
	if err := result.Err(); err != nil {
		return nil, err
	}

	// Filter by cosine similarity in application code
	var memories []AgentMemoryEntry
	for _, m := range candidates {
		if len(m.Embedding) > 0 {
			sim := cosineSimilarity(query.Embedding, m.Embedding)
			if sim >= query.MinSimilarity {
				memories = append(memories, m)
				if len(memories) >= query.Limit {
					break
				}
			}
		}
	}
	return memories, nil
}

func cosineSimilarity(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		normA += float64(a[i]) * float64(a[i])
		normB += float64(b[i]) * float64(b[i])
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

// Memory Link Methods

func (s *Store) LinkMemories(ctx context.Context, link AgentMemoryLink) error {
	_, err := s.db.Exec(ctx, `
INSERT INTO agent_memory_links (source_memory_id, target_memory_id, link_type)
VALUES ($1, $2, $3)
ON CONFLICT DO NOTHING`, link.SourceMemoryID, link.TargetMemoryID, link.LinkType)
	return err
}

func (s *Store) MemoryLinks(ctx context.Context, memoryID string) ([]AgentMemoryLink, error) {
	result, err := s.db.Query(ctx, `
SELECT source_memory_id, target_memory_id, link_type, created_at
FROM agent_memory_links
WHERE source_memory_id = $1 OR target_memory_id = $1
ORDER BY created_at`, memoryID)
	if err != nil {
		return nil, err
	}
	defer result.Close()

	var links []AgentMemoryLink
	for result.Next() {
		var link AgentMemoryLink
		if err := result.Scan(&link.SourceMemoryID, &link.TargetMemoryID, &link.LinkType, &link.CreatedAt); err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	return links, result.Err()
}

// Platform Memory Cleanup

func (s *Store) CleanupExpiredMemories(ctx context.Context, now time.Time) (int64, error) {
	tag, err := s.db.Exec(ctx, `
UPDATE agent_memory_entries
SET archived_at = $1
WHERE expires_at IS NOT NULL AND expires_at <= $1 AND archived_at IS NULL`, now)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// Helper functions for pgvector

func pgVectorString(v []float32) string {
	if len(v) == 0 {
		return ""
	}
	var b []byte
	b = append(b, '[')
	for i, f := range v {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, fmt.Sprintf("%g", f)...)
	}
	b = append(b, ']')
	return string(b)
}

func parsePgVector(s string) []float32 {
	if len(s) < 2 || s[0] != '[' || s[len(s)-1] != ']' {
		return nil
	}
	s = s[1 : len(s)-1]
	if s == "" {
		return nil
	}
	var result []float32
	for _, part := range splitComma(s) {
		var f float64
		if _, err := fmt.Sscanf(part, "%g", &f); err != nil {
			continue
		}
		result = append(result, float32(f))
	}
	return result
}

func splitComma(s string) []string {
	var result []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ',' {
			result = append(result, s[start:i])
			start = i + 1
		}
	}
	return result
}

func scanMemories(result rows) ([]AgentMemoryEntry, error) {
	var memories []AgentMemoryEntry
	for result.Next() {
		var memory AgentMemoryEntry
		var embeddingStr *string
		if err := result.Scan(
			&memory.ID, &memory.Scope, &memory.SandboxID, &memory.SessionID, &memory.ActorID,
			&memory.Domain, &memory.MemoryType, &memory.Title, &memory.Content, &memory.Tags,
			&embeddingStr, &memory.ImportanceScore, &memory.AccessCount,
			&memory.CreatedAt, &memory.LastAccessedAt, &memory.ExpiresAt, &memory.ArchivedAt,
		); err != nil {
			return nil, err
		}
		if embeddingStr != nil {
			memory.Embedding = parsePgVector(*embeddingStr)
		}
		memories = append(memories, memory)
	}
	return memories, result.Err()
}
