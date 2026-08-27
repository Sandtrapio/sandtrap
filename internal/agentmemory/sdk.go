// Package agentmemory provides a scoped SDK for agent memory operations.
// It enforces sandbox boundaries and provides controlled access patterns
// that limit what agents can read and write.
package agentmemory

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sandtrap/platform/internal/metadata"
)

var (
	ErrNoActiveSession   = errors.New("no active session")
	ErrSessionExists     = errors.New("active session already exists")
	ErrAccessDenied      = errors.New("access denied: memory outside scope")
	ErrEmbeddingRequired = errors.New("embedding required for similarity search")
	ErrInvalidScope      = errors.New("invalid scope transition")
)

// Store defines the required metadata operations for memory management.
type Store interface {
	CreateAgentSession(ctx context.Context, session metadata.AgentSession) (metadata.AgentSession, error)
	AgentSession(ctx context.Context, id string) (metadata.AgentSession, error)
	ActiveSessionBySandbox(ctx context.Context, sandboxID, actorID string) (metadata.AgentSession, error)
	UpdateSessionWorkingMemory(ctx context.Context, sessionID string, workingMemory json.RawMessage) error
	EndAgentSession(ctx context.Context, sessionID, state string) error
	SessionsBySandbox(ctx context.Context, sandboxID string) ([]metadata.AgentSession, error)

	CreateMemory(ctx context.Context, memory metadata.AgentMemoryEntry) (metadata.AgentMemoryEntry, error)
	Memory(ctx context.Context, id string) (metadata.AgentMemoryEntry, error)
	TouchMemory(ctx context.Context, id string) error
	UpdateMemoryEmbedding(ctx context.Context, id string, embedding []float32) error
	ArchiveMemory(ctx context.Context, id string) error
	PromoteToplatform(ctx context.Context, id string) error
	QueryMemories(ctx context.Context, query metadata.MemoryQuery) ([]metadata.AgentMemoryEntry, error)
	SimilarMemories(ctx context.Context, query metadata.SimilarityQuery) ([]metadata.AgentMemoryEntry, error)
	LinkMemories(ctx context.Context, link metadata.AgentMemoryLink) error
	MemoryLinks(ctx context.Context, memoryID string) ([]metadata.AgentMemoryLink, error)
}

// EmbeddingService generates embeddings for semantic memory search.
// Implementations may use OpenAI, local models, or other providers.
type EmbeddingService interface {
	Embed(ctx context.Context, text string) ([]float32, error)
}

// SDK provides scoped memory access for agents.
// Each SDK instance is bound to a specific sandbox and actor,
// enforcing access boundaries.
type SDK struct {
	store     Store
	embedder  EmbeddingService
	sandboxID string
	actorID   string
}

// New creates an SDK instance scoped to a sandbox and actor.
func New(store Store, sandboxID, actorID string) *SDK {
	return &SDK{
		store:     store,
		sandboxID: sandboxID,
		actorID:   actorID,
	}
}

// WithEmbedder attaches an embedding service for similarity search.
func (s *SDK) WithEmbedder(e EmbeddingService) *SDK {
	s.embedder = e
	return s
}

// Session Management

// StartSession begins a new agent session in this sandbox.
// Returns ErrSessionExists if an active session already exists.
func (s *SDK) StartSession(ctx context.Context, triggerContext json.RawMessage) (metadata.AgentSession, error) {
	existing, err := s.store.ActiveSessionBySandbox(ctx, s.sandboxID, s.actorID)
	if err == nil && existing.ID != "" {
		return metadata.AgentSession{}, ErrSessionExists
	}
	if err != nil && !errors.Is(err, metadata.ErrNotFound) {
		return metadata.AgentSession{}, err
	}

	return s.store.CreateAgentSession(ctx, metadata.AgentSession{
		SandboxID:      s.sandboxID,
		ActorID:        s.actorID,
		TriggerContext: triggerContext,
	})
}

