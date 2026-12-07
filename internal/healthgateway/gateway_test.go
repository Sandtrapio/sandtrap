package healthgateway

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type seen struct {
	Method, Path, RawQuery string
	Header                 http.Header
	Body                   []byte
}

type fakeController struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []seen
	// behaviour for GET /healthz
	handler http.HandlerFunc
}

func newFakeController(t *testing.T) *fakeController {
	t.Helper()
	f := &fakeController{}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if f.handler != nil {
			f.handler(w, r)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("POST /api/v1/sandboxes", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {})
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, seen{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Clone(), body})
		f.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeController) requests() []seen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]seen(nil), f.reqs...)
}

func newGateway(t *testing.T, upstream string) (*httptest.Server, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	h := &Handler{Upstream: upstream, Client: NewUpstreamClient(), Logger: NewLogger(&syncWriter{w: &logs})}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, &logs
}

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// rawDo sends an HTTP/1.1 request over a raw connection with an exact
// origin-form request target, bypassing client-side URL normalisation.
// rawResponse is the part of a raw response the tests need. The body is
// drained and closed inside rawDo.
type rawResponse struct {
	StatusCode int
	Header     http.Header
}

func rawDo(t *testing.T, base, method, target string, header http.Header, body string) rawResponse {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var req bytes.Buffer
	fmt.Fprintf(&req, "%s %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n", method, target, u.Host)
	for k, vs := range header {
		for _, v := range vs {
			fmt.Fprintf(&req, "%s: %s\r\n", k, v)
		}
	}
	fmt.Fprintf(&req, "Content-Length: %d\r\n\r\n%s", len(body), body)
	if _, err := conn.Write(req.Bytes()); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: method})
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	_ = resp.Body.Close()
	return rawResponse{StatusCode: resp.StatusCode, Header: resp.Header}
}

