package controller

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sandtrap/platform/internal/metadata"
)

func TestSandboxHandlerListReturnsOwnerSandboxes(t *testing.T) {
	repository := newSandboxRepositoryFake()
	repository.sandboxes["sbx-1"] = metadata.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1", State: "running"}
	repository.sandboxes["sbx-2"] = metadata.Sandbox{ID: "sbx-2", OwnerID: "owner-2", Namespace: "sbx-2", State: "running"}
	service := testSandboxService(repository, &namespaceManagerFake{})
	mux := http.NewServeMux()
	SandboxHandler{Service: &service}.Register(mux)

	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/sandboxes", nil)
	request.Header.Set(actorHeader, "owner-1")
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"sbx-1"`) || strings.Contains(response.Body.String(), `"sbx-2"`) {
		t.Fatalf("response = %s", response.Body.String())
	}
}

func TestSandboxHandlerInspectReturnsSandboxView(t *testing.T) {
	repository := newSandboxRepositoryFake()
	repository.sandboxes["sbx-1"] = metadata.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1", State: "running"}
	service := testSandboxService(repository, &namespaceManagerFake{})
	mux := http.NewServeMux()
	SandboxHandler{Service: &service}.Register(mux)

	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/sandboxes/sbx-1", nil)
	request.Header.Set(actorHeader, "owner-1")
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)

	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"owner_id":"owner-1"`) {
		t.Fatalf("status = %d body=%s", response.Code, response.Body.String())
	}
}

func TestSandboxHandlerInspectMapsForbiddenAndNotFound(t *testing.T) {
	repository := newSandboxRepositoryFake()
	repository.sandboxes["sbx-1"] = metadata.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1", State: "running"}
	service := testSandboxService(repository, &namespaceManagerFake{})
	mux := http.NewServeMux()
	SandboxHandler{Service: &service}.Register(mux)

	forbidden := httptest.NewRecorder()
	reqForbidden := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/sandboxes/sbx-1", nil)
	reqForbidden.Header.Set(actorHeader, "owner-2")
	mux.ServeHTTP(forbidden, reqForbidden)
	if forbidden.Code != http.StatusForbidden || !strings.Contains(forbidden.Body.String(), "sandbox_forbidden") {
		t.Fatalf("forbidden = %d %s", forbidden.Code, forbidden.Body.String())
	}

	notFound := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/sandboxes/missing", nil)
	req.Header.Set(actorHeader, "owner-1")
	mux.ServeHTTP(notFound, req)
	if notFound.Code != http.StatusNotFound || !strings.Contains(notFound.Body.String(), "sandbox_not_found") {
		t.Fatalf("not found = %d %s", notFound.Code, notFound.Body.String())
	}
}

func TestSandboxHandlerDestroyRequiresIdempotencyKey(t *testing.T) {
	repository := newSandboxRepositoryFake()
	repository.sandboxes["sbx-1"] = metadata.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1", State: "running"}
	service := testSandboxService(repository, &namespaceManagerFake{})
	mux := http.NewServeMux()
	SandboxHandler{Service: &service}.Register(mux)

	request := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v1/sandboxes/sbx-1", nil)
	request.Header.Set(actorHeader, "owner-1")
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)

	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "Idempotency-Key") {
		t.Fatalf("destroy without key = %d %s", response.Code, response.Body.String())
	}
}

func TestSandboxHandlerDestroyTearsDownSandbox(t *testing.T) {
	repository := newSandboxRepositoryFake()
	repository.sandboxes["sbx-1"] = metadata.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1", State: "running"}
	namespaces := &namespaceManagerFake{}
	service := testSandboxService(repository, namespaces)
	mux := http.NewServeMux()
	SandboxHandler{Service: &service}.Register(mux)

	request := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v1/sandboxes/sbx-1", nil)
	request.Header.Set(actorHeader, "owner-1")
	request.Header.Set("Idempotency-Key", "destroy-1")
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)

	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"state":"torn_down"`) {
		t.Fatalf("destroy = %d %s", response.Code, response.Body.String())
	}
	if len(namespaces.deleted) != 1 {
		t.Fatalf("expected one namespace delete, got %d", len(namespaces.deleted))
	}
}

func TestSandboxHandlerCreateReplayReturnsOK(t *testing.T) {
	repository := newSandboxRepositoryFake()
	repository.sandboxes["sbx-1"] = metadata.Sandbox{ID: "sbx-1", OwnerID: "owner-1", Namespace: "sbx-1", State: "running"}
	service := testSandboxService(repository, &namespaceManagerFake{})
	mux := http.NewServeMux()
	SandboxHandler{Service: &service}.Register(mux)

	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/sandboxes", bytes.NewBufferString(`{"id":"sbx-1"}`))
	request.Header.Set(actorHeader, "owner-1")
	request.Header.Set("Idempotency-Key", "request-1")
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("replay create status = %d body=%s", response.Code, response.Body.String())
	}
}

func TestSandboxHandlerHandleErrorMapping(t *testing.T) {
	handler := SandboxHandler{Logf: func(string, ...any) {}}
	for _, tc := range []struct {
		name string
		err  error
		want int
		code string
	}{
		{"invalid", ErrInvalid, http.StatusBadRequest, "invalid_request"},
		{"not found", metadata.ErrNotFound, http.StatusNotFound, "sandbox_not_found"},
		{"forbidden", ErrForbidden, http.StatusForbidden, "sandbox_forbidden"},
		{"conflict", ErrConflict, http.StatusConflict, "lifecycle_conflict"},
		{"internal", errors.New("boom"), http.StatusInternalServerError, "internal_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.handleError(response, tc.err)
			if response.Code != tc.want || !strings.Contains(response.Body.String(), tc.code) {
				t.Fatalf("status = %d body=%s", response.Code, response.Body.String())
			}
		})
	}
}

func TestDecodeRequestRejectsUnknownFieldsAndDoubleObjects(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"unknown field", `{"id":"sbx-1","extra":true}`},
		{"double object", `{"id":"sbx-1"}{"id":"sbx-2"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			var input struct {
				ID string `json:"id"`
			}
			err := decodeRequest(response, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(tc.body)), &input)
			if err == nil {
				t.Fatal("expected decode error")
			}
		})
	}
}

func TestDecodeRequestAcceptsSingleObject(t *testing.T) {
	response := httptest.NewRecorder()
	var input struct {
		ID string `json:"id"`
	}
	err := decodeRequest(response, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(`{"id":"sbx-1"}`)), &input)
	if err != nil || input.ID != "sbx-1" {
		t.Fatalf("decode = %v input=%#v", err, input)
	}
}

func TestDecodeRequestRejectsOversizedBody(t *testing.T) {
	response := httptest.NewRecorder()
	large := strings.Repeat("a", 1<<20+1)
	var input struct {
		ID string `json:"id"`
	}
	err := decodeRequest(response, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(`{"id":"`+large+`"}`)), &input)
	if err == nil {
		t.Fatal("expected oversize decode error")
	}
}

func TestWriteAPIErrorShape(t *testing.T) {
	response := httptest.NewRecorder()
	writeAPIError(response, http.StatusConflict, "lifecycle_conflict", "conflict details")
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Error.Code != "lifecycle_conflict" || envelope.Error.Message != "conflict details" {
		t.Fatalf("envelope = %#v", envelope)
	}
}