// ResumeSession returns the current active session or ErrNoActiveSession.
// Use this to optionally load previous context without starting fresh.
func (s *SDK) ResumeSession(ctx context.Context) (metadata.AgentSession, error) {
	session, err := s.store.ActiveSessionBySandbox(ctx, s.sandboxID, s.actorID)
	if errors.Is(err, metadata.ErrNotFound) {
		return metadata.AgentSession{}, ErrNoActiveSession
	}
	return session, err
}

// GetOrStartSession resumes an existing session or starts a new one.
// This is the recommended entry point for most agent workflows.
func (s *SDK) GetOrStartSession(ctx context.Context, triggerContext json.RawMessage) (metadata.AgentSession, bool, error) {
	session, err := s.ResumeSession(ctx)
	if err == nil {
		return session, true, nil
	}
	if !errors.Is(err, ErrNoActiveSession) {
		return metadata.AgentSession{}, false, err
	}
	session, err = s.StartSession(ctx, triggerContext)
	return session, false, err
}

// UpdateWorkingMemory updates the session's current task context.
func (s *SDK) UpdateWorkingMemory(ctx context.Context, sessionID string, workingMemory json.RawMessage) error {
	session, err := s.store.AgentSession(ctx, sessionID)
	if err != nil {
		return err
	}
	if session.SandboxID != s.sandboxID {
		return ErrAccessDenied
	}
	return s.store.UpdateSessionWorkingMemory(ctx, sessionID, workingMemory)
}

// EndSession marks a session as completed or suspended.
func (s *SDK) EndSession(ctx context.Context, sessionID, state string) error {
	if state != "completed" && state != "suspended" {
		state = "completed"
	}
	session, err := s.store.AgentSession(ctx, sessionID)
	if err != nil {
		return err
	}
	if session.SandboxID != s.sandboxID {
		return ErrAccessDenied
	}
	return s.store.EndAgentSession(ctx, sessionID, state)
}

// Memory Creation

// StoreMemoryOptions configures memory creation.
type StoreMemoryOptions struct {
	SessionID       *string
	Domain          metadata.MemoryDomain
	MemoryType      metadata.MemoryType
	Title           string
	Content         string
	Tags            []string
	ImportanceScore float64
	ExpiresAt       *time.Time
	GenerateEmbed   bool
}

// StoreMemory creates a sandbox-scoped memory entry.
// Sandbox memories are deleted when the sandbox is torn down.
func (s *SDK) StoreMemory(ctx context.Context, opts StoreMemoryOptions) (metadata.AgentMemoryEntry, error) {
	if opts.ImportanceScore == 0 {
		opts.ImportanceScore = 0.5
	}

	memory := metadata.AgentMemoryEntry{
		Scope:           metadata.MemoryScopeSandbox,
		SandboxID:       &s.sandboxID,
		SessionID:       opts.SessionID,
		ActorID:         s.actorID,
		Domain:          opts.Domain,
		MemoryType:      opts.MemoryType,
		Title:           opts.Title,
		Content:         opts.Content,
		Tags:            opts.Tags,
		ImportanceScore: opts.ImportanceScore,
		ExpiresAt:       opts.ExpiresAt,
	}

	if opts.GenerateEmbed && s.embedder != nil {
		embedding, err := s.embedder.Embed(ctx, opts.Title+" "+opts.Content)
		if err == nil {
			memory.Embedding = embedding
		}
	}

	return s.store.CreateMemory(ctx, memory)
}

// StorePlatformMemoryOptions configures platform-scoped memory creation.
type StorePlatformMemoryOptions struct {
	Domain          metadata.MemoryDomain
	MemoryType      metadata.MemoryType
	Title           string
	Content         string
	Tags            []string
	ImportanceScore float64
	ExpiresAt       *time.Time
	GenerateEmbed   bool
}

