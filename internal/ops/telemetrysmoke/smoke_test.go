package telemetrysmoke

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sandtrap/platform/internal/controller"
	"github.com/sandtrap/platform/internal/controllerclient"
	"github.com/sandtrap/platform/internal/metadata"
	"github.com/sandtrap/platform/internal/ops/opexec"
)

// backgroundMetric is the success series the fixture's own 30s request creates.
const backgroundMetric = `{"data":{"result":[{"metric":{"fixture_outcome":"success"},"values":[[1,"7"]]}]}}`

const canary = "CANARY-secret-log-body-4f1c"

// fakeController serves the controller routes the check uses.
type fakeController struct {
	mu        sync.Mutex
	server    *httptest.Server
	results   map[string]string // signal -> backend JSON; missing means empty
	failQuery map[string]string // signal -> error message to return with HTTP 502
	queries   map[string][]string
	stall     map[string]bool // signal -> hold the response until the client gives up
	created   int
	destroyed int
	namespace string

	createStatus    int
	provisionStatus int
	inspectStatus   int
	destroyStatus   int
	destroyCode     string // error code for destroyStatus; default backend_error
	destroyHTML     bool   // answer destroyStatus with an HTML page instead of the JSON envelope
}

func newFakeController(t *testing.T) *fakeController {
	t.Helper()
	f := &fakeController{
		results:   map[string]string{},
		failQuery: map[string]string{},
		queries:   map[string][]string{},
	}
	mux := http.NewServeMux()
	view := func(w http.ResponseWriter, id, state string) {
		ns := f.namespace
		if ns == "" {
			ns = id
		}
		_ = json.NewEncoder(w).Encode(controller.SandboxView{Sandbox: metadata.Sandbox{ID: id, OwnerID: "alex", Namespace: ns, State: state}})
	}
	apiError := func(w http.ResponseWriter, status int, message string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "backend_error", "message": message}})
	}
	mux.HandleFunc("POST /api/v1/sandboxes", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.createStatus != 0 {
			apiError(w, f.createStatus, canary)
			return
		}
		f.created++
		w.WriteHeader(http.StatusCreated)
		var body struct{ ID string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		view(w, body.ID, "running")
	})
	mux.HandleFunc("POST /api/v1/sandboxes/{id}/resources", func(w http.ResponseWriter, r *http.Request) {
		if f.provisionStatus != 0 {
			apiError(w, f.provisionStatus, canary)
			return
		}
		w.WriteHeader(http.StatusCreated)
		view(w, r.PathValue("id"), "running")
	})
	mux.HandleFunc("GET /api/v1/sandboxes/{id}", func(w http.ResponseWriter, r *http.Request) {
		if f.inspectStatus != 0 {
			apiError(w, f.inspectStatus, canary)
			return
		}
		view(w, r.PathValue("id"), "running")
	})
	mux.HandleFunc("DELETE /api/v1/sandboxes/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.destroyStatus != 0 {
			if f.destroyHTML {
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(f.destroyStatus)
				_, _ = w.Write([]byte("<html><body>404 page not found</body></html>"))
				return
			}
			code := f.destroyCode
			if code == "" {
				code = "backend_error"
			}
			w.WriteHeader(f.destroyStatus)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": canary}})
			return
		}
		f.destroyed++
		view(w, r.PathValue("id"), "torn_down")
	})
	mux.HandleFunc("POST /api/v1/sandboxes/{id}/telemetry/query", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Signal, Query string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.queries[body.Signal] = append(f.queries[body.Signal], body.Query)
		stall := f.stall[body.Signal]
		message, fail := f.failQuery[body.Signal]
		result, ok := f.results[body.Signal]
		if body.Signal == SignalMetrics && !strings.Contains(body.Query, `fixture_outcome="failure"`) {
			// A query that is not limited to the marked request also sees the
			// fixture's background traffic.
			result, ok = backgroundMetric, true
		}
		f.mu.Unlock()
		if stall {
			<-r.Context().Done()
			return
		}
		if fail {
			apiError(w, http.StatusBadGateway, message)
			return
		}
		if !ok {
			result = `{"data":{"result":[]},"traces":[]}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sandbox_id":     r.PathValue("id"),
			"signal":         body.Signal,
			"scoped_query":   "scoped(" + body.Signal + "):" + body.Query,
			"applied_filter": "x",
			"result":         json.RawMessage(result),
		})
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeController) client() *controllerclient.Client {
	return &controllerclient.Client{BaseURL: f.server.URL, ActorID: "alex"}
}

func (f *fakeController) passAll() {
	f.results[SignalLogs] = `{"data":{"result":[{"stream":{"a":"b"},"values":[["1","` + canary + `"]]}]}}`
	f.results[SignalMetrics] = `{"data":{"result":[{"metric":{},"values":[[1,"0"],[2,"3"]]}]}}`
	f.results[SignalTraces] = `{"traces":[{"traceID":"abc","rootTraceName":"` + canary + `"}]}`
}

// fakeFixture is the workload behind the forwarder.
type fakeFixture struct {
	server  *httptest.Server
	mu      sync.Mutex
	work    []string // X-Request-ID of each /api/work call
	status  int
	stopped int
}

func newFakeFixture(t *testing.T) *fakeFixture {
	t.Helper()
	f := &fakeFixture{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/work" || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		f.work = append(f.work, r.Header.Get("X-Request-ID"))
		status := f.status
		f.mu.Unlock()
		if status == 0 {
			status = http.StatusOK
			if r.URL.Query().Get("fail") == "true" {
				status = http.StatusServiceUnavailable
			}
		}
		w.WriteHeader(status)
		if status == http.StatusServiceUnavailable {
			_ = json.NewEncoder(w).Encode(map[string]any{"request_id": r.Header.Get("X-Request-ID"), "status": "simulated_failure"})
			return
		}
		_, _ = w.Write([]byte(`{"status":"completed"}`))
	}))
	t.Cleanup(f.server.Close)
	return f
}

type fakeForwarder struct {
	fixture   *fakeFixture
	err       error
	namespace string
}

func (f *fakeForwarder) Forward(_ context.Context, namespace string) (string, func(), error) {
	f.namespace = namespace
	if f.err != nil {
		return "", nil, f.err
	}
	return f.fixture.server.URL, func() { f.fixture.mu.Lock(); f.fixture.stopped++; f.fixture.mu.Unlock() }, nil
}

// scriptedRunner answers kubectl Output calls.
type scriptedRunner struct {
	mu           sync.Mutex
	rolloutBlock bool     // rollout status waits until its context ends, like a pod that never gets ready
	podsJSON     string   // answer to `get pods`; empty means the command fails
	podsSeq      []string // when set, successive `get pods` answers; the last one repeats
	eventsJSON   string   // answer to `get events`; empty means the command fails
	podsErr      error
	rolloutFn    func(ctx context.Context) ([]byte, error)        // overrides the rollout answers
	podsFn       func(ctx context.Context, n int) (string, error) // overrides the pod answers; n counts calls from 1
	podCalls     int
	rolloutOut   string // output of a blocked rollout, for secret-leak tests
	eventsErr    error
	rolloutErr   error
	endpoint     string
	endpointErr  error
	commands     [][]string
	runStarted   chan struct{}
	runErr       error
	runReturnNow bool
}

func (r *scriptedRunner) Output(ctx context.Context, name string, args []string) ([]byte, error) {
	r.mu.Lock()
	r.commands = append(r.commands, append([]string{name}, args...))
	rolloutBlock, podsJSON, eventsJSON := r.rolloutBlock, r.podsJSON, r.eventsJSON
	rolloutFn, podsFn, rolloutOut := r.rolloutFn, r.podsFn, r.rolloutOut
	isPods := strings.Contains(strings.Join(args, " "), "get pods")
	if isPods {
		r.podCalls++
	}
	podCall := r.podCalls
	if strings.Contains(strings.Join(args, " "), "get pods") && len(r.podsSeq) > 0 {
		podsJSON = r.podsSeq[0]
		if len(r.podsSeq) > 1 {
			r.podsSeq = r.podsSeq[1:]
		}
	}
	r.mu.Unlock()
	joined := strings.Join(args, " ")
	switch {
	case strings.Contains(joined, "rollout status"):
		if rolloutFn != nil {
			return rolloutFn(ctx)
		}
		if rolloutBlock {
			<-ctx.Done()
			if rolloutOut == "" {
				rolloutOut = "Waiting for deployment rollout to finish: 0 of 1 updated replicas are available..."
			}
			return []byte(rolloutOut), ctx.Err()
		}
		return []byte("deployment successfully rolled out"), r.rolloutErr
	case strings.Contains(joined, "get pods"):
		if podsFn != nil {
			data, err := podsFn(ctx, podCall)
			return []byte(data), err
		}
		if r.podsErr != nil || podsJSON == "" {
			return nil, orError(r.podsErr, "pods unavailable")
		}
		return []byte(podsJSON), nil
	case strings.Contains(joined, "get events"):
		if r.eventsErr != nil || eventsJSON == "" {
			return nil, orError(r.eventsErr, "events unavailable")
		}
		return []byte(eventsJSON), nil
	case strings.Contains(joined, "jsonpath"):
		return []byte(r.endpoint), r.endpointErr
	}
	return nil, fmt.Errorf("unexpected command %s", joined)
}

func orError(err error, fallback string) error {
	if err != nil {
		return err
	}
	return errors.New(fallback)
}

// commandsMatching counts recorded kubectl calls whose arguments contain text.
func (r *scriptedRunner) commandsMatching(text string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.commands {
		if strings.Contains(strings.Join(c, " "), text) {
			n++
		}
	}
	return n
}

func (r *scriptedRunner) Run(ctx context.Context, spec opexec.Spec) error {
	r.mu.Lock()
	r.commands = append(r.commands, append([]string{spec.Name}, spec.Args...))
	r.mu.Unlock()
	if r.runStarted != nil {
		close(r.runStarted)
	}
	if r.runReturnNow {
		return r.runErr
	}
	<-ctx.Done()
	return ctx.Err()
}

func (r *scriptedRunner) LookPath(file string) (string, error) { return "/usr/bin/" + file, nil }

type harness struct {
	ctrl    *fakeController
	fixture *fakeFixture
	fwd     *fakeForwarder
	runner  *scriptedRunner
	out     *bytes.Buffer
	opts    Options
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{
		ctrl:    newFakeController(t),
		fixture: newFakeFixture(t),
		runner:  &scriptedRunner{endpoint: "http://collector.example.invalid:4318"},
		out:     &bytes.Buffer{},
	}
	h.ctrl.passAll()
	h.fwd = &fakeForwarder{fixture: h.fixture}
	h.opts = Options{
		Controller:     h.ctrl.client(),
		Runner:         h.runner,
		Forwarder:      h.fwd,
		Timeout:        300 * time.Millisecond,
		PollInterval:   5 * time.Millisecond,
		CleanupTimeout: time.Second,
		Stdout:         h.out,
		Now:            func() time.Time { return time.Date(2026, 12, 12, 10, 15, 0, 0, time.UTC) },
		Rand:           bytes.NewReader([]byte{0xab, 0xcd, 0xef, 0x01}),
	}
	return h
}

func (h *harness) run() error { return Run(context.Background(), h.opts) }

const wantMarker = "smoke-20261212-101500-abcdef01"

func line(out, prefix string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, prefix) {
			return l
		}
	}
	return ""
}

func TestAllSignalsPass(t *testing.T) {
	h := newHarness(t)
	if err := h.run(); err != nil {
		t.Fatalf("Run() = %v\n%s", err, h.out)
	}
	out := h.out.String()
	for _, want := range []string{
		"sandbox: " + wantMarker, "marker: " + wantMarker,
		"started: 2026-12-12T10:15:00Z", "finished: 2026-12-12T10:15:00Z",
		"sandbox cleanup: destroyed", "result: PASS (3 of 3 signals)",
		"matched on the sandbox ID",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	for signal, path := range map[string]string{SignalLogs: "/v1/logs", SignalMetrics: "/v1/metrics", SignalTraces: "/v1/traces"} {
		l := line(out, signal+":")
		if !strings.Contains(l, "PASS") || !strings.Contains(l, "endpoint=http://collector.example.invalid:4318"+path) || !strings.Contains(l, "query=scoped("+signal+")") {
			t.Errorf("%s line = %q", signal, l)
		}
	}
	if strings.Contains(out, canary) {
		t.Errorf("output leaked backend payload:\n%s", out)
	}
	if !strings.Contains(h.out.String(), wantMarker) {
		t.Error("marker missing")
	}

	if got := h.fixture.work; len(got) != 1 || got[0] != wantMarker {
		t.Errorf("fixture requests = %v, want exactly one with the marker", got)
	}
	if h.fixture.stopped != 1 {
		t.Errorf("forwarder stop called %d times", h.fixture.stopped)
	}
	if h.ctrl.created != 1 || h.ctrl.destroyed != 1 {
		t.Errorf("created=%d destroyed=%d", h.ctrl.created, h.ctrl.destroyed)
	}
	if got := h.ctrl.queries[SignalLogs]; len(got) != 1 || got[0] != `| request_id="`+wantMarker+`"` {
		t.Errorf("log queries = %v", got)
	}
	if got := h.ctrl.queries[SignalTraces]; len(got) != 1 || got[0] != `{ span.request.id = "`+wantMarker+`" }` {
		t.Errorf("trace queries = %v", got)
	}
	if got := h.ctrl.queries[SignalMetrics]; len(got) != 1 || got[0] != `sandtrap_fixture_requests_total{fixture_outcome="failure"}` {
		t.Errorf("metric queries = %v", got)
	}
	if h.fwd.namespace != wantMarker {
		t.Errorf("forward namespace = %q", h.fwd.namespace)
	}
}

func TestOneSignalMissingStillReportsOthers(t *testing.T) {
	h := newHarness(t)
	delete(h.ctrl.results, SignalTraces)
	err := h.run()
	if !errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v, want ErrSignalsFailed", err)
	}
	out := h.out.String()
	if l := line(out, "traces:"); !strings.Contains(l, "FAIL") || !strings.Contains(l, "not found within 300ms") {
		t.Errorf("traces line = %q", l)
	}
	for _, signal := range []string{SignalLogs, SignalMetrics} {
		if l := line(out, signal+":"); !strings.Contains(l, "PASS") {
			t.Errorf("%s line = %q", signal, l)
		}
	}
	if !strings.Contains(out, "result: FAIL (1 of 3 signals)") {
		t.Errorf("output:\n%s", out)
	}
	if h.ctrl.destroyed != 1 {
		t.Errorf("destroyed = %d", h.ctrl.destroyed)
	}
	if len(h.ctrl.queries[SignalTraces]) < 2 {
		t.Errorf("traces were not polled: %d", len(h.ctrl.queries[SignalTraces]))
	}
	if len(h.ctrl.queries[SignalLogs]) != 1 {
		t.Errorf("passed signal was polled again: %d", len(h.ctrl.queries[SignalLogs]))
	}
}

func TestBackgroundMetricDoesNotPassTheMarkedCheck(t *testing.T) {
	h := newHarness(t)
	// The marked request's metric never arrived. Only background traffic exists.
	h.ctrl.results[SignalMetrics] = `{"data":{"result":[]}}`
	if err := h.run(); !errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v", err)
	}
	out := h.out.String()
	if l := line(out, "metrics:"); !strings.Contains(l, "FAIL") {
		t.Errorf("metrics line = %q", l)
	}
	if l := line(out, "logs:"); !strings.Contains(l, "PASS") {
		t.Errorf("logs line = %q", l)
	}
	if !strings.Contains(out, "result: FAIL (1 of 3 signals)") {
		t.Errorf("output:\n%s", out)
	}
}

func TestMarkedRequestIsTheControlledFailure(t *testing.T) {
	h := newHarness(t)
	if err := h.run(); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	if len(h.fixture.work) != 1 || h.fixture.work[0] != wantMarker {
		t.Errorf("fixture requests = %v", h.fixture.work)
	}
}

func TestMetricBelowOneFails(t *testing.T) {
	h := newHarness(t)
	h.ctrl.results[SignalMetrics] = `{"data":{"result":[{"value":[1,"0"]}]}}`
	if err := h.run(); !errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v", err)
	}
	if l := line(h.out.String(), "metrics:"); !strings.Contains(l, "FAIL") {
		t.Errorf("metrics line = %q", l)
	}
}

func TestQueryErrorsAreSanitised(t *testing.T) {
	h := newHarness(t)
	h.ctrl.failQuery[SignalLogs] = canary + strings.Repeat(" body", 100)
	h.ctrl.results[SignalMetrics] = `{"data":{"result":"x"}}`
	err := h.run()
	if !errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v", err)
	}
	out := h.out.String()
	if strings.Contains(out, canary) {
		t.Errorf("output leaked error body:\n%s", out)
	}
	if l := line(out, "logs:"); !strings.Contains(l, "FAIL") || !strings.Contains(l, "controller HTTP 502 (backend_error)") {
		t.Errorf("logs line = %q", l)
	}
	if l := line(out, "logs:"); !strings.Contains(l, "submitted_query=| request_id=\""+wantMarker+"\"") || strings.Contains(l, "query=none") {
		t.Errorf("failed query was not reported: %q", l)
	}
	if l := line(out, "metrics:"); !strings.Contains(l, "FAIL") || !strings.Contains(l, "unreadable response") {
		t.Errorf("metrics line = %q", l)
	}
	if l := line(out, "traces:"); !strings.Contains(l, "PASS") {
		t.Errorf("traces line = %q", l)
	}
}

func TestStalledSignalDoesNotHideOthers(t *testing.T) {
	h := newHarness(t)
	h.opts.Timeout = 600 * time.Millisecond
	h.ctrl.stall = map[string]bool{SignalLogs: true}
	if err := h.run(); !errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v", err)
	}
	out := h.out.String()
	if l := line(out, "logs:"); !strings.Contains(l, "FAIL") || !strings.Contains(l, "no response before the deadline") {
		t.Errorf("logs line = %q", l)
	}
	for _, signal := range []string{"metrics:", "traces:"} {
		if l := line(out, signal); !strings.Contains(l, "PASS") {
			t.Errorf("%s line = %q", signal, l)
		}
	}
	if !strings.Contains(out, "result: FAIL (1 of 3 signals)") {
		t.Errorf("output:\n%s", out)
	}
}

func TestCleanupHappensOnSetupFailure(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*harness)
		want   string
	}{
		{"provision", func(h *harness) { h.ctrl.provisionStatus = 500 }, "provision fixture: controller HTTP 500 (backend_error)"},
		{"inspect", func(h *harness) { h.ctrl.inspectStatus = 404 }, "inspect sandbox: controller HTTP 404"},
		{"rollout", func(h *harness) { h.runner.rolloutErr = errors.New("timed out") }, "fixture deployment did not become ready within 300ms"},
		{"forward", func(h *harness) { h.fwd.err = errors.New("no port") }, "port-forward to fixture: no port"},
		{"fixture status", func(h *harness) { h.fixture.status = 200 }, "fixture request returned HTTP 200"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h := newHarness(t)
			test.mutate(h)
			if err := h.run(); !errors.Is(err, ErrSignalsFailed) {
				t.Fatalf("Run() = %v", err)
			}
			out := h.out.String()
			if !strings.Contains(out, test.want) {
				t.Errorf("output lacks %q:\n%s", test.want, out)
			}
			if h.ctrl.destroyed != 1 {
				t.Errorf("destroyed = %d, want 1", h.ctrl.destroyed)
			}
			for _, signal := range []string{SignalLogs, SignalMetrics, SignalTraces} {
				if l := line(out, signal+":"); !strings.Contains(l, "FAIL") || !strings.Contains(l, "not queried") {
					t.Errorf("%s line = %q", signal, l)
				}
			}
			if strings.Contains(out, canary) {
				t.Errorf("output leaked body:\n%s", out)
			}
			if len(h.ctrl.queries) != 0 {
				t.Errorf("telemetry was queried after setup failure: %v", h.ctrl.queries)
			}
		})
	}
}

func TestCreateFailureStillAttemptsDestroy(t *testing.T) {
	h := newHarness(t)
	h.ctrl.createStatus = 500
	if err := h.run(); !errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v", err)
	}
	if !strings.Contains(h.out.String(), "create sandbox: controller HTTP 500") {
		t.Errorf("output:\n%s", h.out)
	}
	if strings.Contains(h.out.String(), canary) {
		t.Error("leaked body")
	}
}

func TestKeepSkipsDestroy(t *testing.T) {
	h := newHarness(t)
	h.opts.Keep = true
	if err := h.run(); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	if h.ctrl.destroyed != 0 {
		t.Errorf("destroyed = %d", h.ctrl.destroyed)
	}
	if !strings.Contains(h.out.String(), "sandbox cleanup: kept (--keep)") {
		t.Errorf("output:\n%s", h.out)
	}
}

func TestDestroyFailureFailsTheRun(t *testing.T) {
	h := newHarness(t)
	h.ctrl.destroyStatus = 500
	err := h.run()
	if !errors.Is(err, ErrCleanupFailed) || errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v", err)
	}
	out := h.out.String()
	if !strings.Contains(out, "FAILED to confirm destroy of sandbox "+wantMarker+" (controller HTTP 500") || strings.Contains(out, canary) || strings.Contains(err.Error(), canary) {
		t.Errorf("output:\n%s", out)
	}
	if !strings.Contains(out, "may still be running") || strings.Contains(out, "PASS (3 of 3") {
		t.Errorf("output:\n%s", out)
	}
	if !strings.Contains(out, "result: FAIL (cleanup: sandbox "+wantMarker+" may be left behind)") {
		t.Errorf("output:\n%s", out)
	}
	// The three signal results are kept.
	for _, signal := range []string{"logs:", "metrics:", "traces:"} {
		if l := line(out, signal); !strings.Contains(l, "PASS") {
			t.Errorf("%s line = %q", signal, l)
		}
	}
}

func TestDestroyNotFoundMeansNothingLeftBehind(t *testing.T) {
	h := newHarness(t)
	h.ctrl.createStatus = 503
	h.ctrl.destroyStatus = 404
	h.ctrl.destroyCode = "sandbox_not_found"
	err := h.run()
	if !errors.Is(err, ErrSignalsFailed) || errors.Is(err, ErrCleanupFailed) {
		t.Fatalf("Run() = %v", err)
	}
	out := h.out.String()
	if !strings.Contains(out, "nothing was left behind") || strings.Contains(out, "may still be running") || strings.Contains(out, "(cleanup:") {
		t.Errorf("output:\n%s", out)
	}
}

func TestUnrecognizedNotFoundIsNotConfirmedCleanup(t *testing.T) {
	cases := map[string]func(*harness){
		"proxy html page":        func(h *harness) { h.ctrl.destroyHTML = true },
		"json 404, other code":   func(h *harness) { h.ctrl.destroyCode = "route_not_found" },
		"json 404, default code": func(h *harness) {},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t) // all three signals pass
			h.ctrl.destroyStatus = 404
			setup(h)
			err := h.run()
			if !errors.Is(err, ErrCleanupFailed) {
				t.Fatalf("Run() = %v", err)
			}
			out := h.out.String()
			if strings.Contains(out, "nothing was left behind") || !strings.Contains(out, "may still be running") ||
				!strings.Contains(out, "result: FAIL (cleanup: sandbox "+wantMarker+" may be left behind)") {
				t.Errorf("output:\n%s", out)
			}
		})
	}
}

func TestRecoveryCommandNamesControllerWhenFlagGiven(t *testing.T) {
	h := newHarness(t)
	h.opts.ControllerFlagGiven = true
	h.ctrl.destroyStatus = 500
	_ = h.run()
	if !strings.Contains(h.out.String(), "sandtrap sandbox destroy --id "+wantMarker+" --controller-url") {
		t.Errorf("output:\n%s", h.out)
	}
}

func buildSandtrapCLI(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "sandtrap")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "github.com/sandtrap/platform/cmd/sandtrap")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return binary
}

// TestMalformedRedirectTokenIsNotPrintedByTheCLI replays the review case: the
// Location has an invalid path escape and an apostrophe before the token.
func TestMalformedRedirectTokenIsNotPrintedByTheCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the sandtrap CLI")
	}
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://127.0.0.1:1/bad%zz/path?note='x&token=dummy-malformed-token")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)
	cmd := exec.CommandContext(t.Context(), buildSandtrapCLI(t), "sandbox", "list", "--controller-url", redirector.URL)
	cmd.Env = append(os.Environ(), "SANDTRAP_CONTROLLER_URL=")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected a failure:\n%s", out)
	}
	if strings.Contains(string(out), "dummy-malformed-token") || strings.Contains(string(out), "token=") {
		t.Errorf("token leaked:\n%s", out)
	}
}

// TestRecoveryCommandRunsInTheRealCLI builds cmd/sandtrap and runs the printed
// command against a fake controller, so the printed flags cannot drift from the
// ones the CLI reads.
func TestRecoveryCommandRunsInTheRealCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the sandtrap CLI")
	}
	ctrl := newFakeController(t)
	binary := buildSandtrapCLI(t)
	fields := strings.Fields(recoveryCommand("smoke-recovery-1", false))
	if fields[0] != "sandtrap" {
		t.Fatalf("command = %v", fields)
	}
	args := append(fields[1:], "--controller-url", ctrl.server.URL)
	cmd := exec.CommandContext(t.Context(), binary, args...)
	cmd.Env = append(os.Environ(), "SANDTRAP_CONTROLLER_URL=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("printed command failed: %v\n%s", err, out)
	}
	if ctrl.destroyed != 1 {
		t.Errorf("destroyed = %d", ctrl.destroyed)
	}
}

func TestDestroyFailureAfterSignalFailureReportsBoth(t *testing.T) {
	h := newHarness(t)
	h.ctrl.destroyStatus = 500
	delete(h.ctrl.results, SignalLogs)
	err := h.run()
	if !errors.Is(err, ErrCleanupFailed) || !errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v", err)
	}
	if !strings.Contains(h.out.String(), "result: FAIL (1 of 3 signals; cleanup: sandbox") {
		t.Errorf("output:\n%s", h.out)
	}
}

func TestNamespaceComesFromInspectedSandbox(t *testing.T) {
	h := newHarness(t)
	h.ctrl.namespace = "custom-ns"
	if err := h.run(); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	if h.fwd.namespace != "custom-ns" {
		t.Errorf("namespace = %q", h.fwd.namespace)
	}
	found := false
	for _, c := range h.runner.commands {
		if strings.Contains(strings.Join(c, " "), "-n custom-ns rollout status deployment/sandtrap-http-fixture") {
			found = true
		}
	}
	if !found {
		t.Errorf("rollout command not found: %v", h.runner.commands)
	}
}

func TestEndpointUnknownDoesNotFailSignals(t *testing.T) {
	for _, test := range []struct {
		name     string
		endpoint string
		err      error
		want     string
	}{
		{"read error", "", errors.New("boom"), "unknown (could not read the fixture Deployment)"},
		{"empty", "  ", nil, "unknown (OTEL_EXPORTER_OTLP_ENDPOINT is not set)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newHarness(t)
			h.runner.endpoint, h.runner.endpointErr = test.endpoint, test.err
			if err := h.run(); err != nil {
				t.Fatalf("Run() = %v", err)
			}
			if !strings.Contains(h.out.String(), test.want) {
				t.Errorf("output:\n%s", h.out)
			}
		})
	}
}

func TestContextCancelStillCleansUp(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	h.ctrl.results = map[string]string{}
	h.opts.Timeout = time.Minute
	go func() { time.Sleep(30 * time.Millisecond); cancel() }()
	if err := Run(ctx, h.opts); !errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v", err)
	}
	if h.ctrl.destroyed != 1 {
		t.Errorf("destroyed = %d", h.ctrl.destroyed)
	}
}

func TestMarkerIsValidSandboxID(t *testing.T) {
	marker, err := NewMarker(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), bytes.NewReader([]byte{1, 2, 3, 4}))
	if err != nil {
		t.Fatal(err)
	}
	if marker != "smoke-20260102-030405-01020304" {
		t.Errorf("marker = %q", marker)
	}
	if !regexp.MustCompile(`^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$`).MatchString(marker) || len(marker) > 63 {
		t.Errorf("marker %q is not a DNS label", marker)
	}
	if _, err := NewMarker(time.Now(), bytes.NewReader(nil)); err == nil {
		t.Error("NewMarker succeeded without randomness")
	}
}

func TestRunFailsWhenRandomnessFails(t *testing.T) {
	h := newHarness(t)
	h.opts.Rand = bytes.NewReader(nil)
	if err := h.run(); err == nil || errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v", err)
	}
}

func TestDefaultsFillIn(t *testing.T) {
	var o Options
	o.defaults()
	if o.Timeout != defaultTimeout || o.PollInterval != defaultPollInterval || o.CleanupTimeout != defaultCleanup {
		t.Errorf("durations = %v %v %v", o.Timeout, o.PollInterval, o.CleanupTimeout)
	}
	if o.Runner == nil || o.HTTP == nil || o.Forwarder == nil || o.Stdout == nil || o.Now == nil || o.Rand == nil {
		t.Errorf("defaults missing: %+v", o)
	}
}

func TestCountParsers(t *testing.T) {
	tests := []struct {
		name  string
		count func(json.RawMessage) (int, error)
		body  string
		want  int
		bad   bool
	}{
		{"loki two", countLoki, `{"data":{"result":[{},{}]}}`, 2, false},
		{"loki empty", countLoki, `{"data":{"result":[]}}`, 0, false},
		{"loki bad", countLoki, `x`, 0, true},
		{"tempo one", countTempo, `{"traces":[{}]}`, 1, false},
		{"tempo none", countTempo, `{"traces":[]}`, 0, false},
		{"tempo bad", countTempo, `x`, 0, true},
		{"prom range", countPrometheus, `{"data":{"result":[{"values":[[1,"0"],[2,"1"]]},{"values":[[1,"0"]]}]}}`, 1, false},
		{"prom instant", countPrometheus, `{"data":{"result":[{"value":[1,"2.5"]}]}}`, 1, false},
		{"prom low", countPrometheus, `{"data":{"result":[{"value":[1,"0.5"]}]}}`, 0, false},
		{"prom malformed sample", countPrometheus, `{"data":{"result":[{"value":[1]},{"value":[1,5]},{"value":[1,"x"]}]}}`, 0, false},
		{"prom bad", countPrometheus, `x`, 0, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := test.count(json.RawMessage(test.body))
			if (err != nil) != test.bad || got != test.want {
				t.Fatalf("got %d, %v; want %d, bad=%v", got, err, test.want, test.bad)
			}
		})
	}
}

func TestTransportErrorsDoNotPrintURLUserinfo(t *testing.T) {
	h := newHarness(t)
	h.opts.Controller = &controllerclient.Client{BaseURL: "http://review-user:review-pass@127.0.0.1:1", ActorID: "alex"}
	err := h.run()
	if err == nil {
		t.Fatal("Run() = nil")
	}
	for _, text := range []string{h.out.String(), err.Error()} {
		if strings.Contains(text, "review-user") || strings.Contains(text, "review-pass") {
			t.Errorf("credentials leaked:\n%s", text)
		}
	}
	if !strings.Contains(h.out.String(), "result: FAIL") {
		t.Errorf("output:\n%s", h.out)
	}
}

func TestRedirectQueryTokenIsNotPrinted(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, deadURL+"/moved?access_token=dummy-redirect-token", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)
	h := newHarness(t)
	h.opts.Controller = &controllerclient.Client{BaseURL: redirector.URL, ActorID: "alex"}
	err := h.run()
	if err == nil {
		t.Fatal("Run() = nil")
	}
	for _, text := range []string{h.out.String(), err.Error()} {
		if strings.Contains(text, "dummy-redirect-token") || strings.Contains(text, "access_token") {
			t.Errorf("token leaked:\n%s", text)
		}
	}
}

func TestSanitizeAndDescribe(t *testing.T) {
	long := errors.New("line one\n\tline two " + strings.Repeat("x", 300))
	got := sanitize(long)
	if strings.ContainsAny(got, "\n\t") || len(got) > maxErrorLength+3 || !strings.HasSuffix(got, "...") {
		t.Errorf("sanitize = %q", got)
	}
	if got := describe(&controllerclient.APIError{Status: 500, Message: canary}); got != "controller HTTP 500" {
		t.Errorf("describe = %q", got)
	}
	if got := describe(&controllerclient.APIError{Status: 500, Code: "bad code!\n" + canary[:3], Message: canary}); strings.ContainsAny(got, "! \n") && strings.Contains(got, canary) {
		t.Errorf("describe = %q", got)
	}
	if got := describe(errors.New("plain")); got != "plain" {
		t.Errorf("describe = %q", got)
	}
	if orNone("") != "none" || orNone("x") != "x" {
		t.Error("orNone")
	}
}

// podsJSON builds `kubectl get pods -o json` output for one fixture pod. The
// message is a free-form field that the report must never print.
func podsJSON(phase, reason, message string) string {
	return fmt.Sprintf(`{"items":[{"metadata":{"name":"sandtrap-http-fixture-abc"},"status":{"phase":%q,"containerStatuses":[{"name":"http-api","restartCount":2,"state":{"waiting":{"reason":%q,"message":%q}},"lastState":{"terminated":{"reason":"Error","exitCode":1,"message":%q}}}]}}]}`, phase, reason, message, message)
}

const (
	secretPath   = "SECRET-PATH-TOKEN-91ac"
	secretBearer = "SECRET-BEARER-7f3e"
	secretStderr = "SECRET-STDERR-TOKEN-55d0"
	secretWait   = "SECRET-WAITING-3b21"
)

var pullEventsJSON = fmt.Sprintf(`{"items":[
{"type":"Normal","reason":"Scheduled","message":"Successfully assigned","count":1,"lastTimestamp":"2026-12-12T10:15:01Z","involvedObject":{"kind":"Pod","name":"sandtrap-http-fixture-abc"}},
{"type":"Normal","reason":"Pulling","message":"Pulling image https://registry.example.invalid/v2/%s/blobs","count":1,"lastTimestamp":"2026-12-12T10:15:02Z","involvedObject":{"kind":"Pod","name":"sandtrap-http-fixture-abc"}},
{"type":"Warning","reason":"Failed","message":"Authorization: Bearer %s","count":3,"lastTimestamp":"2026-12-12T10:15:03Z","involvedObject":{"kind":"Pod","name":"sandtrap-http-fixture-abc"}},
{"type":"Warning","reason":"BackOff","message":"Back-off pulling image","count":4,"lastTimestamp":"2026-12-12T10:15:04Z","involvedObject":{"kind":"Pod","name":"sandtrap-http-fixture-abc"}}]}`, secretPath, secretBearer)

var pullMessage = fmt.Sprintf(`Back-off pulling image "registry.example.invalid/%s/fixture@sha256:abc": pull access denied; token=%s`, secretPath, secretWait)

func assertNoSecrets(t *testing.T, out string) {
	t.Helper()
	for _, secret := range []string{secretPath, secretBearer, secretStderr, secretWait, "pull access denied", "Authorization"} {
		if strings.Contains(out, secret) {
			t.Errorf("free-form text %q reached the report:\n%s", secret, out)
		}
	}
}

func TestImagePullFailureFailsFastWithReasonAndHint(t *testing.T) {
	h := newHarness(t)
	h.opts.Timeout = time.Minute // the run must not need it
	h.runner.rolloutBlock = true
	h.runner.rolloutOut = "error: " + secretStderr
	h.runner.podsJSON = podsJSON("Pending", "ImagePullBackOff", pullMessage)
	h.runner.eventsJSON = pullEventsJSON
	start := time.Now()
	if err := h.run(); !errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v", err)
	}
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Errorf("took %s, want an early stop", elapsed)
	}
	out := h.out.String()
	t.Logf("output:\n%s", out)
	for _, want := range []string{
		"image pull failure",
		"phase=Pending",
		"waiting reason=ImagePullBackOff",
		"restarts=2",
		"summary: image pull was denied or the image does not exist",
		"Warning Failed Pod/pod#1 x3",
		"rollout status was cancelled by the smoke check",
		"go run ./cmd/sandtrap-ops fixture prepare",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q", want)
		}
	}
	assertNoSecrets(t, out)
	if h.ctrl.destroyed != 1 {
		t.Errorf("destroyed = %d, want 1", h.ctrl.destroyed)
	}
	if n := h.runner.commandsMatching("get pods"); n < 3 {
		t.Errorf("pods read %d times, want at least 2 polls and the diagnostics", n)
	}
}

func TestTransientPullErrorDoesNotStopTheWait(t *testing.T) {
	// One ErrImagePull, then the pod recovers: the wait must go on to the timeout.
	h := newHarness(t)
	h.runner.rolloutBlock = true
	h.runner.podsSeq = []string{
		podsJSON("Pending", "ErrImagePull", pullMessage),
		podsJSON("Pending", "ContainerCreating", ""),
	}
	h.opts.Timeout = 150 * time.Millisecond
	if err := h.run(); !errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v", err)
	}
	if !strings.Contains(h.out.String(), "did not become ready within 150ms") || strings.Contains(h.out.String(), "stopped waiting early") {
		t.Errorf("a single ErrImagePull stopped the wait:\n%s", h.out)
	}
}

func TestPullFailureExitCodeAndKeepBehaviourUnchanged(t *testing.T) {
	h := newHarness(t)
	h.opts.Keep = true
	h.runner.rolloutBlock = true
	h.runner.podsJSON = podsJSON("Pending", "ErrImagePull", pullMessage)
	h.runner.eventsJSON = pullEventsJSON
	if err := h.run(); !errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v", err)
	}
	if h.ctrl.destroyed != 0 || !strings.Contains(h.out.String(), "sandbox cleanup: kept (--keep)") {
		t.Errorf("--keep not honoured:\n%s", h.out)
	}
}

func TestCrashLoopWaitsForTimeoutAndPrintsReason(t *testing.T) {
	h := newHarness(t)
	h.opts.Timeout = 150 * time.Millisecond
	h.runner.rolloutBlock = true
	h.runner.podsJSON = podsJSON("Running", "CrashLoopBackOff", "back-off "+secretWait)
	h.runner.eventsJSON = pullEventsJSON
	start := time.Now()
	if err := h.run(); !errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v", err)
	}
	if elapsed := time.Since(start); elapsed < h.opts.Timeout {
		t.Errorf("stopped after %s, before the %s timeout", elapsed, h.opts.Timeout)
	}
	out := h.out.String()
	t.Logf("output:\n%s", out)
	for _, want := range []string{"did not become ready within 150ms", "waiting reason=CrashLoopBackOff", "last terminated reason=Error exit=1", "summary: container is crash-looping"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q", want)
		}
	}
	if strings.Contains(out, "fixture prepare") {
		t.Errorf("crash loop must not suggest fixture prepare:\n%s", out)
	}
	assertNoSecrets(t, out)
}

func TestDiagnosticsFailureDoesNotMaskOriginalError(t *testing.T) {
	h := newHarness(t)
	h.opts.Timeout = 100 * time.Millisecond
	h.runner.rolloutBlock = true // pods and events both fail
	h.runner.podsErr = errors.New("connection refused " + secretStderr)
	h.runner.eventsErr = errors.New("forbidden " + secretStderr)
	if err := h.run(); !errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v", err)
	}
	out := h.out.String()
	for _, want := range []string{"did not become ready within 100ms", "later pod snapshot unavailable: kubectl get pods failed (connection refused)", "events unavailable: kubectl get events failed (forbidden)", "see `kubectl -n "} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	assertNoSecrets(t, out)
	if h.ctrl.destroyed != 1 {
		t.Errorf("destroyed = %d, want 1", h.ctrl.destroyed)
	}
}

func TestKubectlStderrIsClassifiedNotPrinted(t *testing.T) {
	h := newHarness(t)
	h.runner.rolloutErr = errors.New("error: " + secretStderr + " the server could not find the requested resource (NotFound)")
	if err := h.run(); !errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v", err)
	}
	out := h.out.String()
	if !strings.Contains(out, "rollout status failed on its own (not found)") {
		t.Errorf("class missing:\n%s", out)
	}
	assertNoSecrets(t, out)
}