func get(t *testing.T, target string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	return http.DefaultClient.Do(req)
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestForwardsHealthz(t *testing.T) {
	up := newFakeController(t)
	gw, logs := newGateway(t, up.URL)
	resp, err := get(t, gw.URL+"/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 || readBody(t, resp) != "ok\n" {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Sandtrap-Health-Gateway"); got != "forwarded" {
		t.Fatalf("marker = %q", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("cache-control = %q", got)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("content-type = %q", got)
	}
	reqs := up.requests()
	if len(reqs) != 1 || reqs[0].Method != "GET" || reqs[0].Path != "/healthz" {
		t.Fatalf("upstream requests = %+v", reqs)
	}
	if !strings.Contains(logs.String(), "decision=forwarded") || !strings.Contains(logs.String(), "upstream_status=200") {
		t.Fatalf("log = %q", logs.String())
	}
}

func TestStripsCallerRequestData(t *testing.T) {
	up := newFakeController(t)
	gw, _ := newGateway(t, up.URL)
	header := http.Header{
		"X-Sandtrap-Actor-Id": {"attacker", "attacker2"},
		"x-sandtrap-actor-id": {"lower"},
		"X-SANDTRAP-ACTOR-ID": {"upper"},
		"Authorization":       {"Bearer secret"},
		"Cookie":              {"session=secret"},
		"X-Forwarded-For":     {"1.2.3.4"},
		"X-Forwarded-Host":    {"evil"},
		"Idempotency-Key":     {"key-1"},
		"Content-Type":        {"application/json"},
	}
	resp := rawDo(t, gw.URL, "GET", "/healthz?actor=x&a=b", header, `{"id":"x"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	reqs := up.requests()
	if len(reqs) != 1 {
		t.Fatalf("upstream requests = %d", len(reqs))
	}
	got := reqs[0]
	if got.RawQuery != "" || len(got.Body) != 0 {
		t.Fatalf("query %q body %q forwarded", got.RawQuery, got.Body)
	}
	for _, name := range []string{"X-Sandtrap-Actor-Id", "Authorization", "Cookie", "X-Forwarded-For", "X-Forwarded-Host", "Idempotency-Key", "Content-Type"} {
		if v := got.Header.Values(name); len(v) != 0 {
			t.Errorf("header %s forwarded: %v", name, v)
		}
	}
	for k, v := range got.Header {
		if strings.Contains(strings.ToLower(k), "actor") || strings.Contains(strings.Join(v, ""), "attacker") {
			t.Errorf("leaked header %s=%v", k, v)
		}
	}
}

func TestPathRejections(t *testing.T) {
	up := newFakeController(t)
	gw, logs := newGateway(t, up.URL)
	targets := []string{
		"/healthz/", "/healthz/..", "//healthz", "/%68ealthz", "/healthz%2f", "/healthz%00", "/healthz%2e",
		"/HEALTHZ", "/healthz;x", "/readyz", "/metrics", "/api/v1/sandboxes", "/api/v1/platform/status",
		"/", "/debug/pprof/", "/healthz/../api/v1/sandboxes", "/./healthz", "/x/../healthz",
	}
	for _, target := range targets {
		for _, method := range []string{"GET", "POST"} {
			resp := rawDo(t, gw.URL, method, target, nil, "")
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("%s %s = %d, want 404", method, target, resp.StatusCode)
			}
			if resp.Header.Get("X-Sandtrap-Health-Gateway") != "rejected" {
				t.Errorf("%s %s missing rejected marker", method, target)
			}
			if resp.Header.Get("Location") != "" {
				t.Errorf("%s %s redirected", method, target)
			}
		}
	}
	if reqs := up.requests(); len(reqs) != 0 {
		t.Fatalf("upstream saw %+v", reqs)
	}
	if !strings.Contains(logs.String(), "decision=rejected_path") {
		t.Fatalf("log = %q", logs.String())
	}
}

func TestMethodRejections(t *testing.T) {
	up := newFakeController(t)
	gw, logs := newGateway(t, up.URL)
	for _, method := range []string{"HEAD", "POST", "PUT", "DELETE", "PATCH", "OPTIONS", "TRACE"} {
		resp := rawDo(t, gw.URL, method, "/healthz", nil, "")
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s = %d, want 405", method, resp.StatusCode)
		}
		if resp.Header.Get("Allow") != "GET" {
			t.Errorf("%s Allow = %q", method, resp.Header.Get("Allow"))
		}
		if resp.Header.Get("X-Sandtrap-Health-Gateway") != "rejected" {
			t.Errorf("%s missing rejected marker", method)
		}
	}
	// CONNECT cannot be sent through net/http against a path, so exercise the handler directly.
	rec := httptest.NewRecorder()
	h := &Handler{Upstream: up.URL, Logger: NewLogger(io.Discard)}
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodConnect, "/healthz", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET" {
		t.Errorf("CONNECT = %d allow %q", rec.Code, rec.Header().Get("Allow"))
	}
	if reqs := up.requests(); len(reqs) != 0 {
		t.Fatalf("upstream saw %+v", reqs)
	}
	if !strings.Contains(logs.String(), "decision=rejected_method") {
		t.Fatalf("log = %q", logs.String())
	}
}

func TestUpstreamStatusPassThrough(t *testing.T) {
	up := newFakeController(t)
	up.handler = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("not ready\n"))
	}
	gw, _ := newGateway(t, up.URL)
	resp, err := get(t, gw.URL+"/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 503 || readBody(t, resp) != "not ready\n" {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if resp.Header.Get("X-Sandtrap-Health-Gateway") != "forwarded" {
		t.Fatal("missing forwarded marker")
	}
}

func TestUpstreamRedirectIsBadGateway(t *testing.T) {
	up := newFakeController(t)
	up.handler = func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/api/v1/sandboxes", http.StatusFound)
	}
	gw, logs := newGateway(t, up.URL)
	resp, err := get(t, gw.URL+"/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get("Location") != "" {
		t.Fatalf("status = %d location %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if body := readBody(t, resp); body != "bad gateway\n" {
		t.Fatalf("body = %q", body)
	}
	for _, r := range up.requests() {
		if r.Path != "/healthz" {
			t.Fatalf("redirect followed: %+v", r)
		}
	}
	if !strings.Contains(logs.String(), "decision=upstream_error") {
		t.Fatalf("log = %q", logs.String())
	}
}

func TestUpstreamDownIsBadGateway(t *testing.T) {
	up := newFakeController(t)
	addr := up.URL
	up.Close()
	gw, _ := newGateway(t, addr)
	resp, err := get(t, gw.URL+"/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusBadGateway || body != "bad gateway\n" {
		t.Fatalf("status = %d body %q", resp.StatusCode, body)
	}
	if strings.Contains(body, "127.0.0.1") || strings.Contains(body, "refused") {
		t.Fatalf("leaked detail: %q", body)
	}
}

func TestOversizedBodyCappedAndHeadersNotCopied(t *testing.T) {
	up := newFakeController(t)
	up.handler = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Set-Cookie", "session=leak")
		w.Header().Set("X-Internal", "secret")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(bytes.Repeat([]byte("a"), 100000))
	}
	gw, _ := newGateway(t, up.URL)
	resp, err := get(t, gw.URL+"/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if n := len(readBody(t, resp)); n != 4096 {
		t.Fatalf("body length = %d, want 4096", n)
	}
	for _, name := range []string{"Set-Cookie", "X-Internal"} {
		if resp.Header.Get(name) != "" {
			t.Errorf("header %s copied", name)
		}
	}
	if resp.Header.Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Errorf("content-type = %q", resp.Header.Get("Content-Type"))
	}
}

func TestLogOmitsHeaderValuesAndQuery(t *testing.T) {
	up := newFakeController(t)
	gw, logs := newGateway(t, up.URL)
	rawDo(t, gw.URL, "GET", "/healthz?token=querysecret", http.Header{
		"X-Sandtrap-Actor-Id": {"actorsecret"},
		"Authorization":       {"Bearer authsecret"},
	}, "")
	line := logs.String()
	for _, bad := range []string{"querysecret", "actorsecret", "authsecret", "token="} {
		if strings.Contains(line, bad) {
			t.Fatalf("log contains %q: %s", bad, line)
		}
	}
	for _, want := range []string{"ts=", "method=GET", "path=/healthz", "decision=forwarded", "upstream_status=200", "duration="} {
		if !strings.Contains(line, want) {
			t.Fatalf("log missing %q: %s", want, line)
		}
	}
}

func TestLoadConfig(t *testing.T) {
	tests := []struct {
		name     string
		env      map[string]string
		wantErr  bool
		upstream string
		listen   string
	}{
		{"valid defaults", map[string]string{"HEALTH_GATEWAY_UPSTREAM_URL": "http://sandtrap-controller.sandtrap-system.svc.cluster.local:8080"}, false, "http://sandtrap-controller.sandtrap-system.svc.cluster.local:8080", ":8080"},
		{"trailing slash", map[string]string{"HEALTH_GATEWAY_UPSTREAM_URL": "https://controller:8443/"}, false, "https://controller:8443", ":8080"},
		{"custom listen", map[string]string{"HEALTH_GATEWAY_UPSTREAM_URL": "http://c", "HEALTH_GATEWAY_LISTEN_ADDR": "[::]:9000"}, false, "http://c", "[::]:9000"},
		{"missing", map[string]string{}, true, "", ""},
		{"blank", map[string]string{"HEALTH_GATEWAY_UPSTREAM_URL": "  "}, true, "", ""},
		{"relative", map[string]string{"HEALTH_GATEWAY_UPSTREAM_URL": "controller:8080/x"}, true, "", ""},
		{"no scheme", map[string]string{"HEALTH_GATEWAY_UPSTREAM_URL": "//controller:8080"}, true, "", ""},
		{"ftp", map[string]string{"HEALTH_GATEWAY_UPSTREAM_URL": "ftp://controller"}, true, "", ""},
		{"no host", map[string]string{"HEALTH_GATEWAY_UPSTREAM_URL": "http:///x"}, true, "", ""},
		{"userinfo", map[string]string{"HEALTH_GATEWAY_UPSTREAM_URL": "http://u:p@controller"}, true, "", ""},
		{"query", map[string]string{"HEALTH_GATEWAY_UPSTREAM_URL": "http://controller?a=b"}, true, "", ""},
		{"empty query", map[string]string{"HEALTH_GATEWAY_UPSTREAM_URL": "http://controller?"}, true, "", ""},
		{"fragment", map[string]string{"HEALTH_GATEWAY_UPSTREAM_URL": "http://controller#x"}, true, "", ""},
		{"path", map[string]string{"HEALTH_GATEWAY_UPSTREAM_URL": "http://controller/api"}, true, "", ""},
		{"garbage", map[string]string{"HEALTH_GATEWAY_UPSTREAM_URL": "http://[::1"}, true, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := LoadConfig(func(k string) string { return tt.env[k] })
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && (cfg.Upstream != tt.upstream || cfg.ListenAddr != tt.listen) {
				t.Fatalf("cfg = %+v", cfg)
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Fatalf("error leaks input: %v", err)
			}
		})
	}
}

func TestServerHardening(t *testing.T) {
	srv := NewServer(Config{ListenAddr: ":0", Upstream: "http://c"}, NewLogger(io.Discard))
	if srv.ReadHeaderTimeout == 0 || srv.ReadTimeout == 0 || srv.WriteTimeout == 0 || srv.IdleTimeout == 0 || srv.MaxHeaderBytes == 0 || srv.MaxHeaderBytes > 64<<10 {
		t.Fatalf("server not hardened: %+v", srv)
	}
}

func TestAbsoluteFormTargetsRejected(t *testing.T) {
	up := newFakeController(t)
	gw, _ := newGateway(t, up.URL)
	for _, target := range []string{"http://controller/api/v1/sandboxes", "http://x/healthz", "http://" + strings.TrimPrefix(up.URL, "http://") + "/healthz"} {
		resp := rawDo(t, gw.URL, "GET", target, nil, "")
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", target, resp.StatusCode)
		}
	}
	if reqs := up.requests(); len(reqs) != 0 {
		t.Fatalf("upstream saw %+v", reqs)
	}
}

func TestOptionsAsteriskNotForwarded(t *testing.T) {
	up := newFakeController(t)
	gw, _ := newGateway(t, up.URL)
	// net/http answers "OPTIONS *" itself (200) before the handler runs.
	resp := rawDo(t, gw.URL, "OPTIONS", "*", nil, "")
	if resp.StatusCode == http.StatusBadGateway {
		t.Fatalf("OPTIONS * unexpectedly reached the upstream path")
	}
	if reqs := up.requests(); len(reqs) != 0 {
		t.Fatalf("upstream saw %+v", reqs)
	}
}

func TestRealServerEnforcesMaxHeaderBytes(t *testing.T) {
	up := newFakeController(t)
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Upstream: up.URL}, NewLogger(io.Discard))
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", srv.Addr)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	base := "http://" + ln.Addr().String()

	resp, err := get(t, base+"/healthz")
	if err != nil {
		t.Fatal(err)
	}
	if body := readBody(t, resp); resp.StatusCode != 200 || body != "ok\n" {
		t.Fatalf("status = %d body %q", resp.StatusCode, body)
	}
	_ = resp.Body.Close()
	before := len(up.requests())

	big := http.Header{"X-Big": {strings.Repeat("a", 2*srv.MaxHeaderBytes)}}
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = fmt.Fprintf(conn, "GET /healthz HTTP/1.1\r\nHost: x\r\nX-Big: %s\r\n\r\n", big.Get("X-Big"))
	r, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err == nil {
		_ = r.Body.Close()
		if r.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
			t.Fatalf("oversized header status = %d, want 431", r.StatusCode)
		}
	}
	if after := len(up.requests()); after != before {
		t.Fatalf("upstream saw oversized request (%d -> %d)", before, after)
	}
}

func TestRunShutsDownOnContextCancel(t *testing.T) {
	up := newFakeController(t)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{ListenAddr: addr, Upstream: up.URL}, NewLogger(io.Discard))
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := get(t, "http://"+addr+"/healthz")
		if err == nil {
			_ = resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("server did not start: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	if conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", addr); err == nil {
		_ = conn.Close()
		t.Fatal("server still accepting after shutdown")
	}
}
