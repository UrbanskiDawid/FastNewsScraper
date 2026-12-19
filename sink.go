package main

import (
	"context"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

var articlesStored, _ = meter.Int64Counter("crawler.articles", metricDesc("Articles stored, by source kind"))

// runSink stores every article record (the product) with write, 64 at once
// (ClickHouse batches them), and reports it: the crawler.articles count,
// one wide "article" event, and where its time went as two stages:
//
//	article.discovery  published → our poll that listed it
//	article.delivery   that poll → stored
//
// A record whose write failed comes again.
func runSink(ctx context.Context, b *bus, write func(context.Context, Record) error) error {
	return consume(ctx, b, streamArticles, "sink", 64, func(ctx context.Context, site string, r Record) error {
		ctx, st := startStage(ctx, stSink, attrSite(site))
		if err := write(ctx, r); err != nil {
			st.end(errOutcome)
			slog.ErrorContext(ctx, "store article", "site", site, "url", r.URL, "err", err)
			return err
		}
		st.end(okOutcome)
		stored, labels := time.Now(), []attribute.KeyValue{attrSite(site), attrKind(r.SourceKind)}
		articlesStored.Add(ctx, 1, metric.WithAttributes(labels...))
		recordStage(ctx, stDiscovery, r.PublishedAt, r.DiscoveredAt, okOutcome, labels...)
		recordStage(ctx, stDelivery, r.DiscoveredAt, stored, okOutcome, labels...)
		slog.InfoContext(ctx, "article", "site", site, "source_kind", r.SourceKind, "url", r.URL, "title", r.Title,
			"published_at", r.PublishedAt, "discovered_at", r.DiscoveredAt, "stored_at", stored)
		return nil
	})
}
