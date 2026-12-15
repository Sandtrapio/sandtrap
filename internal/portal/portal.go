// Package portal is the HTTP server behind the Sandtrap portal: it proxies the
// controller's platform status to the status page and serves the built UI.
package portal

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/sandtrap/platform/internal/platformstatus"
)

const (
	statusPath = "/api/v1/platform/status"
	actorHdr   = "X-Sandtrap-Actor-ID"
	// The controller's own check can take up to 8 s; a shorter upstream timeout would
	// turn a real degraded report into "unreachable".
	DefaultUpstreamTimeout = 12 * time.Second
	DefaultCacheTTL        = 10 * time.Second
	maxUpstreamBody        = 256 << 10
	// The page's CSP. Inline styles and scripts are not allowed.
	csp = "default-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
)

// Config selects the upstream and the files served.
type Config struct {
	ControllerURL   string        // upstream controller base URL; ignored in mock mode
	ActorID         string        // sent as X-Sandtrap-Actor-ID upstream; real identity is Slice 2
	Mock            bool          // serve fixtures instead of calling the controller
	UI              fs.FS         // built UI rooted at index.html; nil or without index.html answers 503
	HTTPClient      *http.Client  // optional; defaults to one with UpstreamTimeout
	UpstreamTimeout time.Duration // default DefaultUpstreamTimeout
	CacheTTL        time.Duration // default DefaultCacheTTL; negative disables the cache

	// SharedSecret, when non-empty, puts HTTP Basic authentication in front of every path
	// except /healthz: any username, this value as the password. A placeholder until real
	// authentication (Slice 2); see ADR 0008.
	SharedSecret string
	// RequireSharedSecret makes an empty SharedSecret a configuration error, so a deployed
	// container cannot come up open by mistake.
	RequireSharedSecret bool
	Now                 func() time.Time
}

// Validate reports a configuration that cannot serve.
func (c Config) Validate() error {
	if c.RequireSharedSecret && c.SharedSecret == "" {
		return errors.New("PORTAL_SHARED_SECRET is required when PORTAL_REQUIRE_SHARED_SECRET is on")
	}
	if c.SharedSecret != "" && strings.TrimSpace(c.SharedSecret) == "" {
		return errors.New("PORTAL_SHARED_SECRET is only whitespace")
	}
	if c.Mock {
		return nil
	}
	if strings.TrimSpace(c.ControllerURL) == "" {
		return errors.New("CONTROLLER_URL is required unless PORTAL_MOCK=1")
	}
	if strings.TrimSpace(c.ActorID) == "" {
		return errors.New("PORTAL_ACTOR_ID is required unless PORTAL_MOCK=1")
	}
	return nil
}

type server struct {
	cfg    Config
	client *http.Client
	ttl    time.Duration

	mu       sync.Mutex // held across a fetch, so concurrent page loads share one upstream call
	cached   []byte
	cachedAt time.Time
}

// New returns the portal handler.
func New(cfg Config) (http.Handler, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.UpstreamTimeout <= 0 {
		cfg.UpstreamTimeout = DefaultUpstreamTimeout
	}
	s := &server{cfg: cfg, client: cfg.HTTPClient, ttl: cfg.CacheTTL}
	if s.client == nil {
		s.client = &http.Client{Timeout: cfg.UpstreamTimeout}
	}
	if s.ttl == 0 {
		s.ttl = DefaultCacheTTL
	}
	if cfg.Now == nil {
		s.cfg.Now = time.Now
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n") // never depends on the controller
	})
	mux.HandleFunc("/api/status", s.status)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "unknown API path")
	})
	mux.HandleFunc("/", s.ui)
	var h http.Handler = mux
	if cfg.SharedSecret != "" {
		h = gate(cfg.SharedSecret, h)
	}
	return headers(h), nil
}