// StorePlatformMemory creates a platform-scoped memory that survives sandbox teardown.
// Use for cross-cutting patterns, known issues, and reusable knowledge.
func (s *SDK) StorePlatformMemory(ctx context.Context, opts StorePlatformMemoryOptions) (metadata.AgentMemoryEntry, error) {
	if opts.ImportanceScore == 0 {
		opts.ImportanceScore = 0.5
	}

	memory := metadata.AgentMemoryEntry{
		Scope:           metadata.MemoryScopePlatform,
		SandboxID:       nil,
		ActorID:         s.actorID,
		Domain:          opts.Domain,
		MemoryType:      opts.MemoryType,
		Title:           opts.Title,
		Content:         opts.Content,
		Tags:            opts.Tags,
		ImportanceScore: opts.ImportanceScore,
		ExpiresAt:       opts.ExpiresAt,
	}

	if opts.GenerateEmbed && s.embedder != nil {
		embedding, err := s.embedder.Embed(ctx, opts.Title+" "+opts.Content)
		if err == nil {
			memory.Embedding = embedding
		}
	}

	return s.store.CreateMemory(ctx, memory)
}

// PromoteMemory upgrades a sandbox-scoped memory to platform scope.
// Use when a pattern proves valuable across contexts.
func (s *SDK) PromoteMemory(ctx context.Context, memoryID string) error {
	memory, err := s.store.Memory(ctx, memoryID)
	if err != nil {
		return err
	}
	if memory.SandboxID == nil || *memory.SandboxID != s.sandboxID {
		return ErrAccessDenied
	}
	if memory.Scope == metadata.MemoryScopePlatform {
		return ErrInvalidScope
	}
	return s.store.PromoteToplatform(ctx, memoryID)
}

// Memory Retrieval

// RecallOptions configures memory retrieval.
type RecallOptions struct {
	SessionID       *string
	Domain          *metadata.MemoryDomain
	MemoryType      *metadata.MemoryType
	Tags            []string
	IncludePlatform bool
	Limit           int
}

// Recall retrieves memories matching the filter criteria.
// By default, returns only sandbox-scoped memories; set IncludePlatform for cross-cutting knowledge.
func (s *SDK) Recall(ctx context.Context, opts RecallOptions) ([]metadata.AgentMemoryEntry, error) {
	if opts.Limit == 0 {
		opts.Limit = 20
	}

	query := metadata.MemoryQuery{
		SandboxID:  &s.sandboxID,
		SessionID:  opts.SessionID,
		Domain:     opts.Domain,
		MemoryType: opts.MemoryType,
		Tags:       opts.Tags,
		Limit:      opts.Limit,
	}

	sandboxMemories, err := s.store.QueryMemories(ctx, query)
	if err != nil {
		return nil, err
	}

	if opts.IncludePlatform {
		platformScope := metadata.MemoryScopePlatform
		platformQuery := metadata.MemoryQuery{
			Scope:      &platformScope,
			Domain:     opts.Domain,
			MemoryType: opts.MemoryType,
			Tags:       opts.Tags,
			Limit:      opts.Limit,
		}
		platformMemories, err := s.store.QueryMemories(ctx, platformQuery)
		if err != nil {
			return nil, err
		}
		sandboxMemories = append(sandboxMemories, platformMemories...)
	}

	for i := range sandboxMemories {
		_ = s.store.TouchMemory(ctx, sandboxMemories[i].ID)
	}

	return sandboxMemories, nil
}

// SearchSimilarOptions configures semantic similarity search.
type SearchSimilarOptions struct {
	Query           string
	Domain          *metadata.MemoryDomain
	MinSimilarity   float64
	IncludePlatform bool
	Limit           int
}

