package loggateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// This test runs the real collector-contrib image with the gateway's committed
// config against a fake Loki. It runs only when SANDTRAP_LOGGATEWAY_DOCKER=1.
//
//	SANDTRAP_LOGGATEWAY_DOCKER=1 go test ./internal/loggateway -run Docker -v
//
// SANDTRAP_LOGGATEWAY_IMAGE overrides the image. The default is the tag the
// chart opentelemetry-collector 0.170.0 deploys (its appVersion).
const defaultImage = "otel/opentelemetry-collector-contrib:0.158.0"

type recorded struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Body   []byte `json:"body"`
}

type dockerEnv struct {
	t       *testing.T
	ctx     context.Context
	network string
	gateway string // host:port of the rate limiting proxy, the gateway's only listener
	direct  string // host:port of a copy of the proxy without the limit, for the collector's own behaviour
	control string // host:port of the fake Loki control port
}

func docker(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		return out.String(), fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, errb.String())
	}
	return strings.TrimSpace(out.String()), nil
}

func mustDocker(ctx context.Context, t *testing.T, args ...string) string {
	t.Helper()
	out, err := docker(ctx, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func publishedAddr(ctx context.Context, t *testing.T, name, port string) string {
	t.Helper()
	out := mustDocker(ctx, t, "port", name, port)
	line := strings.Split(out, "\n")[0]
	addr := strings.TrimSpace(line)
	addr = strings.Replace(addr, "0.0.0.0", "127.0.0.1", 1)
	return addr
}

func setupDocker(t *testing.T) *dockerEnv {
	t.Helper()
	if os.Getenv("SANDTRAP_LOGGATEWAY_DOCKER") != "1" {
		t.Skip("set SANDTRAP_LOGGATEWAY_DOCKER=1 to run the collector image test")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not found")
	}
	image := os.Getenv("SANDTRAP_LOGGATEWAY_IMAGE")
	if image == "" {
		image = defaultImage
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)

	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // the container user must read the mount
		t.Fatal(err)
	}
	// The config the chart renders into relay.yaml is alternateConfig as it is.
	raw, err := yaml.Marshal(config(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "relay.yaml"), raw, 0o644); err != nil { //nolint:gosec // see above
		t.Fatal(err)
	}
	// The sidecar's config is the ConfigMap in the committed values.
	if err := os.WriteFile(filepath.Join(dir, "nginx.conf"), []byte(ratelimitConf(t)), 0o644); err != nil { //nolint:gosec // see above
		t.Fatal(err)
	}
	// The same proxy config without the limit, on other ports, so that tests of the
	// collector's own answers are not throttled. The limited proxy is untouched by them.
	direct := strings.NewReplacer(
		"limit_req zone=external burst=6 nodelay;", "",
		"listen 9318;", "listen 9320;",
		"listen 8081;", "listen 8082;",
	).Replace(ratelimitConf(t))
	if strings.Contains(direct, "limit_req zone") || !strings.Contains(direct, "listen 9320;") {
		t.Fatal("could not derive the unlimited proxy config from the committed one")
	}
	if err := os.WriteFile(filepath.Join(dir, "nginx-direct.conf"), []byte(direct), 0o644); err != nil { //nolint:gosec // see above
		t.Fatal(err)
	}
	fake := filepath.Join(dir, "fakeloki")
	build := exec.CommandContext(ctx, "go", "build", "-o", fake, "./internal/loggateway/testdata/fakeloki")
	build.Dir = repoRoot(t)
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fakeloki: %v: %s", err, out)
	}

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	e := &dockerEnv{t: t, ctx: ctx, network: "loggw-net-" + suffix}
	lokiName, gwName, rlName, rdName := "loggw-loki-"+suffix, "loggw-gateway-"+suffix, "loggw-ratelimit-"+suffix, "loggw-direct-"+suffix
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), time.Minute)
		defer ccancel()
		if t.Failed() {
			if logs, err := docker(cctx, "logs", "--tail", "60", gwName); err == nil || logs != "" {
				t.Logf("gateway container log (tail):\n%s", logs)
			}
			if logs, err := docker(cctx, "logs", "--tail", "60", rlName); err == nil || logs != "" {
				t.Logf("rate limit proxy log (tail):\n%s", logs)
			}
		}
		for _, n := range []string{rdName, rlName, gwName, lokiName} {
			if _, err := docker(cctx, "rm", "-f", n); err != nil {
				t.Logf("cleanup: %v", err)
			}
		}
		if _, err := docker(cctx, "network", "rm", e.network); err != nil {
			t.Logf("cleanup: %v", err)
		}
	})

	mustDocker(ctx, t, "network", "create", e.network)
	// The fake Loki answers as loki-gateway:80, the name in the committed config.
	mustDocker(ctx, t, "run", "-d", "--name", lokiName, "--network", e.network,
		"--network-alias", "loki-gateway", "-p", "127.0.0.1::8081",
		"-v", fake+":/fakeloki:ro", "--entrypoint", "/fakeloki", image)
	mustDocker(ctx, t, "run", "-d", "--name", gwName, "--network", e.network,
		"-p", "127.0.0.1::9318", "-p", "127.0.0.1::9320", "-e", "MY_POD_IP=0.0.0.0",
		"-v", filepath.Join(dir, "relay.yaml")+":/conf/relay.yaml:ro",
		image, "--config=/conf/relay.yaml")
	// The proxy shares the collector's network namespace, as a sidecar does in
	// the pod: the collector listens on 127.0.0.1:9319 and only the proxy, on
	// 9318, is published. It runs with the pod's hardening: non-root, read-only
	// root filesystem, no capabilities, only /tmp writable.
	mustDocker(ctx, t, "run", "-d", "--name", rlName, "--network", "container:"+gwName,
		"--user", "10001:10001", "--read-only", "--cap-drop", "ALL",
		"--security-opt", "no-new-privileges", "--tmpfs", "/tmp:rw,size=64m,uid=10001,gid=10001",
		"-v", filepath.Join(dir, "nginx.conf")+":/etc/ratelimit/nginx.conf:ro",
		"--entrypoint", "nginx", ratelimitImage(t),
		"-c", "/etc/ratelimit/nginx.conf", "-g", "daemon off;")
	mustDocker(ctx, t, "run", "-d", "--name", rdName, "--network", "container:"+gwName,
		"--user", "10001:10001", "--read-only", "--cap-drop", "ALL",
		"--security-opt", "no-new-privileges", "--tmpfs", "/tmp:rw,size=64m,uid=10001,gid=10001",
		"-v", filepath.Join(dir, "nginx-direct.conf")+":/etc/ratelimit/nginx.conf:ro",
		"--entrypoint", "nginx", ratelimitImage(t),
		"-c", "/etc/ratelimit/nginx.conf", "-g", "daemon off;")
	e.control = publishedAddr(ctx, t, lokiName, "8081/tcp")
	e.direct = publishedAddr(ctx, t, gwName, "9320/tcp")
	e.gateway = publishedAddr(ctx, t, gwName, "9318/tcp")

	deadline := time.Now().Add(60 * time.Second)
	for {
		resp, err := e.bypass("POST", "/v1/logs", "application/json", []byte(`{"resourceLogs":[]}`))
		if err == nil && resp < 300 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("gateway not ready: status=%d err=%v", resp, err)
		}
		time.Sleep(time.Second)
	}
	return e
}