func TestSecretsInEveryDiagnosticSourceStayOut(t *testing.T) {
	h := newHarness(t)
	h.opts.Timeout = 100 * time.Millisecond
	h.runner.rolloutBlock = true
	h.runner.rolloutOut = "Unable to connect: bearer " + secretStderr
	h.runner.podsJSON = podsJSON("Running", "CrashLoopBackOff", "https://u:p@registry.example.invalid/"+secretPath+" "+secretWait)
	h.runner.eventsJSON = pullEventsJSON
	_ = h.run()
	assertNoSecrets(t, h.out.String())
}

func TestHappyPathPrintsNoDiagnostics(t *testing.T) {
	h := newHarness(t)
	if err := h.run(); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	if strings.Contains(h.out.String(), "fixture diagnostics") {
		t.Errorf("diagnostics printed on success:\n%s", h.out)
	}
	if n := h.runner.commandsMatching("get events"); n != 0 {
		t.Errorf("events read %d times on success", n)
	}
}

// A slow pod poll must not turn a rollout that finished before the deadline
// into a failure: the watcher's result wins and the poll is interrupted.
func TestSlowPodPollDoesNotOverrideOnTimeRolloutSuccess(t *testing.T) {
	h := newHarness(t)
	h.opts.Timeout = 5 * time.Second
	pollStarted := make(chan struct{})
	pollCancelled := make(chan struct{})
	h.runner.rolloutFn = func(ctx context.Context) ([]byte, error) {
		select {
		case <-pollStarted: // finish while the first poll is in flight
			return []byte("deployment successfully rolled out"), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	var once sync.Once
	h.runner.podsFn = func(ctx context.Context, n int) (string, error) {
		once.Do(func() { close(pollStarted) })
		<-ctx.Done() // a poll that would outlast the whole run
		select {
		case <-pollCancelled:
		default:
			close(pollCancelled)
		}
		return "", ctx.Err()
	}
	start := time.Now()
	if err := h.run(); err != nil {
		t.Fatalf("Run() = %v\n%s", err, h.out)
	}
	if time.Since(start) > 4*time.Second {
		t.Errorf("took %s: the poll was not interrupted", time.Since(start))
	}
	select {
	case <-pollCancelled:
	default:
		t.Error("the in-flight poll was not cancelled when the rollout finished")
	}
}

// An independent rollout error must not be hidden by an image pull verdict.
func TestIndependentRolloutErrorIsReportedWithPullVerdict(t *testing.T) {
	h := newHarness(t)
	h.opts.Timeout = 5 * time.Second
	failRollout := make(chan struct{})
	h.runner.rolloutFn = func(ctx context.Context) ([]byte, error) {
		select {
		case <-failRollout:
			return []byte("error: " + secretStderr + " forbidden"), errors.New("exit status 23")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	h.runner.eventsJSON = pullEventsJSON
	h.runner.podsFn = func(ctx context.Context, n int) (string, error) {
		switch n {
		case 1:
			return podsJSON("Pending", "ErrImagePull", pullMessage), nil
		case 2: // the second poll is in flight when the rollout fails
			close(failRollout)
			<-ctx.Done()
			return "", ctx.Err()
		}
		return podsJSON("Pending", "ImagePullBackOff", pullMessage), nil
	}
	if err := h.run(); !errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v", err)
	}
	out := h.out.String()
	t.Logf("output:\n%s", out)
	for _, want := range []string{"rollout status failed on its own (forbidden)", "reason=ErrImagePull", "fixture prepare"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q", want)
		}
	}
	assertNoSecrets(t, out)
}

// The reason and the hint come from the polls that triggered the stop, not from
// a third read that can be empty or fail.
func TestTriggeringObservationSurvivesAnEmptyOrFailedThirdRead(t *testing.T) {
	for name, third := range map[string]func() (string, error){
		"empty":  func() (string, error) { return `{"items":[]}`, nil },
		"failed": func() (string, error) { return "", errors.New("connection refused") },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.opts.Timeout = time.Minute
			h.runner.rolloutBlock = true
			h.runner.podsFn = func(ctx context.Context, n int) (string, error) {
				if n <= 2 {
					return podsJSON("Pending", "ImagePullBackOff", pullMessage), nil
				}
				return third()
			}
			if err := h.run(); !errors.Is(err, ErrSignalsFailed) {
				t.Fatalf("Run() = %v", err)
			}
			out := h.out.String()
			for _, want := range []string{"waiting reason=ImagePullBackOff", "summary: image pull was denied", "fixture prepare"} {
				if !strings.Contains(out, want) {
					t.Errorf("output lacks %q:\n%s", want, out)
				}
			}
		})
	}
}

