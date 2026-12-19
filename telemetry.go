package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/log/global"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// setupTelemetry installs the global OpenTelemetry providers and the slog
// default. Traces, metrics and logs go out over OTLP/HTTP as the standard
// OTEL_* environment configures them (endpoint, headers, sampler). Without
// OTEL_EXPORTER_OTLP_ENDPOINT nothing is exported and only stderr remains.
//
// Telemetry never blocks the crawler:
//   - spans and log records go into bounded queues that drop when full;
//   - metrics are in-memory aggregates, exported by a background reader;
//   - exporters time out after 5 s and give up after 30 s of retries.
//
// Drops and export errors are counted (OTEL_GO_X_OBSERVABILITY and
// crawler.telemetry.errors), never waited on.
func setupTelemetry(ctx context.Context, roles string) (shutdown func(context.Context) error, err error) {
	stderr := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})
	slog.SetDefault(slog.New(stderr))
	openObserveDefaults()
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
		slog.Warn("telemetry off: OTEL_EXPORTER_OTLP_ENDPOINT is not set")
		return func(context.Context) error { return nil }, nil
	}
	if os.Getenv("OTEL_GO_X_OBSERVABILITY") == "" {
		os.Setenv("OTEL_GO_X_OBSERVABILITY", "true") // the SDK reports its own queue drops and export errors
	}
	host, _ := os.Hostname()
	res, err := resource.Merge(resource.Default(), resource.NewSchemaless(
		attribute.String("service.name", "newscrawler"),
		attribute.String("service.instance.id", host), // stable across restarts: compose sets it
		attribute.String("crawler.roles", roles),
		attribute.String("crawler.stage_schema", stageSchema)))
	if err != nil {
		return nil, err
	}

	const timeout = 5 * time.Second
	retry := otlptracehttp.RetryConfig{Enabled: true, InitialInterval: time.Second, MaxInterval: 5 * time.Second, MaxElapsedTime: 30 * time.Second}
	te, err := otlptracehttp.New(ctx, otlptracehttp.WithTimeout(timeout), otlptracehttp.WithRetry(retry))
	if err != nil {
		return nil, err
	}
	me, err := otlpmetrichttp.New(ctx, otlpmetrichttp.WithTimeout(timeout), otlpmetrichttp.WithRetry(otlpmetrichttp.RetryConfig(retry)))
	if err != nil {
		return nil, err
	}
	le, err := otlploghttp.New(ctx, otlploghttp.WithTimeout(timeout), otlploghttp.WithRetry(otlploghttp.RetryConfig(retry)))
	if err != nil {
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithBatcher(te, sdktrace.WithMaxQueueSize(8192)))
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(me, sdkmetric.WithInterval(15*time.Second))))
	lp := sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(sdklog.NewBatchProcessor(le, sdklog.WithMaxQueueSize(8192))))

	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)
	global.SetLoggerProvider(lp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	otel.SetErrorHandler(otel.ErrorHandlerFunc(telemetryError))
	if err := runtime.Start(runtime.WithMeterProvider(mp)); err != nil {
		return nil, err
	}
	slog.SetDefault(slog.New(slog.NewMultiHandler(stderr, otelslog.NewHandler("newscrawler", otelslog.WithLoggerProvider(lp)))))
	return func(ctx context.Context) error {
		return errors.Join(tp.Shutdown(ctx), mp.Shutdown(ctx), lp.Shutdown(ctx))
	}, nil
}

// openObserveDefaults points OTLP at OpenObserve when OO_URL is set and
// OTEL_EXPORTER_OTLP_ENDPOINT is not: its OTLP endpoint, basic auth with
// OO_USER and OO_TOKEN, and logs into the stream "crawler".
func openObserveDefaults() {
	u := strings.TrimSuffix(os.Getenv("OO_URL"), "/")
	if u == "" || os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" {
		return
	}
	auth := "Authorization=Basic%20" + base64.StdEncoding.EncodeToString([]byte(os.Getenv("OO_USER")+":"+os.Getenv("OO_TOKEN")))
	os.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", u+"/api/"+cmp.Or(os.Getenv("OO_ORG"), "default"))
	os.Setenv("OTEL_EXPORTER_OTLP_HEADERS", auth)
	os.Setenv("OTEL_EXPORTER_OTLP_LOGS_HEADERS", auth+",stream-name=crawler")
}

var (
	telemetryErrors, _ = meter.Int64Counter("crawler.telemetry.errors", metricDesc("OpenTelemetry export or SDK errors: telemetry lost, the crawler unaffected"))
	lastTelemetryLog   atomic.Int64
)

// telemetryError counts an SDK error, and prints one a minute at most to
// stderr only: never through the OTel log pipeline that may be failing.
func telemetryError(err error) {
	telemetryErrors.Add(context.Background(), 1)
	now := time.Now().Unix()
	if last := lastTelemetryLog.Load(); now-last >= 60 && lastTelemetryLog.CompareAndSwap(last, now) {
		fmt.Fprintf(os.Stderr, "%s telemetry error (dropped, not retried further): %v\n", time.Now().Format(time.RFC3339), err)
	}
}
