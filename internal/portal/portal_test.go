package portal

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sandtrap/platform/internal/platformstatus"
)

var ui = fstest.MapFS{
	"index.html":    {Data: []byte("<!doctype html><title>portal</title>")},
	"assets/app.js": {Data: []byte("console.log(1)")},
}

func get(t *testing.T, h http.Handler, target string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func newPortal(t *testing.T, cfg Config) http.Handler {
	t.Helper()
	h, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestMockServesFixtureAndMarksIt(t *testing.T) {
	h := newPortal(t, Config{Mock: true, UI: ui})
	rec := get(t, h, "/api/status", nil)
	if rec.Code != 200 || rec.Header().Get("X-Sandtrap-Mock") != "1" {
		t.Fatalf("code=%d mock header=%q", rec.Code, rec.Header().Get("X-Sandtrap-Mock"))
	}
	var rep platformstatus.Report
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil || rep.Status != platformstatus.Healthy || len(rep.Checks) == 0 {
		t.Fatalf("report=%+v err=%v", rep, err)
	}
	for _, sc := range []string{"degraded", "unhealthy"} {
		rec = get(t, h, "/api/status?scenario="+sc, nil)
		var r platformstatus.Report
		_ = json.Unmarshal(rec.Body.Bytes(), &r)
		if rec.Code != 200 || string(r.Status) != sc {
			t.Errorf("%s: code=%d status=%s", sc, rec.Code, r.Status)
		}
	}
	if rec = get(t, h, "/api/status?scenario=unreachable", nil); rec.Code != 502 {
		t.Errorf("unreachable code=%d", rec.Code)
	}
	if rec = get(t, h, "/api/status?scenario=nope", nil); rec.Code != 400 {
		t.Errorf("unknown scenario code=%d", rec.Code)
	}
}

func upstream(t *testing.T, status int, body string, calls *atomic.Int32, seen *http.Header) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if seen != nil {
			*seen = r.Header.Clone()
		}
		if r.URL.Path != "/api/v1/platform/status" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

const degraded = `{"status":"degraded","checked_at":"2026-12-12T10:00:00Z","controller_version":"v1","checks":[{"name":"backend.loki","status":"degraded","critical":false,"latency_ms":9,"message":"endpoint returned HTTP 503"}]}`

func TestProxyPassesReportThroughWithFixedActor(t *testing.T) {
	var calls atomic.Int32
	var seen http.Header
	up := upstream(t, 200, degraded, &calls, &seen)
	h := newPortal(t, Config{ControllerURL: up.URL, ActorID: "portal", UI: ui})
	// Inbound identity headers must not reach the controller.
	rec := get(t, h, "/api/status", map[string]string{"X-Sandtrap-Actor-ID": "attacker", "X-Sandtrap-Other": "x", "Authorization": "Bearer t"})
	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	var got, want platformstatus.Report
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	_ = json.Unmarshal([]byte(degraded), &want)
	if got.Status != want.Status || got.ControllerVersion != "v1" || len(got.Checks) != 1 || got.Checks[0] != want.Checks[0] || !got.CheckedAt.Equal(want.CheckedAt) {
		t.Fatalf("report changed: %+v", got)
	}
	if seen.Get("X-Sandtrap-Actor-ID") != "portal" || seen.Get("X-Sandtrap-Other") != "" || seen.Get("Authorization") != "" {
		t.Fatalf("upstream headers: %v", seen)
	}
	if rec.Header().Get("X-Sandtrap-Mock") != "" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("headers: %v", rec.Header())
	}
}

func TestNullChecksBecomeEmptyArray(t *testing.T) {
	var calls atomic.Int32
	up := upstream(t, 200, `{"status":"healthy","checked_at":"2026-12-12T10:00:00Z","controller_version":"v1","checks":null}`, &calls, nil)
	rec := get(t, newPortal(t, Config{ControllerURL: up.URL, ActorID: "p"}), "/api/status", nil)
	if !strings.Contains(rec.Body.String(), `"checks":[]`) {
		t.Fatalf("body=%s", rec.Body)
	}
}

func TestUpstreamFailuresAreDistinctJSONErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   int
		code   string
	}{
		{"bad status", 500, "boom", 502, "upstream_bad_status"},
		{"not json", 200, "<html>", 502, "upstream_invalid"},
		{"not a report", 200, `{}`, 502, "upstream_invalid"},
		{"too big", 200, strings.Repeat("a", maxUpstreamBody+10), 502, "upstream_invalid"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var calls atomic.Int32
			up := upstream(t, c.status, c.body, &calls, nil)
			rec := get(t, newPortal(t, Config{ControllerURL: up.URL, ActorID: "p"}), "/api/status", nil)
			var e map[string]string
			_ = json.Unmarshal(rec.Body.Bytes(), &e)
			if rec.Code != c.want || e["error"] != c.code {
				t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
			}
		})
	}
}

