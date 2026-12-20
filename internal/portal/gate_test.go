package portal

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A throwaway value used only inside tests; it is not a real credential.
const testSecret = "test-only-secret-not-real"

func gated(t *testing.T) http.Handler {
	t.Helper()
	return newPortal(t, Config{Mock: true, UI: ui, SharedSecret: testSecret})
}

func basic(user, pass string) map[string]string {
	return map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))}
}

func TestGateRejectsMissingCredentialWithoutLeakingContent(t *testing.T) {
	h := gated(t)
	for _, p := range []string{"/", "/some/deep/path", "/assets/app.js", "/api/status", "/api/status?scenario=degraded", "/api/unknown", "/healthz/", "/healthz/../api/status"} {
		rec := get(t, h, p, nil)
		if rec.Code != 401 {
			t.Errorf("%s: code=%d, want 401", p, rec.Code)
		}
		if !strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Basic ") {
			t.Errorf("%s: WWW-Authenticate=%q", p, rec.Header().Get("WWW-Authenticate"))
		}
		body := rec.Body.String()
		if strings.Contains(body, "<title>") || strings.Contains(body, "console.log") || strings.Contains(body, `"status"`) || strings.Contains(body, "checks") {
			t.Errorf("%s: 401 body leaks content: %q", p, body)
		}
		if rec.Header().Get("X-Sandtrap-Mock") != "" {
			t.Errorf("%s: 401 carries mock header: %v", p, rec.Header())
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: Cache-Control=%q", p, rec.Header().Get("Cache-Control"))
		}
	}
}

func TestGateRejectsWrongOrMalformedCredentials(t *testing.T) {
	h := gated(t)
	cases := map[string]map[string]string{
		"wrong password":         basic("anyone", "wrong"),
		"empty password":         basic("anyone", ""),
		"prefix of the secret":   basic("anyone", testSecret[:len(testSecret)-1]),
		"secret plus extra":      basic("anyone", testSecret+"x"),
		"secret as the user":     basic(testSecret, ""),
		"bearer scheme":          {"Authorization": "Bearer " + testSecret},
		"basic, not base64":      {"Authorization": "Basic !!!"},
		"basic, no colon":        {"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(testSecret))},
		"scheme only":            {"Authorization": "Basic"},
		"secret in query only":   nil,
		"secret in other header": {"X-Password": testSecret},
	}
	for name, hdr := range cases {
		target := "/api/status"
		if name == "secret in query only" {
			target += "?password=" + testSecret
		}
		rec := get(t, h, target, hdr)
		if rec.Code != 401 || strings.Contains(rec.Body.String(), `"status"`) {
			t.Errorf("%s: code=%d body=%q", name, rec.Code, rec.Body)
		}
	}
}

func TestGateAcceptsAnyUsernameWithTheSecret(t *testing.T) {
	h := gated(t)
	for _, user := range []string{"", "anyone", "ünï"} {
		rec := get(t, h, "/api/status", basic(user, testSecret))
		if rec.Code != 200 || rec.Header().Get("X-Sandtrap-Mock") != "1" {
			t.Errorf("user %q: code=%d mock=%q", user, rec.Code, rec.Header().Get("X-Sandtrap-Mock"))
		}
	}
	// A secret that itself contains a colon must still work: only the first colon splits.
	h2 := newPortal(t, Config{Mock: true, UI: ui, SharedSecret: "a:b:c"})
	if rec := get(t, h2, "/", basic("u", "a:b:c")); rec.Code != 200 {
		t.Errorf("colon in secret: code=%d", rec.Code)
	}
	for _, p := range []string{"/", "/some/deep/path", "/assets/app.js"} {
		rec := get(t, h, p, basic("anyone", testSecret))
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "portal") && !strings.Contains(rec.Body.String(), "console.log") {
			t.Errorf("%s with credential: code=%d body=%q", p, rec.Code, rec.Body)
		}
	}
}

func TestGateKeepsSecurityHeadersOnRefusals(t *testing.T) {
	hd := get(t, gated(t), "/", nil).Header()
	if hd.Get("Content-Security-Policy") != csp || hd.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("headers: %v", hd)
	}
}

func TestHealthzStaysOpenAndCarriesNoData(t *testing.T) {
	h := gated(t)
	rec := get(t, h, "/healthz", nil)
	if rec.Code != 200 || rec.Body.String() != "ok\n" {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
	if rec.Header().Get("X-Sandtrap-Mock") != "" {
		t.Fatalf("healthz must not say anything about mode: %v", rec.Header())
	}
}

func TestGatedAssetsAreNotMarkedPublic(t *testing.T) {
	// "public" lets a shared cache store a response to an authenticated request.
	rec := get(t, gated(t), "/assets/app.js", basic("u", testSecret))
	cc := rec.Header().Get("Cache-Control")
	if strings.Contains(cc, "public") || !strings.Contains(cc, "private") {
		t.Fatalf("Cache-Control=%q", cc)
	}
	// The open (local) mode is unchanged.
	open := get(t, newPortal(t, Config{Mock: true, UI: ui}), "/assets/app.js", nil)
	if !strings.Contains(open.Header().Get("Cache-Control"), "public") {
		t.Fatalf("open mode Cache-Control=%q", open.Header().Get("Cache-Control"))
	}
}

func TestWithoutASecretThePortalStaysOpen(t *testing.T) {
	h := newPortal(t, Config{Mock: true, UI: ui})
	for _, p := range []string{"/", "/api/status"} {
		if rec := get(t, h, p, nil); rec.Code != 200 || rec.Header().Get("WWW-Authenticate") != "" {
			t.Errorf("%s: code=%d", p, rec.Code)
		}
	}
}

func TestRequiredSecretMissingFailsClosed(t *testing.T) {
	for _, secret := range []string{"", "   ", "\n"} {
		for _, mock := range []bool{true, false} {
			cfg := Config{Mock: mock, ControllerURL: "http://c", ActorID: "p", UI: ui, RequireSharedSecret: true, SharedSecret: secret}
			h, err := New(cfg)
			if err == nil || h != nil {
				t.Errorf("mock=%v secret=%q: New must refuse to build a handler", mock, secret)
			}
			if err != nil && strings.Contains(err.Error(), secret) && strings.TrimSpace(secret) != "" {
				t.Errorf("error echoes the secret: %v", err)
			}
		}
	}
	// Required and present: serves, and gates.
	h := newPortal(t, Config{Mock: true, UI: ui, RequireSharedSecret: true, SharedSecret: testSecret})
	if rec := get(t, h, "/", nil); rec.Code != 401 {
		t.Fatalf("code=%d", rec.Code)
	}
}

func TestGateIsNotBypassedByMethod(t *testing.T) {
	h := gated(t)
	for _, m := range []string{http.MethodPost, http.MethodHead, http.MethodOptions, http.MethodDelete} {
		req := httptest.NewRequestWithContext(context.Background(), m, "/api/status", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 401 {
			t.Errorf("%s: code=%d", m, rec.Code)
		}
	}
}

func TestBlankSecretIsAConfigurationError(t *testing.T) {
	// A secret that is only whitespace is a paste mistake, not a password: never serve with it,
	// whether or not the switch is on.
	for _, req := range []bool{true, false} {
		if h, err := New(Config{Mock: true, UI: ui, SharedSecret: " \n", RequireSharedSecret: req}); err == nil || h != nil {
			t.Errorf("require=%v: a blank secret must be rejected", req)
		}
	}
}