// bypass sends one request to the proxy copy that has no limit. Used for tests
// of the collector's own answers, so that the limiter's bucket stays untouched.
func (e *dockerEnv) bypass(method, path, contentType string, body []byte) (int, error) {
	return e.doAt(e.direct, method, path, contentType, body)
}

// do sends one request to the gateway and returns the status code.
func (e *dockerEnv) do(method, path, contentType string, body []byte) (int, error) {
	return e.doAt(e.gateway, method, path, contentType, body)
}

func (e *dockerEnv) doAt(addr, method, path, contentType string, body []byte) (int, error) {
	req, err := http.NewRequestWithContext(e.ctx, method, "http://"+addr+path, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

func (e *dockerEnv) recorded() []recorded {
	e.t.Helper()
	req, err := http.NewRequestWithContext(e.ctx, http.MethodGet, "http://"+e.control+"/recorded", nil)
	if err != nil {
		e.t.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out []recorded
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *dockerEnv) waitFor(marker string) []recorded {
	e.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var hits []recorded
		for _, r := range e.recorded() {
			if bytes.Contains(r.Body, []byte(marker)) {
				hits = append(hits, r)
			}
		}
		if len(hits) > 0 {
			return hits
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("marker %q never reached the fake Loki", marker)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// pushBody builds an OTLP/JSON log push. Resource, scope and record carry the
// attributes a hostile sender might set.
func pushBody(marker, origin string) []byte {
	return []byte(fmt.Sprintf(`{"resourceLogs":[{"resource":{"attributes":[
  {"key":"service.name","value":{"stringValue":"loggw-test"}},
  {"key":"telemetry.origin","value":{"stringValue":%q}},
  {"key":"sandbox.id","value":{"stringValue":"sbx-x"}},
  {"key":"sandbox.owner.id","value":{"stringValue":"owner-x"}},
  {"key":"platform.resource.id","value":{"stringValue":"res-x"}},
  {"key":"sandbox_id","value":{"stringValue":"sbx-x"}}]},
 "scopeLogs":[{"scope":{"name":"s","attributes":[
    {"key":"sandbox.id","value":{"stringValue":"sbx-x"}},
    {"key":"telemetry.origin","value":{"stringValue":"sandbox"}}]},
  "logRecords":[{"timeUnixNano":"%d","severityText":"INFO","body":{"stringValue":%q},
    "attributes":[
      {"key":"sandbox_id","value":{"stringValue":"sbx-x"}},
      {"key":"sandbox.id","value":{"stringValue":"sbx-x"}},
      {"key":"telemetry_origin","value":{"stringValue":"sandbox"}},
      {"key":"telemetry.origin","value":{"stringValue":"sandbox"}},
      {"key":"platform.resource.id","value":{"stringValue":"res-x"}}]}]}]}]}`,
		origin, time.Now().UnixNano(), marker))
}

// hasExternalOrigin reports whether the forwarded OTLP protobuf holds the
// attribute telemetry.origin with the string value "external". A KeyValue is
// key (field 1) and an AnyValue (field 2) holding string_value. Encoders may
// write the two fields in either order; collector 0.158.0 writes the value
// first.
func hasExternalOrigin(body []byte) bool {
	key := "\x0a\x10telemetry.origin"
	value := "\x12\x0a\x0a\x08external"
	return bytes.Contains(body, []byte(key+value)) || bytes.Contains(body, []byte(value+key))
}

func TestDockerGatewayWithRealCollector(t *testing.T) {
	e := setupDocker(t)

	t.Run("rejects everything that is not a log push", func(t *testing.T) {
		cases := []struct {
			name, method, path, ctype string
			body                      []byte
		}{
			{"traces", "POST", "/v1/traces", "application/json", []byte(`{"resourceSpans":[]}`)},
			{"metrics", "POST", "/v1/metrics", "application/json", []byte(`{"resourceMetrics":[]}`)},
			{"loki query_range", "GET", "/loki/api/v1/query_range?query=%7Bjob%3D~%22.%2B%22%7D", "", nil},
			{"loki query_range post", "POST", "/loki/api/v1/query_range", "application/x-www-form-urlencoded", []byte("query={job=~\".+\"}")},
			{"loki delete", "POST", "/loki/api/v1/delete?query=%7Bjob%3D~%22.%2B%22%7D", "", nil},
			{"loki delete method", "DELETE", "/loki/api/v1/delete?query=%7Bjob%3D~%22.%2B%22%7D", "", nil},
			{"loki push", "POST", "/loki/api/v1/push", "application/json", []byte(`{"streams":[]}`)},
			{"otlp path on loki prefix", "POST", "/otlp/v1/logs", "application/json", pushBody("loggw-rej-prefix", "external")},
			{"logs GET", "GET", "/v1/logs", "", nil},
			{"logs PUT", "PUT", "/v1/logs", "application/json", pushBody("loggw-rej-put", "external")},
			{"logs DELETE", "DELETE", "/v1/logs", "", nil},
			{"root", "GET", "/", "", nil},
			{"metrics endpoint", "GET", "/metrics", "", nil},
			{"oversized body", "POST", "/v1/logs", "application/json", oversized()},
		}
		for _, c := range cases {
			code, err := e.bypass(c.method, c.path, c.ctype, c.body)
			if err != nil {
				// A closed connection also counts as a rejection, and is shown in the log.
				t.Logf("%-26s %-6s -> connection error: %v", c.name, c.method, err)
				continue
			}
			t.Logf("%-26s %-6s %s -> %d", c.name, c.method, strings.SplitN(c.path, "?", 2)[0], code)
			if code < 400 {
				t.Errorf("%s: status %d, want a 4xx or 5xx", c.name, code)
			}
			if code == http.StatusTooManyRequests {
				t.Errorf("%s: rate limited, this path has no limit", c.name)
			}
			if c.name == "oversized body" && code != http.StatusRequestEntityTooLarge {
				t.Errorf("oversized body: status %d, want 413 from the proxy", code)
			}
		}
		// Wait longer than the batch timeout, then check that nothing was forwarded.
		time.Sleep(8 * time.Second)
		if got := e.recorded(); len(got) != 0 {
			for _, r := range got {
				t.Errorf("fake Loki received %s %s (%d bytes)", r.Method, r.Path, len(r.Body))
			}
		}
	})

	t.Run("accepts a log push and marks it external", func(t *testing.T) {
		marker := "loggw-accepted-1"
		code, err := e.bypass("POST", "/v1/logs", "application/json", pushBody(marker, "external"))
		if err != nil || code != http.StatusOK {
			t.Fatalf("push: status=%d err=%v", code, err)
		}
		for _, r := range e.waitFor(marker) {
			if r.Method != "POST" || r.Path != "/otlp/v1/logs" {
				t.Errorf("forwarded %s %s, want POST /otlp/v1/logs", r.Method, r.Path)
			}
			if !hasExternalOrigin(r.Body) {
				t.Errorf("forwarded body lacks telemetry.origin=external; bytes around the key: %q", aroundKey(r.Body))
			}
			if !bytes.Contains(r.Body, []byte("loggw-test")) {
				t.Errorf("service.name did not pass through")
			}
		}
	})

	t.Run("a claim of sandbox origin is stored as external with no tenancy attributes", func(t *testing.T) {
		marker := "loggw-claim-1"
		code, err := e.bypass("POST", "/v1/logs", "application/json", pushBody(marker, "sandbox"))
		if err != nil || code != http.StatusOK {
			t.Fatalf("push: status=%d err=%v", code, err)
		}
		for _, r := range e.waitFor(marker) {
			if !hasExternalOrigin(r.Body) {
				t.Errorf("forwarded body lacks telemetry.origin=external; bytes around the key: %q", aroundKey(r.Body))
			}
			for _, bad := range []string{"sbx-x", "owner-x", "res-x", "sandbox", "platform", "telemetry_origin", "sandbox_id"} {
				if bytes.Contains(r.Body, []byte(bad)) {
					t.Errorf("forwarded body still contains %q", bad)
				}
			}
			if n := bytes.Count(r.Body, []byte("telemetry.origin")); n != 1 {
				t.Errorf("telemetry.origin appears %d times, want 1", n)
			}
		}
	})

	// The limiter tests run on the real port, whose bucket is still full: nothing
	// above used it. rate 6r/m, burst 6 nodelay: 7 requests pass at once, then one
	// per 10 s. They are in this order and share the bucket.
	t.Run("an oversized body is refused with 413 and costs no token", func(t *testing.T) {
		code, err := e.do("POST", "/v1/logs", "application/json", oversized())
		if err != nil || code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized: status=%d err=%v, want 413", code, err)
		}
		// 256 KiB of body is the cap; a body just over it is refused too.
		over := pushBody("loggw-cap-over-"+strings.Repeat("x", bodyCap), "external")
		if code, err := e.do("POST", "/v1/logs", "application/json", over); err != nil || code != http.StatusRequestEntityTooLarge {
			t.Fatalf("just over the cap: status=%d err=%v, want 413", code, err)
		}
	})

	var burst floodResult
	t.Run("a burst far over the limit gets 429 beyond the burst and only the accepted part is forwarded", func(t *testing.T) {
		burst = e.flood("loggw-burst", 40, 0, 100<<10)
		t.Logf("burst: %d requests in %s: %v", burst.sent, burst.elapsed.Round(time.Millisecond), burst.codes)
		// burst 6 plus the first request, plus one per 10 s elapsed.
		maxOK := 7 + int(burst.elapsed.Seconds()/10)
		if got := len(burst.accepted); got < 7 || got > maxOK {
			t.Errorf("accepted %d, want 7..%d", got, maxOK)
		}
		if got := burst.codes[http.StatusTooManyRequests]; got != burst.sent-len(burst.accepted) {
			t.Errorf("429 count = %d, want %d: every request beyond the burst fails", got, burst.sent-len(burst.accepted))
		}
		// nodelay: refused at once, not held. 40 requests took well under the 10 s of one token.
		if burst.elapsed > 8*time.Second {
			t.Errorf("40 requests took %s: excess requests are being held", burst.elapsed)
		}
		e.assertForwardedWithinBudget(t, burst, maxOK)
	})

	t.Run("one more request is accepted after about 10 s and the next is refused", func(t *testing.T) {
		time.Sleep(11 * time.Second)
		marker := "loggw-after-refill"
		code, err := e.do("POST", "/v1/logs", "application/json", pushBody(marker, "external"))
		if err != nil || code != http.StatusOK {
			t.Fatalf("after 11 s: status=%d err=%v, want 200", code, err)
		}
		if code, err := e.do("POST", "/v1/logs", "application/json", pushBody("loggw-after-refill-2", "external")); err != nil || code != http.StatusTooManyRequests {
			t.Fatalf("immediately after: status=%d err=%v, want 429", code, err)
		}
		e.waitFor(marker)
	})
}

// bodyCap is the request cap of the proxy and the receiver, 256 KiB.
const bodyCap = 256 << 10

type floodResult struct {
	prefix   string
	sent     int
	size     int
	elapsed  time.Duration
	codes    map[int]int
	accepted []string // markers answered 200
	refused  []string // markers answered 429
}

// flood sends n log pushes of about size bytes, gap apart (no gap: back to back).
func (e *dockerEnv) flood(prefix string, n int, gap time.Duration, size int) floodResult {
	res := floodResult{prefix: prefix, sent: n, size: size, codes: map[int]int{}}
	pad := strings.Repeat("x", size)
	start := time.Now()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%s-%02d-", prefix, i)
		code, err := e.do("POST", "/v1/logs", "application/json", pushBody(id+pad, "external"))
		if err != nil {
			e.t.Fatalf("%s %d: %v", prefix, i, err)
		}
		res.codes[code]++
		switch code {
		case http.StatusOK:
			res.accepted = append(res.accepted, id)
		case http.StatusTooManyRequests:
			res.refused = append(res.refused, id)
		}
		if gap > 0 {
			time.Sleep(gap)
		}
	}
	res.elapsed = time.Since(start)
	return res
}

// assertForwardedWithinBudget waits for the batch processor to flush, then
// checks that exactly the accepted pushes reached the fake Loki, and that the
// bytes forwarded do not exceed what the request budget allows at 256 KiB each.
func (e *dockerEnv) assertForwardedWithinBudget(t *testing.T, res floodResult, maxRequests int) {
	t.Helper()
	time.Sleep(8 * time.Second) // batch timeout is 5s
	var forwardedBytes int
	all := e.recorded()
	for _, r := range all {
		if bytes.Contains(r.Body, []byte(res.prefix+"-")) {
			forwardedBytes += len(r.Body)
		}
	}
	seen := func(id string) bool {
		for _, r := range all {
			if bytes.Contains(r.Body, []byte(id)) {
				return true
			}
		}
		return false
	}
	for _, id := range res.accepted {
		if !seen(id) {
			t.Errorf("accepted push %s never reached the fake Loki", id)
		}
	}
	for _, id := range res.refused {
		if seen(id) {
			t.Errorf("refused push %s reached the fake Loki", id)
		}
	}
	if budget := maxRequests * bodyCap; forwardedBytes > budget {
		t.Errorf("forwarded %d bytes, over the budget of %d", forwardedBytes, budget)
	}
	t.Logf("forwarded %d bytes for %d accepted pushes (budget %d)", forwardedBytes, len(res.accepted), maxRequests*bodyCap)
}

// aroundKey returns the bytes on both sides of the telemetry.origin key, for failure output.
func aroundKey(body []byte) []byte {
	key := []byte("telemetry.origin")
	i := bytes.Index(body, key)
	if i < 0 {
		return nil
	}
	return body[max(0, i-16):min(len(body), i+len(key)+16)]
}

func oversized() []byte {
	// A valid push whose body is far over the 256 KiB cap.
	pad := strings.Repeat("x", 2<<20)
	return pushBody(pad, "external")
}
