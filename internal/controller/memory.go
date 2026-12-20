package controller

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sandtrap/platform/internal/agentmemory"
	"github.com/sandtrap/platform/internal/metadata"
)

// MemoryStore defines the storage operations required for agent memory.
type MemoryStore interface {
	agentmemory.Store
	Sandbox(ctx context.Context, id string) (metadata.Sandbox, error)
}

// MemoryHandler exposes agent memory operations via HTTP.
// All operations are scoped to a sandbox and actor.
type MemoryHandler struct {
	Store    MemoryStore
	Embedder agentmemory.EmbeddingService
	Logf     func(string, ...any)
}

func (h MemoryHandler) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/sandboxes/{id}/agent/sessions", h.startSession)
	mux.HandleFunc("GET /api/v1/sandboxes/{id}/agent/sessions", h.listSessions)
	mux.HandleFunc("GET /api/v1/sandboxes/{id}/agent/sessions/active", h.getActiveSession)
	mux.HandleFunc("PUT /api/v1/sandboxes/{id}/agent/sessions/{sessionId}/memory", h.updateWorkingMemory)
	mux.HandleFunc("POST /api/v1/sandboxes/{id}/agent/sessions/{sessionId}/end", h.endSession)

	mux.HandleFunc("POST /api/v1/sandboxes/{id}/agent/memories", h.storeMemory)
	mux.HandleFunc("GET /api/v1/sandboxes/{id}/agent/memories", h.queryMemories)
	mux.HandleFunc("GET /api/v1/sandboxes/{id}/agent/memories/{memoryId}", h.getMemory)
	mux.HandleFunc("POST /api/v1/sandboxes/{id}/agent/memories/{memoryId}/promote", h.promoteMemory)
	mux.HandleFunc("DELETE /api/v1/sandboxes/{id}/agent/memories/{memoryId}", h.archiveMemory)

	mux.HandleFunc("POST /api/v1/sandboxes/{id}/agent/memories/search", h.searchSimilar)

	mux.HandleFunc("POST /api/v1/agent/memories", h.storePlatformMemory)
	mux.HandleFunc("GET /api/v1/agent/memories", h.queryPlatformMemories)
}

func (h MemoryHandler) sdk(sandboxID, actorID string) *agentmemory.SDK {
	sdk := agentmemory.New(h.Store, sandboxID, actorID)
	if h.Embedder != nil {
		sdk = sdk.WithEmbedder(h.Embedder)
	}
	return sdk
}

func (h MemoryHandler) verifyOwnership(w http.ResponseWriter, r *http.Request, sandboxID, actorID string) bool {
	if h.Store == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "controller_unavailable", "memory store unavailable")
		return false
	}
	sandbox, err := h.Store.Sandbox(r.Context(), sandboxID)
	if errors.Is(err, metadata.ErrNotFound) {
		writeAPIError(w, http.StatusNotFound, "sandbox_not_found", "sandbox was not found")
		return false
	}
	if err != nil {
		h.logError("verify ownership", err)
		writeAPIError(w, http.StatusInternalServerError, "internal_error", "failed to verify sandbox ownership")
		return false
	}
	if sandbox.OwnerID != actorID {
		writeAPIError(w, http.StatusForbidden, "sandbox_forbidden", "sandbox belongs to another owner")
		return false
	}
	return true
}

// Session endpoints

func (h MemoryHandler) startSession(w http.ResponseWriter, r *http.Request) {
	actorID, ok := requestActor(w, r)
	if !ok {
		return
	}
	sandboxID := r.PathValue("id")
	if !h.verifyOwnership(w, r, sandboxID, actorID) {
		return
	}

	var input struct {
		TriggerContext json.RawMessage `json:"trigger_context,omitempty"`
	}
	if err := decodeRequest(w, r, &input); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	sdk := h.sdk(sandboxID, actorID)
	session, resumed, err := sdk.GetOrStartSession(r.Context(), input.TriggerContext)
	if err != nil {
		h.handleMemoryError(w, err)
		return
	}

	status := http.StatusCreated
	if resumed {
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]any{"session": session, "resumed": resumed})
}

