package metadata

import (
	"encoding/json"
	"errors"
	"time"
)

var ErrNotFound = errors.New("metadata record not found")

type Actor struct {
	ID        string    `json:"id"`
	Type      string    `json:"type"`
	CreatedAt time.Time `json:"created_at"`
}

type Sandbox struct {
	ID           string     `json:"id"`
	OwnerID      string     `json:"owner_id"`
	Namespace    string     `json:"namespace"`
	State        string     `json:"state"`
	LastActivity time.Time  `json:"last_activity_at"`
	ExpiresAt    time.Time  `json:"expires_at"`
	CreatedAt    time.Time  `json:"created_at"`
	TornDownAt   *time.Time `json:"torn_down_at,omitempty"`
}

type Resource struct {
	ID        string          `json:"id"`
	SandboxID string          `json:"sandbox_id"`
	Kind      string          `json:"kind"`
	State     string          `json:"state"`
	Spec      json.RawMessage `json:"spec"`
	Status    json.RawMessage `json:"status"`
	CreatedAt time.Time       `json:"created_at"`
	DeletedAt *time.Time      `json:"deleted_at,omitempty"`
}

type Operation struct {
	ID             string     `json:"id"`
	SandboxID      string     `json:"sandbox_id"`
	Type           string     `json:"type"`
	IdempotencyKey string     `json:"idempotency_key"`
	State          string     `json:"state"`
	ErrorMessage   *string    `json:"error_message,omitempty"`
	StartedAt      time.Time  `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
}

type Event struct {
	ID         int64           `json:"id"`
	SandboxID  string          `json:"sandbox_id"`
	Type       string          `json:"type"`
	ActorID    *string         `json:"actor_id,omitempty"`
	Details    json.RawMessage `json:"details"`
	OccurredAt time.Time       `json:"occurred_at"`
}

type TelemetryReference struct {
	ID                    int64           `json:"id"`
	SandboxID             string          `json:"sandbox_id"`
	SignalType            string          `json:"signal_type"`
	BackendName           string          `json:"backend_name"`
	RetentionUntil        time.Time       `json:"retention_until"`
	CorrelationAttributes json.RawMessage `json:"correlation_attributes"`
	CreatedAt             time.Time       `json:"created_at"`
}

// MemoryScope determines persistence: sandbox memories are deleted on teardown,
// platform memories survive for cross-project pattern matching.
type MemoryScope string

const (
	MemoryScopeSandbox  MemoryScope = "sandbox"
	MemoryScopePlatform MemoryScope = "platform"
)

// MemoryDomain classifies what the memory relates to.
type MemoryDomain string

const (
	MemoryDomainImplementation  MemoryDomain = "implementation"
	MemoryDomainTriage          MemoryDomain = "triage"
	MemoryDomainTelemetry       MemoryDomain = "telemetry"
	MemoryDomainCLI             MemoryDomain = "cli"
	MemoryDomainInfrastructure  MemoryDomain = "infrastructure"
)

// MemoryType is the cognitive classification of a memory.
type MemoryType string

const (
	MemoryTypeEpisodic   MemoryType = "episodic"
	MemoryTypeSemantic   MemoryType = "semantic"
	MemoryTypeProcedural MemoryType = "procedural"
)

// AgentSession tracks an agent's working context within a sandbox.
// Sessions are always sandbox-scoped and deleted on teardown.
type AgentSession struct {
	ID             string          `json:"id"`
	SandboxID      string          `json:"sandbox_id"`
	ActorID        string          `json:"actor_id"`
	State          string          `json:"state"`
	WorkingMemory  json.RawMessage `json:"working_memory"`
	TriggerContext json.RawMessage `json:"trigger_context,omitempty"`
	StartedAt      time.Time       `json:"started_at"`
	LastActiveAt   time.Time       `json:"last_active_at"`
	EndedAt        *time.Time      `json:"ended_at,omitempty"`
}

// AgentMemoryEntry is the core memory store unit.
// Scope determines whether the memory survives sandbox teardown.
type AgentMemoryEntry struct {
	ID              string       `json:"id"`
	Scope           MemoryScope  `json:"scope"`
	SandboxID       *string      `json:"sandbox_id,omitempty"`
	SessionID       *string      `json:"session_id,omitempty"`
	ActorID         string       `json:"actor_id"`
	Domain          MemoryDomain `json:"domain"`
	MemoryType      MemoryType   `json:"memory_type"`
	Title           string       `json:"title"`
	Content         string       `json:"content"`
	Tags            []string     `json:"tags"`
	Embedding       []float32    `json:"embedding,omitempty"`
	ImportanceScore float64      `json:"importance_score"`
	AccessCount     int          `json:"access_count"`
	CreatedAt       time.Time    `json:"created_at"`
	LastAccessedAt  time.Time    `json:"last_accessed_at"`
	ExpiresAt       *time.Time   `json:"expires_at,omitempty"`
	ArchivedAt      *time.Time   `json:"archived_at,omitempty"`
}

// AgentMemoryLink connects related memories.
type AgentMemoryLink struct {
	SourceMemoryID string    `json:"source_memory_id"`
	TargetMemoryID string    `json:"target_memory_id"`
	LinkType       string    `json:"link_type"`
	CreatedAt      time.Time `json:"created_at"`
}

// MemoryQuery filters memory retrieval.
type MemoryQuery struct {
	SandboxID       *string       `json:"sandbox_id,omitempty"`
	SessionID       *string       `json:"session_id,omitempty"`
	ActorID         *string       `json:"actor_id,omitempty"`
	Scope           *MemoryScope  `json:"scope,omitempty"`
	Domain          *MemoryDomain `json:"domain,omitempty"`
	MemoryType      *MemoryType   `json:"memory_type,omitempty"`
	Tags            []string      `json:"tags,omitempty"`
	IncludeArchived bool          `json:"include_archived,omitempty"`
	Limit           int           `json:"limit,omitempty"`
	Offset          int           `json:"offset,omitempty"`
}

// SimilarityQuery finds memories by semantic similarity.
type SimilarityQuery struct {
	Embedding       []float32     `json:"embedding"`
	SandboxID       *string       `json:"sandbox_id,omitempty"`
	Scope           *MemoryScope  `json:"scope,omitempty"`
	Domain          *MemoryDomain `json:"domain,omitempty"`
	MinSimilarity   float64       `json:"min_similarity,omitempty"`
	Limit           int           `json:"limit,omitempty"`
	IncludePlatform bool          `json:"include_platform,omitempty"`
}
