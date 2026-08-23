package controller

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/sandtrap/platform/internal/metadata"
)

const actorHeader = "X-Sandtrap-Actor-ID"

type SandboxHandler struct {
	Service *SandboxService
	Logf    func(string, ...any)
}

func (h SandboxHandler) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/sandboxes", h.create)
	mux.HandleFunc("GET /api/v1/sandboxes", h.list)
	mux.HandleFunc("GET /api/v1/sandboxes/{id}", h.inspect)
	mux.HandleFunc("DELETE /api/v1/sandboxes/{id}", h.destroy)
	mux.HandleFunc("POST /api/v1/sandboxes/{id}/telemetry/query", h.queryTelemetry)
	mux.HandleFunc("POST /api/v1/sandboxes/{id}/resources", h.provisionResource)
}

func (h SandboxHandler) create(w http.ResponseWriter, request *http.Request) {
	if h.Service == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "controller_unavailable", "sandbox lifecycle dependencies are unavailable")
		return
	}
	actorID, ok := requestActor(w, request)
	if !ok {
		return
	}
	var input struct {
		ID        string `json:"id"`
		Namespace string `json:"namespace,omitempty"`
	}
	if err := decodeRequest(w, request, &input); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	view, created, err := h.Service.Create(request.Context(), actorID, input.ID, input.Namespace, request.Header.Get("Idempotency-Key"))
	if err != nil {
		h.handleError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, view)
}

func (h SandboxHandler) list(w http.ResponseWriter, request *http.Request) {
	if h.Service == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "controller_unavailable", "sandbox lifecycle dependencies are unavailable")
		return
	}
	actorID, ok := requestActor(w, request)
	if !ok {
		return
	}
	sandboxes, err := h.Service.List(request.Context(), actorID)
	if err != nil {
		h.handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sandboxes": sandboxes})
}

func (h SandboxHandler) inspect(w http.ResponseWriter, request *http.Request) {
	if h.Service == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "controller_unavailable", "sandbox lifecycle dependencies are unavailable")
		return
	}
	actorID, ok := requestActor(w, request)
	if !ok {
		return
	}
	view, err := h.Service.Inspect(request.Context(), actorID, request.PathValue("id"))
	if err != nil {
		h.handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h SandboxHandler) destroy(w http.ResponseWriter, request *http.Request) {
	if h.Service == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "controller_unavailable", "sandbox lifecycle dependencies are unavailable")
		return
	}
	actorID, ok := requestActor(w, request)
	if !ok {
		return
	}
	view, err := h.Service.Destroy(request.Context(), actorID, request.PathValue("id"), request.Header.Get("Idempotency-Key"))
	if err != nil {
		h.handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h SandboxHandler) provisionResource(w http.ResponseWriter, request *http.Request) {
	if h.Service == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "controller_unavailable", "sandbox lifecycle dependencies are unavailable")
		return
	}
	actorID, ok := requestActor(w, request)
	if !ok {
		return
	}
	var input struct {
		Kind string `json:"kind"`
	}
	if err := decodeRequest(w, request, &input); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	view, created, err := h.Service.ProvisionResource(request.Context(), actorID, request.PathValue("id"), input.Kind, request.Header.Get("Idempotency-Key"))
	if err != nil {
		h.handleError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, view)
}

func (h SandboxHandler) handleError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalid):
		writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
	case errors.Is(err, metadata.ErrNotFound):
		writeAPIError(w, http.StatusNotFound, "sandbox_not_found", "sandbox was not found")
	case errors.Is(err, ErrForbidden):
		writeAPIError(w, http.StatusForbidden, "sandbox_forbidden", "sandbox belongs to another owner")
	case errors.Is(err, ErrConflict):
		writeAPIError(w, http.StatusConflict, "lifecycle_conflict", err.Error())
	default:
		logger := h.Logf
		if logger == nil {
			logger = log.Printf
		}
		logger("sandbox API error: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "internal_error", "sandbox operation failed")
	}
}

func requestActor(w http.ResponseWriter, request *http.Request) (string, bool) {
	actorID := strings.TrimSpace(request.Header.Get(actorHeader))
	if actorID == "" {
		writeAPIError(w, http.StatusUnauthorized, "actor_required", actorHeader+" is required")
		return "", false
	}
	return actorID, true
}

func decodeRequest(w http.ResponseWriter, request *http.Request, target any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, request.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("request body must be one valid JSON object: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain one JSON object")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeAPIError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}
