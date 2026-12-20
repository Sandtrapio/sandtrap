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

const defaultServiceName = "sandtrap-http-fixture"

type observer interface {
	Observe(context.Context, string, bool, time.Duration)
}

type otelObserver struct {
	tracer   trace.Tracer
	logger   otellog.Logger
	requests metric.Int64Counter
	duration metric.Float64Histogram
}

func newOTelObserver() (*otelObserver, error) {
	meter := otel.Meter(defaultServiceName)
	requests, err := meter.Int64Counter("sandtrap.fixture.requests", metric.WithDescription("Fixture requests by outcome"))
	if err != nil {
		return nil, err
	}
	duration, err := meter.Float64Histogram("sandtrap.fixture.request.duration", metric.WithUnit("ms"), metric.WithDescription("Fixture request latency"))
	if err != nil {
		return nil, err
	}
	return &otelObserver{
		tracer:   otel.Tracer(defaultServiceName),
		logger:   global.Logger(defaultServiceName),
		requests: requests,
		duration: duration,
	}, nil
}

func (o *otelObserver) Start(ctx context.Context, operation string) (context.Context, trace.Span) {
	return o.tracer.Start(ctx, operation)
}

func (o *otelObserver) Observe(ctx context.Context, requestID string, failed bool, elapsed time.Duration) {
	outcome := "success"
	severity := otellog.SeverityInfo
	if failed {
		outcome = "failure"
		severity = otellog.SeverityError
	}
	attrs := metric.WithAttributes(attribute.String("fixture.outcome", outcome))
	o.requests.Add(ctx, 1, attrs)
	o.duration.Record(ctx, float64(elapsed.Microseconds())/1000, attrs)

	var record otellog.Record
	record.SetTimestamp(time.Now().UTC())
	record.SetSeverity(severity)
	record.SetBody(attribute.StringValue("fixture request completed"))
	record.AddAttributes(
		attribute.String("request.id", requestID),
		attribute.String("fixture.outcome", outcome),
	)
	spanContext := trace.SpanContextFromContext(ctx)
	if spanContext.IsValid() {
		record.AddAttributes(
			attribute.String("trace.id", spanContext.TraceID().String()),
			attribute.String("span.id", spanContext.SpanID().String()),
		)
	}
	o.logger.Emit(ctx, record)
}

type app struct {
	ready    atomic.Bool
	observer observer
	start    func(context.Context, string) (context.Context, trace.Span)
}

func newApp(observer observer, start func(context.Context, string) (context.Context, trace.Span)) *app {
	a := &app{observer: observer, start: start}
	a.ready.Store(true)
	return a
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.health)
	mux.HandleFunc("GET /readyz", a.readiness)
	mux.HandleFunc("GET /api/work", a.work)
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

func (a *app) work(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	parent := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
	ctx, span := a.start(parent, "fixture.work")
	defer span.End()

	requestID := r.Header.Get("X-Request-ID")
	if requestID == "" {
		requestID = strconv.FormatInt(started.UnixNano(), 36)
	}
	failed := r.URL.Query().Get("fail") == "true"
	span.SetAttributes(attribute.String("request.id", requestID), attribute.Bool("fixture.failure_requested", failed))
	defer func() {
		a.observer.Observe(ctx, requestID, failed, time.Since(started))
	}()

	if failed {
		span.SetStatus(codes.Error, "controlled fixture failure")
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"request_id": requestID, "status": "simulated_failure"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"request_id": requestID, "status": "completed"})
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
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, address+"/api/work", nil)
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

	if len(os.Args) > 1 && os.Args[1] == "probe-hydro-health" {
		if err := runHydroHealthProbe(ctx, os.Args[2:], os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}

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
	application := newApp(observer, observer.Start)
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

	log.Printf("fixture listening on %s", address)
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

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