// gate answers 401 to any request that lacks HTTP Basic credentials whose password is the
// secret, before the request reaches a handler. /healthz alone is exempt: it returns "ok"
// and nothing else, and Railway's deploy health check cannot send credentials.
func gate(secret string, next http.Handler) http.Handler {
	want := sha256.Sum256([]byte(secret))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		// Hash both sides so the comparison time does not depend on the guess's length.
		if _, pass, ok := r.BasicAuth(); ok {
			got := sha256.Sum256([]byte(pass))
			if subtle.ConstantTimeCompare(got[:], want[:]) == 1 {
				next.ServeHTTP(w, r)
				return
			}
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="sandtrap-portal", charset="UTF-8"`)
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "authentication required", http.StatusUnauthorized)
	})
}

func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func (s *server) status(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	if s.cfg.Mock {
		s.mock(w, r)
		return
	}
	body, err := s.report(r.Context())
	if err != nil {
		var ue *upstreamError
		if errors.As(err, &ue) {
			writeError(w, ue.status, ue.code, ue.msg)
			return
		}
		writeError(w, http.StatusBadGateway, "upstream_unreachable", "controller unreachable")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

type upstreamError struct {
	status int
	code   string
	msg    string
}

func (e *upstreamError) Error() string { return e.code + ": " + e.msg }

// report returns the controller's status, re-encoded from platformstatus.Report.
// One fetch at a time; a result younger than the TTL is reused. Errors are not cached.
func (s *server) report(ctx context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ttl > 0 && s.cached != nil && s.cfg.Now().Sub(s.cachedAt) < s.ttl {
		return s.cached, nil
	}
	body, err := s.fetch(ctx)
	if err != nil {
		return nil, err
	}
	s.cached, s.cachedAt = body, s.cfg.Now()
	return body, nil
}

func (s *server) fetch(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.UpstreamTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(s.cfg.ControllerURL, "/")+statusPath, nil)
	if err != nil {
		return nil, &upstreamError{http.StatusBadGateway, "upstream_unreachable", "controller URL is invalid"}
	}
	req.Header.Set(actorHdr, s.cfg.ActorID) // fixed; nothing from the inbound request is forwarded
	resp, err := s.client.Do(req)
	if err != nil {
		var ne net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
			return nil, &upstreamError{http.StatusGatewayTimeout, "upstream_timeout", "controller did not answer in time"}
		}
		return nil, &upstreamError{http.StatusBadGateway, "upstream_unreachable", "controller unreachable"}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxUpstreamBody))
		return nil, &upstreamError{http.StatusBadGateway, "upstream_bad_status", fmt.Sprintf("controller answered HTTP %d", resp.StatusCode)}
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamBody+1))
	if err != nil || len(payload) > maxUpstreamBody {
		return nil, &upstreamError{http.StatusBadGateway, "upstream_invalid", "controller response could not be read"}
	}
	var rep platformstatus.Report
	if err := json.Unmarshal(payload, &rep); err != nil || rep.Status == "" {
		return nil, &upstreamError{http.StatusBadGateway, "upstream_invalid", "controller did not return a status report"}
	}
	if rep.Checks == nil {
		rep.Checks = []platformstatus.Check{}
	}
	out, err := json.Marshal(rep)
	if err != nil {
		return nil, &upstreamError{http.StatusBadGateway, "upstream_invalid", "controller report could not be encoded"}
	}
	return out, nil
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "message": msg})
}

// ui serves the built app: hashed assets are immutable, index.html is never cached,
// and any other non-API path falls back to index.html.
func (s *server) ui(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.cfg.UI == nil {
		http.Error(w, "UI not built", http.StatusServiceUnavailable)
		return
	}
	if _, err := fs.Stat(s.cfg.UI, "index.html"); err != nil {
		http.Error(w, "UI not built", http.StatusServiceUnavailable)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if strings.HasPrefix(name, "assets/") {
		if f, err := s.cfg.UI.Open(name); err == nil {
			defer func() { _ = f.Close() }()
			if st, err := f.Stat(); err == nil && !st.IsDir() {
				if rs, ok := f.(io.ReadSeeker); ok {
					// "public" would let a shared cache store a response to an authenticated request.
					cacheScope := "public"
					if s.cfg.SharedSecret != "" {
						cacheScope = "private"
					}
					w.Header().Set("Cache-Control", cacheScope+", max-age=31536000, immutable")
					http.ServeContent(w, r, st.Name(), st.ModTime(), rs)
					return
				}
			}
		}
		http.NotFound(w, r)
		return
	}
	f, err := s.cfg.UI.Open("index.html")
	if err != nil {
		http.Error(w, "UI not built", http.StatusServiceUnavailable)
		return
	}
	defer func() { _ = f.Close() }()
	st, _ := f.Stat()
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		http.Error(w, "UI not readable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	http.ServeContent(w, r, "index.html", st.ModTime(), rs)
}
