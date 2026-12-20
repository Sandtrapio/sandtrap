// Package portaldeploy tests deploy/railway/portal/smoke.sh against the real portal handler
// and against servers that misbehave in the ways a deploy could. The script must fail on each,
// and its output must never carry the credential or a response body.
package portaldeploy

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sandtrap/platform/internal/portal"
)

// A throwaway value used only inside tests; it is not a real credential.
const secret = "test-only-secret-not-real"

var ui = fstest.MapFS{
	"index.html": {Data: []byte(`<!doctype html><html><head><title>Platform status</title>` +
		`<script type="module" crossorigin src="/assets/app.js"></script>` +
		`<link rel="stylesheet" href="/assets/app.css"></head><body><div id="root"></div></body></html>`)},
	"assets/app.js":  {Data: []byte("console.log(1)")},
	"assets/app.css": {Data: []byte("body{}")},
}

func realPortal(t *testing.T) http.Handler {
	t.Helper()
	h, err := portal.New(portal.Config{Mock: true, UI: ui, SharedSecret: secret})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func authed(r *http.Request) bool {
	_, pw, ok := r.BasicAuth()
	return ok && pw == secret
}

func script() string {
	if p := os.Getenv("SMOKE_SCRIPT"); p != "" {
		return p
	}
	return "smoke.sh"
}

// run executes the script against h and returns its combined output and whether it exited 0.
func run(t *testing.T, h http.Handler, gateOnly bool) (string, bool) {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not installed")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	args := []string{script()}
	env := append(os.Environ(), "PORTAL_SHARED_SECRET="+secret)
	if gateOnly {
		args = append(args, "--gate-only")
		env = append(os.Environ(), "PORTAL_SHARED_SECRET=")
	}
	cmd := exec.CommandContext(context.Background(), "bash", append(args, srv.URL)...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

func noLeak(t *testing.T, out string, extra ...string) {
	t.Helper()
	enc := base64.StdEncoding.EncodeToString([]byte("smoke:" + secret))
	for _, bad := range append([]string{secret, enc}, extra...) {
		if strings.Contains(out, bad) {
			t.Errorf("output contains %q:\n%s", bad, out)
		}
	}
}

func TestPassesAgainstTheRealPortal(t *testing.T) {
	for _, gateOnly := range []bool{false, true} {
		out, ok := run(t, realPortal(t), gateOnly)
		if !ok || !strings.Contains(out, "result=PASS") {
			t.Errorf("gateOnly=%v: should pass:\n%s", gateOnly, out)
		}
		noLeak(t, out)
	}
}

// wrap lets a case change what the real portal answers.
func wrap(t *testing.T, f func(w http.ResponseWriter, r *http.Request, inner http.Handler)) http.Handler {
	inner := realPortal(t)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f(w, r, inner) })
}

func TestFailsOnEveryMisbehaviour(t *testing.T) {
	denyJSON := func(w http.ResponseWriter) {
		w.Header().Set("WWW-Authenticate", `Basic realm="x"`)
		w.WriteHeader(401)
		_, _ = w.Write([]byte(`{"message":"controller down","latency_ms":4}`))
	}
	cases := []struct {
		name     string
		gateOnly bool // the failure must show even without the secret
		h        func(w http.ResponseWriter, r *http.Request, inner http.Handler)
		leaks    []string // text that must not reach the output
	}{
		{"401 body carries status-report data", true, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			if r.URL.Path != "/healthz" && !authed(r) {
				denyJSON(w)
				return
			}
			inner.ServeHTTP(w, r)
		}, []string{"controller down"}},
		{"anonymous assets are public", true, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			if strings.HasPrefix(r.URL.Path, "/assets/") {
				_, _ = w.Write([]byte("public asset"))
				return
			}
			inner.ServeHTTP(w, r)
		}, []string{"public asset"}},
		{"the inner bundle is public but a sentinel path is not", false, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			if r.URL.Path == "/assets/app.js" {
				_, _ = w.Write([]byte("console.log(1)"))
				return
			}
			inner.ServeHTTP(w, r)
		}, nil},
		{"the challenge is not Basic", true, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			inner.ServeHTTP(&challenge{ResponseWriter: w, scheme: "Bearer"}, r)
		}, nil},
		{"the denial has no challenge", true, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			inner.ServeHTTP(&challenge{ResponseWriter: w}, r)
		}, nil},
		{"anonymous /api/status answers 200", true, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			if r.URL.Path == "/api/status" {
				w.Header().Set("X-Sandtrap-Mock", "1")
				_, _ = w.Write([]byte(`{"status":"healthy"}`))
				return
			}
			inner.ServeHTTP(w, r)
		}, []string{`"healthy"`}},
		{"the page is unrelated", false, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			if r.URL.Path == "/" && authed(r) {
				_, _ = w.Write([]byte("<!doctype html>unrelated"))
				return
			}
			inner.ServeHTTP(w, r)
		}, []string{"unrelated"}},
		{"the report is null but marked mock", false, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			if r.URL.Path == "/api/status" && authed(r) {
				w.Header().Set("X-Sandtrap-Mock", "1")
				_, _ = w.Write([]byte(`{"status":null,"checks":null}`))
				return
			}
			inner.ServeHTTP(w, r)
		}, nil},
		{"the report is valid but the mock header is missing", false, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			inner.ServeHTTP(&dropMock{ResponseWriter: w}, r)
		}, nil},
		{"the report is degraded, not the healthy fixture", false, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			if r.URL.Path == "/api/status" && authed(r) {
				r.URL.RawQuery = "scenario=degraded"
			}
			inner.ServeHTTP(w, r)
		}, nil},
		{"the server reflects the credential in the mock header and the body", false, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			if r.URL.Path == "/api/status" && authed(r) {
				w.Header().Set("X-Sandtrap-Mock", r.Header.Get("Authorization"))
				_, _ = w.Write([]byte(r.Header.Get("Authorization")))
				return
			}
			inner.ServeHTTP(w, r)
		}, nil},
		{"a real asset accepts any wrong password", false, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			if r.URL.Path == "/assets/app.css" {
				if _, _, ok := r.BasicAuth(); ok {
					w.Header().Set("Content-Type", "text/css")
					_, _ = w.Write([]byte("body{}"))
					return
				}
			}
			inner.ServeHTTP(w, r)
		}, nil},
		{"the page has a stylesheet and no script", false, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			if r.URL.Path == "/" && authed(r) {
				_, _ = w.Write([]byte(`<!doctype html><title>Platform status</title><link rel="stylesheet" href="/assets/app.css">`))
				return
			}
			inner.ServeHTTP(w, r)
		}, nil},
		{"the script URL returns the HTML shell", false, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			if r.URL.Path == "/assets/app.js" && authed(r) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte("<!doctype html><title>Platform status</title>"))
				return
			}
			inner.ServeHTTP(w, r)
		}, nil},
		{"the script is HTML served with a JavaScript type", false, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			if r.URL.Path == "/assets/app.js" && authed(r) {
				w.Header().Set("Content-Type", "text/javascript")
				_, _ = w.Write([]byte("<!doctype html><title>Platform status</title>"))
				return
			}
			inner.ServeHTTP(w, r)
		}, nil},
		{"the script is JavaScript served as text/html", false, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			if r.URL.Path == "/assets/app.js" && authed(r) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte("console.log(1)"))
				return
			}
			inner.ServeHTTP(w, r)
		}, nil},
		{"the script is empty", false, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			if r.URL.Path == "/assets/app.js" && authed(r) {
				w.Header().Set("Content-Type", "text/javascript")
				return
			}
			inner.ServeHTTP(w, r)
		}, nil},
		{"the stylesheet URL returns the HTML shell", false, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			if r.URL.Path == "/assets/app.css" && authed(r) {
				w.Header().Set("Content-Type", "text/css")
				_, _ = w.Write([]byte("<!doctype html><title>Platform status</title>"))
				return
			}
			inner.ServeHTTP(w, r)
		}, nil},
		{"the server reflects the credential in a denial", true, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
			if r.Header.Get("Authorization") != "" && r.URL.Path == "/" {
				w.Header().Set("WWW-Authenticate", `Basic realm="`+r.Header.Get("Authorization")+`"`)
				w.WriteHeader(401)
				_, _ = w.Write([]byte(r.Header.Get("Authorization")))
				return
			}
			inner.ServeHTTP(w, r)
		}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			modes := []bool{false}
			if c.gateOnly {
				modes = []bool{false, true}
			}
			for _, gateOnly := range modes {
				out, ok := run(t, wrap(t, c.h), gateOnly)
				if ok || strings.Contains(out, "result=PASS") {
					t.Errorf("gateOnly=%v: must fail:\n%s", gateOnly, out)
				}
				noLeak(t, out, c.leaks...)
			}
		})
	}
}