func TestUnreachableAndTimeout(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	rec := get(t, newPortal(t, Config{ControllerURL: url, ActorID: "p"}), "/api/status", nil)
	if rec.Code != 502 || !strings.Contains(rec.Body.String(), "upstream_unreachable") {
		t.Fatalf("unreachable: %d %s", rec.Code, rec.Body)
	}
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { time.Sleep(300 * time.Millisecond) }))
	t.Cleanup(slow.Close)
	rec = get(t, newPortal(t, Config{ControllerURL: slow.URL, ActorID: "p", UpstreamTimeout: 50 * time.Millisecond}), "/api/status", nil)
	if rec.Code != 504 || !strings.Contains(rec.Body.String(), "upstream_timeout") {
		t.Fatalf("timeout: %d %s", rec.Code, rec.Body)
	}
}

func TestCacheCoalescesAndExpires(t *testing.T) {
	var calls atomic.Int32
	up := upstream(t, 200, degraded, &calls, nil)
	now := time.Unix(1000, 0)
	h := newPortal(t, Config{ControllerURL: up.URL, ActorID: "p", CacheTTL: 10 * time.Second, Now: func() time.Time { return now }})
	get(t, h, "/api/status", nil)
	get(t, h, "/api/status", nil)
	if calls.Load() != 1 {
		t.Fatalf("calls=%d, want 1 within TTL", calls.Load())
	}
	now = now.Add(11 * time.Second)
	get(t, h, "/api/status", nil)
	if calls.Load() != 2 {
		t.Fatalf("calls=%d, want 2 after TTL", calls.Load())
	}
}

func TestErrorsAreNotCached(t *testing.T) {
	var calls atomic.Int32
	up := upstream(t, 500, "x", &calls, nil)
	h := newPortal(t, Config{ControllerURL: up.URL, ActorID: "p"})
	get(t, h, "/api/status", nil)
	get(t, h, "/api/status", nil)
	if calls.Load() != 2 {
		t.Fatalf("calls=%d, want 2", calls.Load())
	}
}

func TestHealthzDoesNotNeedController(t *testing.T) {
	h := newPortal(t, Config{ControllerURL: "http://127.0.0.1:1", ActorID: "p"})
	if rec := get(t, h, "/healthz", nil); rec.Code != 200 || rec.Body.String() != "ok\n" {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
}

func TestRoutesAndMethods(t *testing.T) {
	h := newPortal(t, Config{Mock: true, UI: ui})
	rec := get(t, h, "/api/unknown", nil)
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), `"error"`) || strings.Contains(rec.Body.String(), "<title>") {
		t.Fatalf("unknown api: %d %s", rec.Code, rec.Body)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/status", nil)
	post := httptest.NewRecorder()
	h.ServeHTTP(post, req)
	if post.Code != 405 {
		t.Fatalf("POST code=%d", post.Code)
	}
}

func TestUIServing(t *testing.T) {
	h := newPortal(t, Config{Mock: true, UI: ui})
	idx := get(t, h, "/", nil)
	if idx.Code != 200 || !strings.Contains(idx.Body.String(), "<title>portal</title>") || idx.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("index: %d %v", idx.Code, idx.Header())
	}
	if deep := get(t, h, "/some/deep/path", nil); deep.Code != 200 || !strings.Contains(deep.Body.String(), "<title>") {
		t.Fatalf("spa fallback: %d", deep.Code)
	}
	asset := get(t, h, "/assets/app.js", nil)
	if asset.Code != 200 || !strings.Contains(asset.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("asset: %d %v", asset.Code, asset.Header())
	}
	if miss := get(t, h, "/assets/missing.js", nil); miss.Code != 404 {
		t.Fatalf("missing asset served as %d", miss.Code)
	}
	for _, p := range []string{"/", "/api/status"} {
		hd := get(t, h, p, nil).Header()
		if hd.Get("Content-Security-Policy") != csp || hd.Get("X-Content-Type-Options") != "nosniff" || hd.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s security headers: %v", p, hd)
		}
	}
}

func TestUnbuiltUIFailsLoudly(t *testing.T) {
	for name, fsys := range map[string]fstest.MapFS{"nil-ish": nil, "gitkeep only": {".gitkeep": {}}} {
		h := newPortal(t, Config{Mock: true, UI: fsys})
		if rec := get(t, h, "/", nil); rec.Code != 503 {
			t.Errorf("%s: code=%d", name, rec.Code)
		}
	}
	h := newPortal(t, Config{Mock: true})
	if rec := get(t, h, "/", nil); rec.Code != 503 {
		t.Errorf("nil UI: code=%d", rec.Code)
	}
}

func TestConfigValidation(t *testing.T) {
	for _, c := range []Config{{}, {ControllerURL: "http://x"}, {ActorID: "p"}} {
		if _, err := New(c); err == nil {
			t.Errorf("%+v should be rejected", c)
		}
	}
	if _, err := New(Config{Mock: true}); err != nil {
		t.Error(err)
	}
}