const (
	jwtToken    = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJzZWNyZXQifQ.c2lnbmF0dXJl"
	dottedToken = "tok.opaque.bearer.9f8e7d"
)

// Every string field read from the API is planted with a token. Only allowlisted
// values and validated object names may print.
func TestNoAPIStringReachesTheReportUnlessKnown(t *testing.T) {
	for _, secret := range []string{jwtToken, dottedToken} {
		h := newHarness(t)
		h.opts.Timeout = 100 * time.Millisecond
		h.runner.rolloutBlock = true
		h.runner.podsJSON = fmt.Sprintf(`{"items":[{"metadata":{"name":%[1]q},"status":{"phase":%[1]q,"containerStatuses":[{"name":%[1]q,"restartCount":1,"state":{"waiting":{"reason":%[1]q}},"lastState":{"terminated":{"reason":%[1]q,"exitCode":3}}}]}}]}`, secret)
		h.runner.eventsJSON = fmt.Sprintf(`{"items":[{"type":%[1]q,"reason":%[1]q,"count":2,"lastTimestamp":"2026-12-12T10:15:01Z","involvedObject":{"kind":%[1]q,"name":%[1]q}},{"type":"Warning","reason":%[1]q,"count":2,"lastTimestamp":"2026-12-12T10:15:02Z","involvedObject":{"kind":"Pod","name":%[1]q}}]}`, secret)
		_ = h.run()
		out := h.out.String()
		if strings.Contains(out, secret) || strings.Contains(out, "opaque") || strings.Contains(out, "eyJ") {
			t.Errorf("planted token %q reached the report:\n%s", secret, out)
		}
		for _, want := range []string{"pod#1", "<container>", "phase=other", "waiting reason=other", "<object>"} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q:\n%s", want, out)
			}
		}
	}
}

