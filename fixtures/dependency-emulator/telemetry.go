package main

import (
	"context"
	"errors"
	"os"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/log/global"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.opentelemetry.io/otel/sdk/trace"
)

func configureTelemetry(ctx context.Context) (func(context.Context) error, error) {
	serviceName := env("OTEL_SERVICE_NAME", defaultServiceName)
	res := resource.NewSchemaless(
		attribute.String("service.name", serviceName),
		attribute.String("service.version", "0.1.0"),
		attribute.String("fixture.kind", "dependency-emulator"),
		attribute.String("actor.type", "dependency"),
	)

	traceExporter, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, err
	}
	traceProvider := trace.NewTracerProvider(trace.WithBatcher(traceExporter), trace.WithResource(res))
	otel.SetTracerProvider(traceProvider)

	metricExporter, err := otlpmetrichttp.New(ctx)
	if err != nil {
		_ = traceProvider.Shutdown(ctx)
		return nil, err
	}
	metricReader := metric.NewPeriodicReader(metricExporter, metric.WithInterval(5*time.Second))
	metricProvider := metric.NewMeterProvider(metric.WithReader(metricReader), metric.WithResource(res))
	otel.SetMeterProvider(metricProvider)

	logExporter, err := otlploghttp.New(ctx)
	if err != nil {
		_ = metricProvider.Shutdown(ctx)
		_ = traceProvider.Shutdown(ctx)
		return nil, err
	}
	logProvider := log.NewLoggerProvider(log.WithProcessor(log.NewBatchProcessor(logExporter)), log.WithResource(res))
	global.SetLoggerProvider(logProvider)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))

	return func(shutdownCtx context.Context) error {
		return errors.Join(
			logProvider.Shutdown(shutdownCtx),
			metricProvider.Shutdown(shutdownCtx),
			traceProvider.Shutdown(shutdownCtx),
		)
	}, nil
}

func init() {
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
		_ = os.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:4318")
	}
	if os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL") == "" {
		_ = os.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	}
}
