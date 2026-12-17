package main

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// stalled is an exporter whose backend never answers.
type stalled struct{}

func (stalled) ExportSpans(ctx context.Context, _ []sdktrace.ReadOnlySpan) error {
	<-ctx.Done()
	return ctx.Err()
}
func (stalled) Export(ctx context.Context, _ []sdklog.Record) error { <-ctx.Done(); return ctx.Err() }
func (stalled) ForceFlush(context.Context) error                    { return nil }
func (stalled) Shutdown(context.Context) error                      { return nil }

// A dead backend must not slow the crawler: with the processors configured
// as in setupTelemetry, ending spans and emitting logs past a full queue
// drops them instead of waiting.
func TestTelemetryNeverBlocks(t *testing.T) {
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(stalled{}, sdktrace.WithMaxQueueSize(8192)))
	lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewBatchProcessor(stalled{}, sdklog.WithMaxQueueSize(8192))))
	tr, lg := tp.Tracer("t"), lp.Logger("t")
	const n = 50_000 // six times the queues
	start := time.Now()
	for range n {
		_, s := tr.Start(context.Background(), "x")
		s.End()
		var r otellog.Record
		r.SetBody(attribute.StringValue("x"))
		lg.Emit(context.Background(), r)
	}
	if per := time.Since(start) / n; per > 50*time.Microsecond {
		t.Fatalf("%v per span+log with a stalled exporter: telemetry is blocking", per)
	}
}