func TestOtherAPIDerivedValuesAreNotPrintedEither(t *testing.T) {
	h := newHarness(t)
	h.opts.Timeout = 100 * time.Millisecond
	h.ctrl.namespace = jwtToken
	h.runner.rolloutBlock = true
	_ = h.run()
	if strings.Contains(h.out.String(), jwtToken) {
		t.Errorf("namespace from the controller reached the report:\n%s", h.out)
	}
}

// Modern events carry series.count and series.lastObservedTime and no count.
func TestModernEventSeriesCountAndOrder(t *testing.T) {
	h := newHarness(t)
	h.opts.Timeout = 100 * time.Millisecond
	h.runner.rolloutBlock = true
	h.runner.podsJSON = podsJSON("Pending", "ImagePullBackOff", "")
	h.runner.eventsJSON = `{"items":[
{"type":"Warning","reason":"BackOff","series":{"count":17,"lastObservedTime":"2026-12-12T10:20:00.123456Z"},"eventTime":"2026-12-12T10:00:00.000000Z","involvedObject":{"kind":"Pod","name":"sandtrap-http-fixture-abc"}},
{"type":"Normal","reason":"Scheduled","lastTimestamp":"2026-12-12T10:10:00Z","involvedObject":{"kind":"Pod","name":"sandtrap-http-fixture-abc"}},
{"type":"Normal","reason":"Pulling","count":0,"eventTime":"2026-12-12T10:11:00.000000Z","involvedObject":{"kind":"Pod","name":"sandtrap-http-fixture-abc"}},
{"type":"Normal","reason":"Pulled","lastTimestamp":"2026-12-12T10:12:00Z","involvedObject":{"kind":"Pod","name":"sandtrap-http-fixture-abc"}},
{"type":"Normal","reason":"Created","lastTimestamp":"2026-12-12T10:13:00Z","involvedObject":{"kind":"Pod","name":"sandtrap-http-fixture-abc"}},
{"type":"Normal","reason":"Started","lastTimestamp":"2026-12-12T10:14:00Z","involvedObject":{"kind":"Pod","name":"sandtrap-http-fixture-abc"}}]}`
	_ = h.run()
	out := h.out.String()
	// The series event was observed last (10:20), although its eventTime is oldest.
	if !strings.Contains(out, "Warning BackOff Pod/pod#1 x17") {
		t.Errorf("series count or latest-event selection wrong:\n%s", out)
	}
	if strings.Contains(out, "Scheduled") {
		t.Errorf("oldest event kept instead of dropped:\n%s", out)
	}
}

