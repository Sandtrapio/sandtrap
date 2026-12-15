package main

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A throwaway value used only inside tests; it is not a real credential.
const testSecret = "test-only-secret-not-real"

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func status(t *testing.T, h http.Handler, auth bool) int {
	t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/status", nil)
	if auth {
		req.SetBasicAuth("anyone", testSecret)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestSwitchOnWithoutSecretRefusesToStart(t *testing.T) {
	var logs bytes.Buffer
	for _, on := range []string{"1", "true", "yes", "on", "anything"} { // only "" and "0" turn it off: fail closed
		h, err := newHandler(env(map[string]string{"PORTAL_MOCK": "1", "PORTAL_REQUIRE_SHARED_SECRET": on}), log.New(&logs, "", 0))
		if err == nil || h != nil {
			t.Errorf("switch=%q: want a startup error and no handler", on)
		}
	}
}

func TestSwitchOffAndNoSecretStaysOpen(t *testing.T) {
	var logs bytes.Buffer
	for _, off := range []string{"", "0"} {
		h, err := newHandler(env(map[string]string{"PORTAL_MOCK": "1", "PORTAL_REQUIRE_SHARED_SECRET": off}), log.New(&logs, "", 0))
		if err != nil {
			t.Fatal(err)
		}
		if got := status(t, h, false); got != 200 {
			t.Errorf("switch=%q: code=%d, want 200 (local run stays open)", off, got)
		}
	}
	if !strings.Contains(logs.String(), "OPEN") {
		t.Errorf("an open portal must say so in the startup log: %q", logs.String())
	}
}

func TestSecretGatesAndIsNeverLogged(t *testing.T) {
	var logs bytes.Buffer
	h, err := newHandler(env(map[string]string{"PORTAL_MOCK": "1", "PORTAL_REQUIRE_SHARED_SECRET": "1", "PORTAL_SHARED_SECRET": testSecret}), log.New(&logs, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	if status(t, h, false) != 401 || status(t, h, true) != 200 {
		t.Fatal("the secret must gate the portal")
	}
	if strings.Contains(logs.String(), testSecret) || !strings.Contains(logs.String(), "shared-secret") {
		t.Errorf("startup log: %q", logs.String())
	}
}

func TestStartupErrorDoesNotEchoTheSecret(t *testing.T) {
	// Real mode with a secret but no controller: the error must not carry the secret.
	_, err := newHandler(env(map[string]string{"PORTAL_SHARED_SECRET": testSecret}), log.New(&bytes.Buffer{}, "", 0))
	if err == nil || strings.Contains(err.Error(), testSecret) {
		t.Fatalf("err=%v", err)
	}
}
