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