func (h MemoryHandler) listSessions(w http.ResponseWriter, r *http.Request) {
	actorID, ok := requestActor(w, r)
	if !ok {
		return
	}
	sandboxID := r.PathValue("id")
	if !h.verifyOwnership(w, r, sandboxID, actorID) {
		return
	}

	sdk := h.sdk(sandboxID, actorID)
	sessions, err := sdk.GetSessionHistory(r.Context())
	if err != nil {
		h.handleMemoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

func (h MemoryHandler) getActiveSession(w http.ResponseWriter, r *http.Request) {
	actorID, ok := requestActor(w, r)
	if !ok {
		return
	}
	sandboxID := r.PathValue("id")
	if !h.verifyOwnership(w, r, sandboxID, actorID) {
		return
	}

	sdk := h.sdk(sandboxID, actorID)
	session, err := sdk.ResumeSession(r.Context())
	if errors.Is(err, agentmemory.ErrNoActiveSession) {
		writeJSON(w, http.StatusOK, map[string]any{"session": nil})
		return
	}
	if err != nil {
		h.handleMemoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": session})
}

func (h MemoryHandler) updateWorkingMemory(w http.ResponseWriter, r *http.Request) {
	actorID, ok := requestActor(w, r)
	if !ok {
		return
	}
	sandboxID := r.PathValue("id")
	if !h.verifyOwnership(w, r, sandboxID, actorID) {
		return
	}

	var input struct {
		WorkingMemory json.RawMessage `json:"working_memory"`
	}
	if err := decodeRequest(w, r, &input); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	sdk := h.sdk(sandboxID, actorID)
	sessionID := r.PathValue("sessionId")
	if err := sdk.UpdateWorkingMemory(r.Context(), sessionID, input.WorkingMemory); err != nil {
		h.handleMemoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"updated": true})
}

func (h MemoryHandler) endSession(w http.ResponseWriter, r *http.Request) {
	actorID, ok := requestActor(w, r)
	if !ok {
		return
	}
	sandboxID := r.PathValue("id")
	if !h.verifyOwnership(w, r, sandboxID, actorID) {
		return
	}

	var input struct {
		State string `json:"state,omitempty"`
	}
	if err := decodeRequest(w, r, &input); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if input.State == "" {
		input.State = "completed"
	}

	sdk := h.sdk(sandboxID, actorID)
	sessionID := r.PathValue("sessionId")
	if err := sdk.EndSession(r.Context(), sessionID, input.State); err != nil {
		h.handleMemoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ended": true})
}

// Memory endpoints

func (h MemoryHandler) storeMemory(w http.ResponseWriter, r *http.Request) {
	actorID, ok := requestActor(w, r)
	if !ok {
		return
	}
	sandboxID := r.PathValue("id")
	if !h.verifyOwnership(w, r, sandboxID, actorID) {
		return
	}

	var input struct {
		SessionID       *string  `json:"session_id,omitempty"`
		Domain          string   `json:"domain"`
		MemoryType      string   `json:"memory_type"`
		Title           string   `json:"title"`
		Content         string   `json:"content"`
		Tags            []string `json:"tags,omitempty"`
		ImportanceScore float64  `json:"importance_score,omitempty"`
		ExpiresIn       string   `json:"expires_in,omitempty"`
		GenerateEmbed   bool     `json:"generate_embed,omitempty"`
	}
	if err := decodeRequest(w, r, &input); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	if input.Domain == "" || input.MemoryType == "" || input.Title == "" || input.Content == "" {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "domain, memory_type, title, and content are required")
		return
	}

	var expiresAt *time.Time
	if input.ExpiresIn != "" {
		d, err := time.ParseDuration(input.ExpiresIn)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request", "expires_in must be a valid duration")
			return
		}
		t := time.Now().Add(d)
		expiresAt = &t
	}

	sdk := h.sdk(sandboxID, actorID)
	memory, err := sdk.StoreMemory(r.Context(), agentmemory.StoreMemoryOptions{
		SessionID:       input.SessionID,
		Domain:          metadata.MemoryDomain(input.Domain),
		MemoryType:      metadata.MemoryType(input.MemoryType),
		Title:           input.Title,
		Content:         input.Content,
		Tags:            input.Tags,
		ImportanceScore: input.ImportanceScore,
		ExpiresAt:       expiresAt,
		GenerateEmbed:   input.GenerateEmbed,
	})
	if err != nil {
		h.handleMemoryError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"memory": memory})
}

