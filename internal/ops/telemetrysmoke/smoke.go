// Package telemetrysmoke runs a one-command telemetry smoke check.
//
// It drives the http-api fixture through the controller HTTP API, sends one
// request that carries a unique marker, then reads logs, metrics and traces
// back through the controller's scoped telemetry queries.
package telemetrysmoke

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sandtrap/platform/internal/controller"
	"github.com/sandtrap/platform/internal/controllerclient"
	"github.com/sandtrap/platform/internal/ops/opexec"
)

const (
	fixtureKind = "http_api_fixture"

	// Names below mirror internal/kubernetes/fixture.go (httpAPIFixtureSpec and
	// fixtureService). They are copied, not imported, because that package keeps
	// them unexported.
	fixtureName        = "sandtrap-http-fixture"
	fixtureServicePort = 80

	defaultTimeout      = 3 * time.Minute
	defaultPollInterval = 5 * time.Second
	defaultCleanup      = 30 * time.Second
)

// Signal names, in report order.
const (
	SignalLogs    = "logs"
	SignalMetrics = "metrics"
	SignalTraces  = "traces"
)

// ErrSignalsFailed is returned when the check ran but a signal did not pass.
var ErrSignalsFailed = errors.New("one or more signals failed")

// ErrCleanupFailed is returned when the sandbox could not be destroyed, so the
// fixture is still running.
var ErrCleanupFailed = errors.New("sandbox cleanup failed")

// Controller is the part of controllerclient.Client the check needs.
type Controller interface {
	Create(ctx context.Context, id, namespace, idempotencyKey string) (controller.SandboxView, int, error)
	ProvisionResource(ctx context.Context, sandboxID, kind, idempotencyKey string) (controller.SandboxView, int, error)
	Inspect(ctx context.Context, id string) (controller.SandboxView, error)
	QueryTelemetry(ctx context.Context, sandboxID, signal, query string) (controllerclient.TelemetryQueryResult, error)
	Destroy(ctx context.Context, id, idempotencyKey string) (controller.SandboxView, error)
}

// Forwarder makes the fixture reachable from this host.
type Forwarder interface {
	// Forward returns a base URL for the fixture and a stop function that
	// always releases what Forward started.
	Forward(ctx context.Context, namespace string) (baseURL string, stop func(), err error)
}

// Options configures Run.
type Options struct {
	Controller Controller
	// ControllerFlagGiven is true when the operator passed --controller-url, so
	// the recovery command must name the same controller.
	ControllerFlagGiven bool
	Runner     opexec.Runner
	Forwarder  Forwarder
	HTTP       *http.Client

	// Timeout bounds the rollout wait and, separately, the telemetry polling.
	Timeout        time.Duration
	PollInterval   time.Duration
	CleanupTimeout time.Duration
	Keep           bool

	Stdout io.Writer
	Now    func() time.Time
	Rand   io.Reader
}

// SignalResult is the verdict for one signal.
type SignalResult struct {
	Signal      string
	Endpoint    string
	ScopedQuery string // set when the controller returned it
	// SubmittedQuery is the query this check sent. It is reported when the
	// controller returned no scoped query, for example on a backend failure.
	SubmittedQuery string
	Pass        bool
	Detail      string
}

