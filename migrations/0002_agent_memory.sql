-- Agent memory: two-tier model with sandbox-scoped (ephemeral) and platform-scoped (persistent) memories
-- Supports semantic similarity search via pgvector for cross-project recurrence detection

-- pgvector extension for embedding-based similarity search is OPTIONAL.
-- When pgvector is available, run this manually to enable vector search:
--   CREATE EXTENSION IF NOT EXISTS vector;
--   ALTER TABLE agent_memory_entries ADD COLUMN embedding_vector vector(1536);
--   UPDATE agent_memory_entries SET embedding_vector = embedding::vector WHERE embedding IS NOT NULL;
--   CREATE INDEX agent_memory_embedding_idx ON agent_memory_entries 
--       USING ivfflat (embedding_vector vector_cosine_ops) WITH (lists = 100)
--       WHERE embedding_vector IS NOT NULL AND archived_at IS NULL;
-- The embedding column stores vectors as TEXT in '[x,y,z,...]' format for portability.

-- Memory scope: determines lifecycle and visibility
-- sandbox: deleted with sandbox teardown
-- platform: survives teardown, visible across sandboxes for pattern matching
CREATE TYPE memory_scope AS ENUM ('sandbox', 'platform');

-- Memory domain: classifies what the memory relates to
-- implementation: new feature work, design decisions
-- triage: bug investigation, incident response
-- telemetry: observability patterns, query recipes
-- cli: command patterns, workflow recipes
-- infrastructure: deployment, scaling, resource patterns
CREATE TYPE memory_domain AS ENUM ('implementation', 'triage', 'telemetry', 'cli', 'infrastructure');

-- Memory type: cognitive classification
-- episodic: specific past events/interactions
-- semantic: learned facts and knowledge
-- procedural: skills and procedures (how-to)
CREATE TYPE memory_type AS ENUM ('episodic', 'semantic', 'procedural');

-- Agent sessions track working context within a sandbox
CREATE TABLE agent_sessions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    sandbox_id TEXT NOT NULL REFERENCES sandboxes(id) ON DELETE CASCADE,
    actor_id TEXT NOT NULL REFERENCES actors(id),
    session_state TEXT NOT NULL CHECK (session_state IN ('active', 'suspended', 'completed')) DEFAULT 'active',
    -- Working memory: current task context, loaded on-demand to avoid token burn
    working_memory JSONB NOT NULL DEFAULT '{}'::jsonb,
    -- Session metadata
    started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_active_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    ended_at TIMESTAMPTZ,
    -- Optional: what triggered this session (cli command, api call, automation)
    trigger_context JSONB NOT NULL DEFAULT '{}'::jsonb
);

-- Agent memory entries: the core memory store
CREATE TABLE agent_memory_entries (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    -- Scope determines persistence: platform memories survive sandbox teardown
    scope memory_scope NOT NULL DEFAULT 'sandbox',
    -- sandbox_id is NULL for platform-scoped memories
    sandbox_id TEXT REFERENCES sandboxes(id) ON DELETE CASCADE,
    -- session_id links to originating session (nullable for cross-session/platform memories)
    session_id UUID REFERENCES agent_sessions(id) ON DELETE SET NULL,
    -- Actor who created this memory
    actor_id TEXT NOT NULL REFERENCES actors(id),
    -- Classification
    domain memory_domain NOT NULL,
    memory_type memory_type NOT NULL,
    -- Content
    title TEXT NOT NULL,
    content TEXT NOT NULL,
    -- Structured metadata for filtering
    tags TEXT[] NOT NULL DEFAULT '{}',
    -- Embedding for similarity search (1536 dimensions = OpenAI ada-002 / text-embedding-3-small)
    -- Stored as TEXT in '[x,y,z,...]' format for portability; NULL until embedding is generated.
    -- When pgvector is installed, create a vector column for efficient similarity search.
    embedding TEXT,
    -- Relevance scoring
    importance_score REAL NOT NULL DEFAULT 0.5 CHECK (importance_score >= 0 AND importance_score <= 1),
    access_count INTEGER NOT NULL DEFAULT 0,
    -- Timestamps
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_accessed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- Platform memories can have explicit expiry; NULL = no expiry
    expires_at TIMESTAMPTZ,
    -- Soft delete for audit trail
    archived_at TIMESTAMPTZ,
    -- Constraint: sandbox_id required for sandbox-scoped memories
    CONSTRAINT sandbox_scope_requires_sandbox CHECK (
        (scope = 'platform') OR (scope = 'sandbox' AND sandbox_id IS NOT NULL)
    )
);

-- Memory links: connect related memories (e.g., a triage memory references an implementation memory)
CREATE TABLE agent_memory_links (
    source_memory_id UUID NOT NULL REFERENCES agent_memory_entries(id) ON DELETE CASCADE,
    target_memory_id UUID NOT NULL REFERENCES agent_memory_entries(id) ON DELETE CASCADE,
    link_type TEXT NOT NULL CHECK (link_type IN ('related', 'derived_from', 'supersedes', 'contradicts')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (source_memory_id, target_memory_id, link_type)
);

-- Indexes for common query patterns

-- Session lookups
CREATE INDEX agent_sessions_sandbox_idx ON agent_sessions(sandbox_id);
CREATE INDEX agent_sessions_actor_idx ON agent_sessions(actor_id);
CREATE INDEX agent_sessions_active_idx ON agent_sessions(sandbox_id, session_state) WHERE session_state = 'active';

-- Memory lookups by scope and sandbox
CREATE INDEX agent_memory_sandbox_idx ON agent_memory_entries(sandbox_id) WHERE sandbox_id IS NOT NULL;
CREATE INDEX agent_memory_platform_idx ON agent_memory_entries(scope) WHERE scope = 'platform' AND archived_at IS NULL;

-- Memory filtering by domain and type
CREATE INDEX agent_memory_domain_idx ON agent_memory_entries(domain, memory_type) WHERE archived_at IS NULL;

-- Memory search by tags (GIN index for array containment)
CREATE INDEX agent_memory_tags_idx ON agent_memory_entries USING GIN(tags) WHERE archived_at IS NULL;

-- Note: When pgvector is available, add a vector similarity index:
-- CREATE INDEX agent_memory_embedding_idx ON agent_memory_entries 
--     USING ivfflat (embedding_vector vector_cosine_ops) WITH (lists = 100)
--     WHERE embedding_vector IS NOT NULL AND archived_at IS NULL;

-- Recency-weighted access for relevance
CREATE INDEX agent_memory_access_idx ON agent_memory_entries(last_accessed_at DESC) WHERE archived_at IS NULL;

-- Platform memory expiry cleanup
CREATE INDEX agent_memory_expiry_idx ON agent_memory_entries(expires_at) 
    WHERE expires_at IS NOT NULL AND archived_at IS NULL;
