package main

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// One instrumentation primitive for the whole crawler: a stage (stages.go)
// is a span plus three metrics, recorded together so none can be missed:
//
//	crawler.stage.duration  histogram, s  {stage, outcome, kind, site}  exemplars link to traces
//	crawler.stage.count     counter       {stage, outcome, kind, site}  throughput and errors
//	crawler.stage.inflight  up/down       {stage, kind, site}           concurrency, saturation
//
// Metric attributes stay low-cardinality (stage, outcome, kind, site);
// URLs and other details go on the span and in log events only.

var (
	tracer = otel.Tracer("newscrawler")
	meter  = otel.Meter("newscrawler")

	stageDuration, _ = meter.Float64Histogram("crawler.stage.duration", metric.WithUnit("s"),
		metricDesc("Time spent in a stage of the crawler"),
		metric.WithExplicitBucketBoundaries(0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600, 1800, 3600, 7200))
	stageCount, _    = meter.Int64Counter("crawler.stage.count", metricDesc("Stages completed, by outcome"))
	stageInflight, _ = meter.Int64UpDownCounter("crawler.stage.inflight", metricDesc("Stages in progress"))
)

func metricDesc(s string) metric.InstrumentOption { return metric.WithDescription(s) }

// Metric attribute keys.
func attrSite(s string) attribute.KeyValue { return attribute.String("site", s) }
func attrKind(k string) attribute.KeyValue { return attribute.String("kind", k) }

// stage is one stage in progress.
type stage struct {
	ctx   context.Context
	span  trace.Span
	name  string
	attrs []attribute.KeyValue
	start time.Time
}

// startStage begins a stage under ctx's span. attrs label its metrics too,
// so they must be low-cardinality; put the rest on the span (st.span).
func startStage(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, *stage) {
	ctx, span := tracer.Start(ctx, name, trace.WithAttributes(attrs...))
	st := &stage{ctx: ctx, span: span, name: name, attrs: attrs, start: time.Now()}
	stageInflight.Add(ctx, 1, metric.WithAttributes(st.labels()...))
	return ctx, st
}

// end ends the stage with an outcome (okOutcome, errOutcome or skipped)
// and any labels known only at the end (an HTTP status class).
func (st *stage) end(outcome string, labels ...attribute.KeyValue) {
	stageInflight.Add(st.ctx, -1, metric.WithAttributes(st.labels()...))
	st.span.SetAttributes(labels...)
	measure(st.ctx, st.span, st.name, time.Since(st.start), outcome, append(st.attrs, labels...))
	st.span.End()
}

// recordStage reports a stage that has already happened, from start to end:
// a queue wait on the bus, a part of a fetch, a segment of an article's
// latency. It gets a span with those times and the same metrics.
func recordStage(ctx context.Context, name string, start, end time.Time, outcome string, attrs ...attribute.KeyValue) {
	if start.IsZero() || end.Before(start) {
		return
	}
	ctx, span := tracer.Start(ctx, name, trace.WithTimestamp(start), trace.WithAttributes(attrs...))
	measure(ctx, span, name, end.Sub(start), outcome, attrs)
	span.End(trace.WithTimestamp(end))
}

func measure(ctx context.Context, span trace.Span, name string, d time.Duration, outcome string, attrs []attribute.KeyValue) {
	if outcome == errOutcome {
		span.SetStatus(codes.Error, outcome)
	}
	kv := append([]attribute.KeyValue{attribute.String("stage", name), attribute.String("outcome", outcome)}, attrs...)
	o := metric.WithAttributes(kv...)
	stageDuration.Record(ctx, d.Seconds(), o) // ctx carries the span: the exemplar's trace
	stageCount.Add(ctx, 1, o)
}

func (st *stage) labels() []attribute.KeyValue {
	return append([]attribute.KeyValue{attribute.String("stage", st.name)}, st.attrs...)
}

// Queues and resources: what the stages wait on. Each is a gauge read by
// the metric reader in the background, never on the crawler's path:
//
//	crawler.queue.depth        {queue, state=pending|in_flight}  bus queues, article queues
//	crawler.resource.capacity  {resource}  e.g. fetch slots, Σ budget rpm
//	crawler.resource.used      {resource}
//
// used / capacity is a resource's utilisation; a queue whose depth grows
// sits in front of the bottleneck.
var (
	gaugeMu   sync.Mutex
	queues    = map[string]func(context.Context) (pending, inFlight int64){}
	resources = map[string]func() (used, capacity int64){}
)

func trackQueue(name string, depth func(context.Context) (pending, inFlight int64)) {
	gaugeMu.Lock()
	queues[name] = depth
	gaugeMu.Unlock()
}

func trackResource(name string, usage func() (used, capacity int64)) {
	gaugeMu.Lock()
	resources[name] = usage
	gaugeMu.Unlock()
}

func init() {
	depth, _ := meter.Int64ObservableGauge("crawler.queue.depth", metricDesc("Work waiting in a queue (pending) or taken but not done (in_flight)"))
	capacity, _ := meter.Int64ObservableGauge("crawler.resource.capacity", metricDesc("How much of a resource there is"))
	used, _ := meter.Int64ObservableGauge("crawler.resource.used", metricDesc("How much of a resource is in use"))
	meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		gaugeMu.Lock()
		defer gaugeMu.Unlock()
		for name, depthOf := range queues {
			pending, inFlight := depthOf(ctx)
			q := attribute.String("queue", name)
			o.ObserveInt64(depth, pending, metric.WithAttributes(q, attribute.String("state", "pending")))
			o.ObserveInt64(depth, inFlight, metric.WithAttributes(q, attribute.String("state", "in_flight")))
		}
		for name, usage := range resources {
			u, c := usage()
			r := metric.WithAttributes(attribute.String("resource", name))
			o.ObserveInt64(used, u, r)
			o.ObserveInt64(capacity, c, r)
		}
		return nil
	}, depth, capacity, used)
}