// SearchSimilar finds memories semantically similar to the query.
// Requires an embedding service to be configured.
func (s *SDK) SearchSimilar(ctx context.Context, opts SearchSimilarOptions) ([]metadata.AgentMemoryEntry, error) {
	if s.embedder == nil {
		return nil, ErrEmbeddingRequired
	}
	if opts.Limit == 0 {
		opts.Limit = 10
	}
	if opts.MinSimilarity == 0 {
		opts.MinSimilarity = 0.7
	}

	embedding, err := s.embedder.Embed(ctx, opts.Query)
	if err != nil {
		return nil, err
	}

	query := metadata.SimilarityQuery{
		Embedding:       embedding,
		SandboxID:       &s.sandboxID,
		Domain:          opts.Domain,
		MinSimilarity:   opts.MinSimilarity,
		IncludePlatform: opts.IncludePlatform,
		Limit:           opts.Limit,
	}

	memories, err := s.store.SimilarMemories(ctx, query)
	if err != nil {
		return nil, err
	}

	for i := range memories {
		_ = s.store.TouchMemory(ctx, memories[i].ID)
	}

	return memories, nil
}

// RecallForTriage loads memories relevant to bug investigation.
// Automatically includes platform-scoped triage memories.
func (s *SDK) RecallForTriage(ctx context.Context, tags []string, limit int) ([]metadata.AgentMemoryEntry, error) {
	if limit == 0 {
		limit = 50
	}
	domain := metadata.MemoryDomainTriage
	return s.Recall(ctx, RecallOptions{
		Domain:          &domain,
		Tags:            tags,
		IncludePlatform: true,
		Limit:           limit,
	})
}

// RecallForImplementation loads memories relevant to new feature work.
// By default, only sandbox-scoped to avoid polluting new work with old patterns.
func (s *SDK) RecallForImplementation(ctx context.Context, tags []string, limit int) ([]metadata.AgentMemoryEntry, error) {
	if limit == 0 {
		limit = 20
	}
	domain := metadata.MemoryDomainImplementation
	return s.Recall(ctx, RecallOptions{
		Domain:          &domain,
		Tags:            tags,
		IncludePlatform: false,
		Limit:           limit,
	})
}

// Memory Linking

// LinkMemories creates a relationship between two memories.
// Valid link types: related, derived_from, supersedes, contradicts
func (s *SDK) LinkMemories(ctx context.Context, sourceID, targetID, linkType string) error {
	source, err := s.store.Memory(ctx, sourceID)
	if err != nil {
		return err
	}
	if source.SandboxID != nil && *source.SandboxID != s.sandboxID {
		return ErrAccessDenied
	}

	target, err := s.store.Memory(ctx, targetID)
	if err != nil {
		return err
	}
	if target.SandboxID != nil && *target.SandboxID != s.sandboxID {
		if target.Scope != metadata.MemoryScopePlatform {
			return ErrAccessDenied
		}
	}

	return s.store.LinkMemories(ctx, metadata.AgentMemoryLink{
		SourceMemoryID: sourceID,
		TargetMemoryID: targetID,
		LinkType:       linkType,
	})
}

// Archive soft-deletes a memory. Only allowed for sandbox-scoped memories.
func (s *SDK) Archive(ctx context.Context, memoryID string) error {
	memory, err := s.store.Memory(ctx, memoryID)
	if err != nil {
		return err
	}
	if memory.SandboxID == nil || *memory.SandboxID != s.sandboxID {
		return ErrAccessDenied
	}
	return s.store.ArchiveMemory(ctx, memoryID)
}

// Session History

// GetSessionHistory returns all sessions for this sandbox, newest first.
func (s *SDK) GetSessionHistory(ctx context.Context) ([]metadata.AgentSession, error) {
	return s.store.SessionsBySandbox(ctx, s.sandboxID)
}

// LoadPreviousSessionContext retrieves working memory from the most recent completed session.
// Returns nil if no previous sessions exist.
func (s *SDK) LoadPreviousSessionContext(ctx context.Context) (json.RawMessage, error) {
	sessions, err := s.store.SessionsBySandbox(ctx, s.sandboxID)
	if err != nil {
		return nil, err
	}
	for _, session := range sessions {
		if session.State == "completed" && len(session.WorkingMemory) > 0 {
			return session.WorkingMemory, nil
		}
	}
	return nil, nil
}