// stubKubectl puts a kubectl shell script first on PATH and returns a real
// runner whose pipe-drain bound is short.
func stubKubectl(t *testing.T, script string) opexec.RealRunner {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return opexec.RealRunner{WaitDelay: 300 * time.Millisecond}
}

const stubPods = `{"items":[{"metadata":{"name":"sandtrap-http-fixture-abc"},"status":{"phase":"Pending","containerStatuses":[{"name":"http-api","state":{"waiting":{"reason":"ImagePullBackOff"}}}]}}]}`

// The watcher exits 23 with a forbidden error and a descendant keeps its stderr
// open. The pull failure triggers the early stop while Output is still
// draining. The process failed on its own, so the report must say so.
func TestIndependentExitIsKeptWhileTheCommandsPipesDrain(t *testing.T) {
	r := stubKubectl(t, `case "$*" in
*"rollout status"*) echo "error: forbidden $SECRETS" >&2; sleep 5 & exit 23;;
*"get pods"*) echo '`+stubPods+`';;
*"get events"*) echo '{"items":[]}';;
*jsonpath*) echo http://collector.example.invalid:4318;;
esac
`)
	h := newHarness(t)
	h.opts.Runner = r
	h.opts.Timeout = time.Minute
	err := h.run()
	if !errors.Is(err, ErrSignalsFailed) {
		t.Fatalf("Run() = %v", err)
	}
	out := h.out.String()
	t.Logf("output:\n%s", out)
	if !strings.Contains(out, "rollout status failed on its own (forbidden)") {
		t.Errorf("independent exit hidden:\n%s", out)
	}
	if strings.Contains(out, "cancelled by the smoke check") {
		t.Errorf("a real failure was reported as our cancellation:\n%s", out)
	}
	if !strings.Contains(out, "fixture prepare") {
		t.Errorf("pull verdict lost:\n%s", out)
	}
}