type challenge struct {
	http.ResponseWriter
	scheme string
}

func (c *challenge) WriteHeader(code int) {
	if code == 401 {
		c.Header().Del("WWW-Authenticate")
		if c.scheme != "" {
			c.Header().Set("WWW-Authenticate", c.scheme+` realm="x"`)
		}
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *challenge) Write(b []byte) (int, error) {
	if c.Header().Get("Content-Type") == "" { // net/http calls WriteHeader(200) only if we have not
		c.WriteHeader(http.StatusOK)
	}
	return c.ResponseWriter.Write(b)
}

type dropMock struct{ http.ResponseWriter }

func (d *dropMock) WriteHeader(code int) {
	d.Header().Del("X-Sandtrap-Mock")
	d.ResponseWriter.WriteHeader(code)
}

func (d *dropMock) Write(b []byte) (int, error) {
	d.Header().Del("X-Sandtrap-Mock")
	return d.ResponseWriter.Write(b)
}

func TestUnreachableServerFails(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	cmd := exec.CommandContext(context.Background(), "bash", script(), "--gate-only", url)
	out, err := cmd.CombinedOutput()
	if err == nil || strings.Contains(string(out), "result=PASS") {
		t.Fatalf("an unreachable server must fail:\n%s", out)
	}
}

// Nothing derived from a response may reach the output, whatever the script concludes:
// here the page names its script after the decoded password, and the server serves it.
func TestResponseDerivedTextNeverReachesTheOutput(t *testing.T) {
	asset := "/assets/" + secret + ".js"
	h := wrap(t, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
		switch {
		case r.URL.Path == "/" && authed(r):
			_, _ = w.Write([]byte(`<!doctype html><title>Platform status</title><script type="module" src="` + asset + `"></script>`))
		case r.URL.Path == asset && authed(r):
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte("console.log(1)"))
		default:
			inner.ServeHTTP(w, r)
		}
	})
	out, _ := run(t, h, false)
	noLeak(t, out)
	if strings.Contains(out, ".js") && strings.Contains(out, "assets/"+secret[:8]) {
		t.Errorf("an asset path from the page reached the output:\n%s", out)
	}
}

// A status line that is not three digits must not be echoed either.
func TestOddStatusIsNotEchoed(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(299)
	})
	out, ok := run(t, h, true)
	if ok {
		t.Fatalf("must fail:\n%s", out)
	}
	noLeak(t, out)
}
