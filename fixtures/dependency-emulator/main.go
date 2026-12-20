package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otellog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/log/global"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const defaultServiceName = "sandtrap-dependency-emulator"

type observer interface {
	Observe(context.Context, string, bool, time.Duration)
}

type otelObserver struct {
	tracer   trace.Tracer
	logger   otellog.Logger
	calls    metric.Int64Counter
	duration metric.Float64Histogram
}

func newOTelObserver() (*otelObserver, error) {
	meter := otel.Meter(defaultServiceName)
	calls, err := meter.Int64Counter("sandtrap.fixture.dependency.calls", metric.WithDescription("Dependency emulator calls by outcome"))
	if err != nil {
		return nil, err
	}
	duration, err := meter.Float64Histogram("sandtrap.fixture.dependency.duration", metric.WithUnit("ms"), metric.WithDescription("Dependency emulator call latency"))
	if err != nil {
		return nil, err
	}
	return &otelObserver{
		tracer:   otel.Tracer(defaultServiceName),
		logger:   global.Logger(defaultServiceName),
		calls:    calls,
		duration: duration,
	}, nil
}

func (o *otelObserver) Start(ctx context.Context, operation string) (context.Context, trace.Span) {
	return o.tracer.Start(ctx, operation)
}

func (o *otelObserver) Observe(ctx context.Context, callID string, failed bool, elapsed time.Duration) {
	outcome := "success"
	severity := otellog.SeverityInfo
	if failed {
		outcome = "failure"
		severity = otellog.SeverityError
	}
	attrs := metric.WithAttributes(attribute.String("fixture.outcome", outcome))
	o.calls.Add(ctx, 1, attrs)
	o.duration.Record(ctx, float64(elapsed.Microseconds())/1000, attrs)

	var record otellog.Record
	record.SetTimestamp(time.Now().UTC())
	record.SetSeverity(severity)
	record.SetBody(otellog.StringValue("dependency call completed"))
	record.AddAttributes(
		otellog.String("call.id", callID),
		otellog.String("fixture.outcome", outcome),
	)
	spanContext := trace.SpanContextFromContext(ctx)
	if spanContext.IsValid() {
		record.AddAttributes(
			otellog.String("trace.id", spanContext.TraceID().String()),
			otellog.String("span.id", spanContext.SpanID().String()),
		)
	}
	o.logger.Emit(ctx, record)
}

type app struct {
	ready       atomic.Bool
	observer    observer
	start       func(context.Context, string) (context.Context, trace.Span)
	latency     time.Duration
	failureRate int
}

func newApp(observer observer, start func(context.Context, string) (context.Context, trace.Span), latency time.Duration, failureRate int) *app {
	a := &app{observer: observer, start: start, latency: latency, failureRate: failureRate}
	a.ready.Store(true)
	return a
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.health)
	mux.HandleFunc("GET /readyz", a.readiness)
	mux.HandleFunc("GET /v1/dependency/call", a.call)
	return mux
}

func (a *app) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "healthy"})
}

func (a *app) readiness(w http.ResponseWriter, _ *http.Request) {
	if !a.ready.Load() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "not_ready"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ready"})
}

func (a *app) call(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	parent := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
	ctx, span := a.start(parent, "fixture.dependency.call")
	defer span.End()

	callID := r.Header.Get("X-Request-ID")
	if callID == "" {
		callID = strconv.FormatInt(started.UnixNano(), 36)
	}
	failed := r.URL.Query().Get("fail") == "true" || a.shouldFail(callID)
	span.SetAttributes(
		attribute.String("call.id", callID),
		attribute.Bool("fixture.failure_requested", failed),
		attribute.String("fixture.dependency", "emulator"),
	)
	if a.latency > 0 {
		span.SetAttributes(attribute.Int64("fixture.injected_latency_ms", a.latency.Milliseconds()))
		timer := time.NewTimer(a.latency)
		select {
		case <-r.Context().Done():
			timer.Stop()
			span.SetStatus(codes.Error, "client cancelled")
			a.observer.Observe(ctx, callID, true, time.Since(started))
			return
		case <-timer.C:
		}
	}
	defer func() {
		a.observer.Observe(ctx, callID, failed, time.Since(started))
	}()

	if failed {
		span.SetStatus(codes.Error, "controlled dependency failure")
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"call_id": callID,
			"status":  "dependency_unavailable",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"call_id": callID,
		"status":  "ok",
		"payload": map[string]any{"dependency": "emulator", "result": "value"},
	})
}

func (a *app) shouldFail(callID string) bool {
	if a.failureRate <= 0 {
		return false
	}
	if a.failureRate >= 100 {
		return true
	}
	sum := 0
	for _, c := range callID {
		sum += int(c)
	}
	return sum%100 < a.failureRate
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func runSynthetic(ctx context.Context, client *http.Client, address string, interval time.Duration) {
	if interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, address+"/v1/dependency/call", nil)
			if err != nil {
				continue
			}
			response, err := client.Do(req)
			if err == nil {
				_ = response.Body.Close()
			}
		}
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	shutdownTelemetry, err := configureTelemetry(ctx)
	if err != nil {
		log.Fatalf("configure telemetry: %v", err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := shutdownTelemetry(shutdownCtx); err != nil {
			log.Printf("flush telemetry: %v", err)
		}
	}()

	observer, err := newOTelObserver()
	if err != nil {
		log.Fatalf("create telemetry instruments: %v", err)
	}
	latency, err := injectedLatency()
	if err != nil {
		log.Fatalf("configure latency: %v", err)
	}
	failureRate, err := failureRate()
	if err != nil {
		log.Fatalf("configure failure rate: %v", err)
	}
	application := newApp(observer, observer.Start, latency, failureRate)
	address := env("HTTP_ADDRESS", ":8080")
	server := &http.Server{Addr: address, Handler: application.routes(), ReadHeaderTimeout: 5 * time.Second}

	interval, err := syntheticInterval()
	if err != nil {
		log.Fatalf("configure synthetic mode: %v", err)
	}
	go runSynthetic(ctx, &http.Client{Timeout: 5 * time.Second}, "http://127.0.0.1"+address, interval)
	go func() {
		<-ctx.Done()
		application.ready.Store(false)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()

	log.Printf("dependency emulator listening on %s", address)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func syntheticInterval() (time.Duration, error) {
	value := os.Getenv("SYNTHETIC_INTERVAL")
	if value == "" {
		return 0, nil
	}
	interval, err := time.ParseDuration(value)
	if err != nil || interval < time.Second {
		return 0, fmt.Errorf("SYNTHETIC_INTERVAL must be a duration of at least 1s")
	}
	return interval, nil
}

func injectedLatency() (time.Duration, error) {
	value := os.Getenv("LATENCY_MS")
	if value == "" {
		return 0, nil
	}
	ms, err := strconv.Atoi(value)
	if err != nil || ms < 0 || ms > 5000 {
		return 0, fmt.Errorf("LATENCY_MS must be an integer between 0 and 5000")
	}
	return time.Duration(ms) * time.Millisecond, nil
}

func failureRate() (int, error) {
	value := os.Getenv("FAILURE_RATE")
	if value == "" {
		return 0, nil
	}
	rate, err := strconv.Atoi(value)
	if err != nil || rate < 0 || rate > 100 {
		return 0, fmt.Errorf("FAILURE_RATE must be an integer between 0 and 100")
	}
	return rate, nil
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