// Truncated output with exit 0 counts as a successful rollout: only the exit
// status matters, and the text is never printed.
func TestTruncatedRolloutOutputWithExitZeroCountsAsSuccess(t *testing.T) {
	r := stubKubectl(t, `case "$*" in
*"rollout status"*) echo "deployment successfully rolled out"; (sleep 5; echo more) & exit 0;;
*"get pods"*) echo '{"items":[]}';;
*jsonpath*) echo http://collector.example.invalid:4318;;
esac
`)
	h := newHarness(t)
	h.opts.Runner = r
	h.opts.Timeout = time.Minute
	if err := h.run(); err != nil {
		t.Fatalf("Run() = %v\n%s", err, h.out)
	}
}

// A lowercase, DNS-valid value after the permitted prefix is still an
// API-supplied string, so no part of a name may be printed.
func TestNamesAreAliasedNotPrinted(t *testing.T) {
	const suffix = "opaquebearervalue7f3e"
	h := newHarness(t)
	h.opts.Timeout = 100 * time.Millisecond
	h.runner.rolloutBlock = true
	pod := "sandtrap-http-fixture-" + suffix
	h.runner.podsJSON = fmt.Sprintf(`{"items":[{"metadata":{"name":%[1]q},"status":{"phase":"Pending","containerStatuses":[{"name":"http-api-%[2]s","state":{"waiting":{"reason":"ErrImagePull"}}}]}}]}`, pod, suffix)
	h.runner.eventsJSON = fmt.Sprintf(`{"items":[
{"type":"Warning","reason":"Failed","lastTimestamp":"2026-12-12T10:15:01Z","involvedObject":{"kind":"Pod","name":%[1]q}},
{"type":"Normal","reason":"SuccessfulCreate","lastTimestamp":"2026-12-12T10:15:02Z","involvedObject":{"kind":"ReplicaSet","name":"sandtrap-http-fixture-%[2]s-rs"}},
{"type":"Normal","reason":"ScalingReplicaSet","lastTimestamp":"2026-12-12T10:15:03Z","involvedObject":{"kind":"Deployment","name":"sandtrap-http-fixture-%[2]s"}},
{"type":"Normal","reason":"Created","lastTimestamp":"2026-12-12T10:15:04Z","involvedObject":{"kind":"Service","name":"sandtrap-http-fixture-%[2]s"}}]}`, pod, suffix)
	_ = h.run()
	out := h.out.String()
	if strings.Contains(out, suffix) {
		t.Errorf("part of an API-supplied name reached the report:\n%s", out)
	}
	for _, want := range []string{"pod#1", "replicaset#1", "<container>", "<object>"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// The namespace prints only when it equals the sandbox ID this check generated.
// A well-formed name that differs is not printed.
func TestNamespacePrintsOnlyWhenItIsTheGeneratedSandboxID(t *testing.T) {
	h := newHarness(t)
	h.opts.Timeout = 100 * time.Millisecond
	h.ctrl.namespace = "valid-looking-but-other-ns"
	h.runner.rolloutBlock = true
	_ = h.run()
	out := h.out.String()
	if strings.Contains(out, "valid-looking-but-other-ns") || !strings.Contains(out, "kubectl -n <namespace> describe pods") {
		t.Errorf("namespace handling wrong:\n%s", out)
	}

	h = newHarness(t)
	h.opts.Timeout = 100 * time.Millisecond
	h.runner.rolloutBlock = true
	_ = h.run()
	if !strings.Contains(h.out.String(), "kubectl -n "+wantMarker+" describe pods") {
		t.Errorf("generated sandbox ID not shown:\n%s", h.out)
	}
}