func (o *Options) defaults() {
	if o.Timeout <= 0 {
		o.Timeout = defaultTimeout
	}
	if o.PollInterval <= 0 {
		o.PollInterval = defaultPollInterval
	}
	if o.CleanupTimeout <= 0 {
		o.CleanupTimeout = defaultCleanup
	}
	if o.Runner == nil {
		o.Runner = opexec.RealRunner{}
	}
	if o.HTTP == nil {
		o.HTTP = &http.Client{Timeout: 10 * time.Second}
	}
	if o.Forwarder == nil {
		o.Forwarder = &KubectlForwarder{Runner: o.Runner, HTTP: o.HTTP}
	}
	if o.Stdout == nil {
		o.Stdout = io.Discard
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Rand == nil {
		o.Rand = rand.Reader
	}
}

// NewMarker builds a unique marker. It is also a valid DNS label, so it can be
// the sandbox ID.
func NewMarker(now time.Time, random io.Reader) (string, error) {
	buf := make([]byte, 4)
	if _, err := io.ReadFull(random, buf); err != nil {
		return "", fmt.Errorf("could not generate marker")
	}
	return "smoke-" + now.UTC().Format("20060102-150405") + "-" + hex.EncodeToString(buf), nil
}

// Run executes the smoke check and prints the report. It returns nil only when
// all three signals passed and the sandbox was destroyed (or --keep was set).
func Run(ctx context.Context, opts Options) error {
	opts.defaults()
	out := opts.Stdout

	started := opts.Now().UTC()
	marker, err := NewMarker(started, opts.Rand)
	if err != nil {
		return err
	}
	sandboxID := marker

	fmt.Fprintf(out, "telemetry smoke check\n")
	fmt.Fprintf(out, "sandbox: %s\n", sandboxID)
	fmt.Fprintf(out, "marker: %s\n", marker)
	fmt.Fprintf(out, "started: %s\n", started.Format(time.RFC3339))
	fmt.Fprintf(out, "logs and traces are matched on the marker. metrics are matched on the sandbox ID and fixture_outcome=\"failure\", which only the marked request produces, because the counter cannot carry a per-request marker.\n")

	results, setupErr := runChecks(ctx, opts, sandboxID, marker)

	cleanup := "kept (--keep)"
	var cleanupErr error
	if !opts.Keep {
		cleanup, cleanupErr = destroy(opts, sandboxID)
	}

	for _, r := range results {
		verdict := "FAIL"
		if r.Pass {
			verdict = "PASS"
		}
		fmt.Fprintf(out, "%s: %s endpoint=%s %s %s\n", r.Signal, verdict, orNone(r.Endpoint), queryField(r), r.Detail)
	}
	fmt.Fprintf(out, "sandbox cleanup: %s\n", cleanup)
	fmt.Fprintf(out, "finished: %s\n", opts.Now().UTC().Format(time.RFC3339))

	failed := 0
	for _, r := range results {
		if !r.Pass {
			failed++
		}
	}
	var reasons []string
	var errs []error
	if setupErr != nil {
		reasons = append(reasons, "setup: "+sanitize(setupErr))
		errs = append(errs, ErrSignalsFailed)
	} else if failed > 0 {
		reasons = append(reasons, fmt.Sprintf("%d of %d signals", failed, len(results)))
		errs = append(errs, ErrSignalsFailed)
	}
	if cleanupErr != nil {
		reasons = append(reasons, "cleanup: sandbox "+sandboxID+" may be left behind")
		errs = append(errs, cleanupErr)
	}
	if len(errs) > 0 {
		fmt.Fprintf(out, "result: FAIL (%s)\n", strings.Join(reasons, "; "))
		return errors.Join(errs...)
	}
	fmt.Fprintf(out, "result: PASS (%d of %d signals)\n", len(results), len(results))
	return nil
}

func queryField(r SignalResult) string {
	switch {
	case r.ScopedQuery != "":
		return "query=" + r.ScopedQuery
	case r.SubmittedQuery != "":
		return "submitted_query=" + r.SubmittedQuery + " (the controller returned no scoped query)"
	default:
		return "query=none (not sent)"
	}
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// runChecks does setup, sends the request and polls. It always returns one
// result per signal. A non-nil error means setup failed and nothing was queried.
func runChecks(ctx context.Context, opts Options, sandboxID, marker string) ([]SignalResult, error) {
	namespace, err := setup(ctx, opts, sandboxID, marker)
	if err != nil {
		return notAttempted(err), err
	}

	endpoints := otlpEndpoints(ctx, opts.Runner, namespace)

	if err := sendRequest(ctx, opts, namespace, marker); err != nil {
		return notAttempted(err), err
	}
	return poll(ctx, opts, sandboxID, marker, endpoints), nil
}

func notAttempted(cause error) []SignalResult {
	detail := "not queried: " + sanitize(cause)
	var results []SignalResult
	for _, spec := range []string{SignalLogs, SignalMetrics, SignalTraces} {
		results = append(results, SignalResult{Signal: spec, Detail: detail})
	}
	return results
}

func setup(ctx context.Context, opts Options, sandboxID, marker string) (string, error) {
	if _, _, err := opts.Controller.Create(ctx, sandboxID, "", "smoke-create-"+marker); err != nil {
		return "", fmt.Errorf("create sandbox: %s", describe(err))
	}
	if _, _, err := opts.Controller.ProvisionResource(ctx, sandboxID, fixtureKind, "smoke-provision-"+marker); err != nil {
		return "", fmt.Errorf("provision fixture: %s", describe(err))
	}
	view, err := opts.Controller.Inspect(ctx, sandboxID)
	if err != nil {
		return "", fmt.Errorf("inspect sandbox: %s", describe(err))
	}
	namespace := view.Sandbox.Namespace
	if namespace == "" {
		namespace = sandboxID
	}
	if err := waitRollout(ctx, opts, namespace); err != nil {
		return "", err
	}
	return namespace, nil
}

func waitRollout(ctx context.Context, opts Options, namespace string) error {
	seconds := int(opts.Timeout.Round(time.Second) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	rolloutCtx, cancel := context.WithTimeout(ctx, opts.Timeout+10*time.Second)
	defer cancel()
	_, err := opts.Runner.Output(rolloutCtx, "kubectl", []string{
		"-n", namespace, "rollout", "status", "deployment/" + fixtureName,
		fmt.Sprintf("--timeout=%ds", seconds),
	})
	if err != nil {
		return fmt.Errorf("fixture deployment did not become ready within %s", opts.Timeout)
	}
	return nil
}

func sendRequest(ctx context.Context, opts Options, namespace, marker string) error {
	base, stop, err := opts.Forwarder.Forward(ctx, namespace)
	if stop != nil {
		defer stop()
	}
	if err != nil {
		return fmt.Errorf("port-forward to fixture: %s", sanitize(err))
	}
	// fail=true asks the fixture for its controlled failure, so the request
	// counts under fixture.outcome="failure". See specs for why.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/api/work?fail=true", nil)
	if err != nil {
		return fmt.Errorf("build fixture request")
	}
	req.Header.Set("X-Request-ID", marker)
	resp, err := opts.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("fixture request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var reply struct {
		RequestID string `json:"request_id"`
		Status    string `json:"status"`
	}
	if resp.StatusCode != http.StatusServiceUnavailable || json.Unmarshal(body, &reply) != nil ||
		reply.Status != "simulated_failure" || reply.RequestID != marker {
		return fmt.Errorf("fixture request returned HTTP %d, not the controlled failure for the marker", resp.StatusCode)
	}
	return nil
}

// sandboxNotFoundCode is the error code internal/controller returns with HTTP
// 404 when the sandbox does not exist.
const sandboxNotFoundCode = "sandbox_not_found"

// recoveryCommand is the sandtrap CLI command that destroys a sandbox. The
// flag is the one `sandtrap sandbox destroy` reads (see cmd/sandtrap).
func recoveryCommand(sandboxID string, explicitController bool) string {
	command := "sandtrap sandbox destroy --id " + sandboxID
	if explicitController {
		command += " --controller-url <the same URL you gave this command>"
	}
	return command
}

// destroy removes the sandbox and reports what happened.
//
//   - Destroyed, or the controller reports it does not exist: nothing is left,
//     and there is no error. A missing sandbox is normal when creation failed.
//   - Any other failure: the state is unknown, so the sandbox, its namespace and
//     the fixture Deployment may still be running. The error fails the run.
func destroy(opts Options, sandboxID string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), opts.CleanupTimeout)
	defer cancel()
	_, err := opts.Controller.Destroy(ctx, sandboxID, "smoke-destroy-"+sandboxID)
	if err == nil {
		return "destroyed", nil
	}
	var api *controllerclient.APIError
	// Only the controller's own "sandbox not found" answer proves the sandbox is
	// absent. A bare 404, such as a proxy's HTML page, proves nothing.
	if errors.As(err, &api) && api.Status == http.StatusNotFound && api.Code == sandboxNotFoundCode {
		return "sandbox " + sandboxID + " does not exist (controller HTTP 404, sandbox_not_found); nothing was left behind", nil
	}
	reason := describe(err)
	return "FAILED to confirm destroy of sandbox " + sandboxID + " (" + reason + "); the sandbox, its namespace and the fixture Deployment may still be running. Check and destroy it with: " + recoveryCommand(sandboxID, opts.ControllerFlagGiven),
		fmt.Errorf("%w: sandbox %s (%s)", ErrCleanupFailed, sandboxID, reason)
}
