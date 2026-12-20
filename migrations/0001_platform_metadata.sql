CREATE TABLE actors (
    id TEXT PRIMARY KEY,
    actor_type TEXT NOT NULL CHECK (actor_type IN ('human', 'application', 'in_app_agent', 'builder_agent', 'system')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE sandboxes (
    id TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL REFERENCES actors(id),
    namespace TEXT NOT NULL UNIQUE,
    lifecycle_state TEXT NOT NULL CHECK (lifecycle_state IN ('draft', 'running', 'idle', 'tearing_down', 'torn_down', 'failed')),
    last_activity_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    torn_down_at TIMESTAMPTZ
);

CREATE TABLE resource_instances (
    id TEXT PRIMARY KEY,
    sandbox_id TEXT NOT NULL REFERENCES sandboxes(id) ON DELETE RESTRICT,
    resource_kind TEXT NOT NULL,
    lifecycle_state TEXT NOT NULL,
    spec JSONB NOT NULL DEFAULT '{}'::jsonb,
    status JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at TIMESTAMPTZ
);

CREATE TABLE resource_relationships (
    source_resource_id TEXT NOT NULL REFERENCES resource_instances(id) ON DELETE RESTRICT,
    target_resource_id TEXT NOT NULL REFERENCES resource_instances(id) ON DELETE RESTRICT,
    relationship_type TEXT NOT NULL,
    PRIMARY KEY (source_resource_id, target_resource_id, relationship_type)
);

CREATE TABLE lifecycle_operations (
    id UUID PRIMARY KEY,
    sandbox_id TEXT NOT NULL REFERENCES sandboxes(id) ON DELETE RESTRICT,
    operation_type TEXT NOT NULL CHECK (operation_type IN ('create', 'reconcile', 'destroy', 'expire')),
    idempotency_key TEXT NOT NULL UNIQUE,
    state TEXT NOT NULL CHECK (state IN ('pending', 'running', 'succeeded', 'failed')),
    error_message TEXT,
    started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at TIMESTAMPTZ
);

CREATE TABLE lifecycle_events (
    id BIGSERIAL PRIMARY KEY,
    sandbox_id TEXT NOT NULL REFERENCES sandboxes(id) ON DELETE RESTRICT,
    event_type TEXT NOT NULL,
    actor_id TEXT REFERENCES actors(id),
    details JSONB NOT NULL DEFAULT '{}'::jsonb,
    occurred_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE external_integrations (
    id TEXT PRIMARY KEY,
    sandbox_id TEXT NOT NULL REFERENCES sandboxes(id) ON DELETE RESTRICT,
    integration_type TEXT NOT NULL,
    usage_limit JSONB NOT NULL DEFAULT '{}'::jsonb,
    usage_status JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE telemetry_references (
    id BIGSERIAL PRIMARY KEY,
    sandbox_id TEXT NOT NULL REFERENCES sandboxes(id) ON DELETE RESTRICT,
    signal_type TEXT NOT NULL CHECK (signal_type IN ('logs', 'metrics', 'traces')),
    backend_name TEXT NOT NULL,
    retention_until TIMESTAMPTZ NOT NULL,
    correlation_attributes JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX sandboxes_owner_state_idx ON sandboxes(owner_id, lifecycle_state);
CREATE INDEX sandboxes_expiry_idx ON sandboxes(expires_at) WHERE lifecycle_state IN ('running', 'idle');
CREATE INDEX resources_sandbox_idx ON resource_instances(sandbox_id);
CREATE INDEX lifecycle_events_sandbox_time_idx ON lifecycle_events(sandbox_id, occurred_at DESC);