func (h MemoryHandler) queryMemories(w http.ResponseWriter, r *http.Request) {
	actorID, ok := requestActor(w, r)
	if !ok {
		return
	}
	sandboxID := r.PathValue("id")
	if !h.verifyOwnership(w, r, sandboxID, actorID) {
		return
	}

	query := r.URL.Query()
	opts := agentmemory.RecallOptions{
		IncludePlatform: query.Get("include_platform") == "true",
	}

	if v := query.Get("session_id"); v != "" {
		opts.SessionID = &v
	}
	if v := query.Get("domain"); v != "" {
		d := metadata.MemoryDomain(v)
		opts.Domain = &d
	}
	if v := query.Get("memory_type"); v != "" {
		t := metadata.MemoryType(v)
		opts.MemoryType = &t
	}
	if v := query.Get("tags"); v != "" {
		opts.Tags = splitTags(v)
	}
	if v := query.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			opts.Limit = n
		}
	}

	sdk := h.sdk(sandboxID, actorID)
	memories, err := sdk.Recall(r.Context(), opts)
	if err != nil {
		h.handleMemoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"memories": memories})
}

func (h MemoryHandler) getMemory(w http.ResponseWriter, r *http.Request) {
	actorID, ok := requestActor(w, r)
	if !ok {
		return
	}
	sandboxID := r.PathValue("id")
	if !h.verifyOwnership(w, r, sandboxID, actorID) {
		return
	}

	memoryID := r.PathValue("memoryId")
	memory, err := h.Store.Memory(r.Context(), memoryID)
	if errors.Is(err, metadata.ErrNotFound) {
		writeAPIError(w, http.StatusNotFound, "memory_not_found", "memory was not found")
		return
	}
	if err != nil {
		h.handleMemoryError(w, err)
		return
	}

	if memory.SandboxID != nil && *memory.SandboxID != sandboxID {
		writeAPIError(w, http.StatusForbidden, "access_denied", "memory belongs to another sandbox")
		return
	}

	_ = h.Store.TouchMemory(r.Context(), memoryID)
	writeJSON(w, http.StatusOK, map[string]any{"memory": memory})
}

func (h MemoryHandler) promoteMemory(w http.ResponseWriter, r *http.Request) {
	actorID, ok := requestActor(w, r)
	if !ok {
		return
	}
	sandboxID := r.PathValue("id")
	if !h.verifyOwnership(w, r, sandboxID, actorID) {
		return
	}

	sdk := h.sdk(sandboxID, actorID)
	memoryID := r.PathValue("memoryId")
	if err := sdk.PromoteMemory(r.Context(), memoryID); err != nil {
		h.handleMemoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"promoted": true})
}

func (h MemoryHandler) archiveMemory(w http.ResponseWriter, r *http.Request) {
	actorID, ok := requestActor(w, r)
	if !ok {
		return
	}
	sandboxID := r.PathValue("id")
	if !h.verifyOwnership(w, r, sandboxID, actorID) {
		return
	}

	sdk := h.sdk(sandboxID, actorID)
	memoryID := r.PathValue("memoryId")
	if err := sdk.Archive(r.Context(), memoryID); err != nil {
		h.handleMemoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"archived": true})
}

func (h MemoryHandler) searchSimilar(w http.ResponseWriter, r *http.Request) {
	actorID, ok := requestActor(w, r)
	if !ok {
		return
	}
	sandboxID := r.PathValue("id")
	if !h.verifyOwnership(w, r, sandboxID, actorID) {
		return
	}

	var input struct {
		Query           string  `json:"query"`
		Domain          string  `json:"domain,omitempty"`
		MinSimilarity   float64 `json:"min_similarity,omitempty"`
		IncludePlatform bool    `json:"include_platform,omitempty"`
		Limit           int     `json:"limit,omitempty"`
	}
	if err := decodeRequest(w, r, &input); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if input.Query == "" {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "query is required")
		return
	}

	opts := agentmemory.SearchSimilarOptions{
		Query:           input.Query,
		MinSimilarity:   input.MinSimilarity,
		IncludePlatform: input.IncludePlatform,
		Limit:           input.Limit,
	}
	if input.Domain != "" {
		d := metadata.MemoryDomain(input.Domain)
		opts.Domain = &d
	}

	sdk := h.sdk(sandboxID, actorID)
	memories, err := sdk.SearchSimilar(r.Context(), opts)
	if errors.Is(err, agentmemory.ErrEmbeddingRequired) {
		writeAPIError(w, http.StatusServiceUnavailable, "embedding_unavailable", "embedding service is not configured")
		return
	}
	if err != nil {
		h.handleMemoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"memories": memories})
}

// Platform-scoped memory endpoints (not sandbox-specific)

func (h MemoryHandler) storePlatformMemory(w http.ResponseWriter, r *http.Request) {
	actorID, ok := requestActor(w, r)
	if !ok {
		return
	}
	if h.Store == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "controller_unavailable", "memory store unavailable")
		return
	}

	var input struct {
		Domain          string   `json:"domain"`
		MemoryType      string   `json:"memory_type"`
		Title           string   `json:"title"`
		Content         string   `json:"content"`
		Tags            []string `json:"tags,omitempty"`
		ImportanceScore float64  `json:"importance_score,omitempty"`
		ExpiresIn       string   `json:"expires_in,omitempty"`
		GenerateEmbed   bool     `json:"generate_embed,omitempty"`
	}
	if err := decodeRequest(w, r, &input); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	if input.Domain == "" || input.MemoryType == "" || input.Title == "" || input.Content == "" {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "domain, memory_type, title, and content are required")
		return
	}

	var expiresAt *time.Time
	if input.ExpiresIn != "" {
		d, err := time.ParseDuration(input.ExpiresIn)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request", "expires_in must be a valid duration")
			return
		}
		t := time.Now().Add(d)
		expiresAt = &t
	}

	sdk := agentmemory.New(h.Store, "", actorID)
	if h.Embedder != nil {
		sdk = sdk.WithEmbedder(h.Embedder)
	}

	memory, err := sdk.StorePlatformMemory(r.Context(), agentmemory.StorePlatformMemoryOptions{
		Domain:          metadata.MemoryDomain(input.Domain),
		MemoryType:      metadata.MemoryType(input.MemoryType),
		Title:           input.Title,
		Content:         input.Content,
		Tags:            input.Tags,
		ImportanceScore: input.ImportanceScore,
		ExpiresAt:       expiresAt,
		GenerateEmbed:   input.GenerateEmbed,
	})
	if err != nil {
		h.handleMemoryError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"memory": memory})
}

func (h MemoryHandler) queryPlatformMemories(w http.ResponseWriter, r *http.Request) {
	actorID, ok := requestActor(w, r)
	if !ok {
		return
	}
	if h.Store == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "controller_unavailable", "memory store unavailable")
		return
	}

	query := r.URL.Query()
	scope := metadata.MemoryScopePlatform
	memQuery := metadata.MemoryQuery{
		Scope: &scope,
		Limit: 50,
	}

	if v := query.Get("domain"); v != "" {
		d := metadata.MemoryDomain(v)
		memQuery.Domain = &d
	}
	if v := query.Get("memory_type"); v != "" {
		t := metadata.MemoryType(v)
		memQuery.MemoryType = &t
	}
	if v := query.Get("tags"); v != "" {
		memQuery.Tags = splitTags(v)
	}
	if v := query.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			memQuery.Limit = n
		}
	}
	if v := query.Get("actor_id"); v != "" {
		memQuery.ActorID = &actorID
	}

	memories, err := h.Store.QueryMemories(r.Context(), memQuery)
	if err != nil {
		h.handleMemoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"memories": memories})
}

func (h MemoryHandler) handleMemoryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, metadata.ErrNotFound):
		writeAPIError(w, http.StatusNotFound, "not_found", "resource was not found")
	case errors.Is(err, agentmemory.ErrAccessDenied):
		writeAPIError(w, http.StatusForbidden, "access_denied", "access to this resource is denied")
	case errors.Is(err, agentmemory.ErrNoActiveSession):
		writeAPIError(w, http.StatusNotFound, "no_active_session", "no active session found")
	case errors.Is(err, agentmemory.ErrSessionExists):
		writeAPIError(w, http.StatusConflict, "session_exists", "an active session already exists")
	case errors.Is(err, agentmemory.ErrInvalidScope):
		writeAPIError(w, http.StatusBadRequest, "invalid_scope", "invalid scope transition")
	case errors.Is(err, agentmemory.ErrEmbeddingRequired):
		writeAPIError(w, http.StatusServiceUnavailable, "embedding_unavailable", "embedding service is not configured")
	default:
		h.logError("memory API error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal_error", "memory operation failed")
	}
}

func (h MemoryHandler) logError(context string, err error) {
	logger := h.Logf
	if logger == nil {
		logger = log.Printf
	}
	logger("%s: %v", context, err)
}

func splitTags(s string) []string {
	if s == "" {
		return nil
	}
	var tags []string
	for _, t := range strings.Split(s, ",") {
		t = strings.TrimSpace(t)
		if t != "" {
			tags = append(tags, t)
		}
	}
	return tags
}
