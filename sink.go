package main

import (
	"context"
	"log/slog"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

var articlesReported, _ = meter.Int64Counter("crawler.articles", metricDesc("Articles reported, by class and source kind"))

// runSink stores every article record (the product) with write, and
// reports it: one wide "article" event, and for a new article where its
// time went, as the article.* stages of its trace. A record write failed
// comes again.
func runSink(ctx context.Context, b *bus, write func(context.Context, Record) error) error {
	return consume(ctx, b, streamArticles, "sink", batchMax, func(ctx context.Context, site string, r Record) error {
		ctx, st := startStage(ctx, stSink, attrSite(site))
		if err := write(ctx, r); err != nil {
			st.end(errOutcome)
			return err
		}
		articlesReported.Add(ctx, 1, metric.WithAttributes(attrSite(site), attrKind(r.SourceKind), attribute.String("class", r.Class)))
		if r.Class == "new" {
			r.segments(ctx)
		}
		slog.InfoContext(ctx, "article", "site", site, "url", r.URL, "class", r.Class, "status", r.Status, "source_kind", r.SourceKind,
			"published_at", r.PublishedAt, "published_from", r.PublishedFrom, "discovered_at", r.DiscoveredAt,
			"reported_at", r.ReportedAt, "delay_s", r.DiscoveredAt.Sub(r.PublishedAt).Seconds(), "title", r.Title)
		st.end(okOutcome)
		return nil
	})
}

// segments reports where a new article's time went, from its publish time
// to our report. The link appeared on its source between the source's
// previous good read and the poll that found it, so site_lag is the least
// the site took to list it and poll_gap the most our polling added.
func (r Record) segments(ctx context.Context) {
	pub, disc := r.PublishedAt, r.DiscoveredAt
	if pub.After(disc) {
		pub = disc // clock skew, or a publish time set ahead
	}
	listed := pub
	if r.SourcePrevAt.After(pub) {
		listed = r.SourcePrevAt
	}
	if listed.After(disc) {
		listed = disc
	}
	a := []attribute.KeyValue{attrSite(r.Site), attrKind(r.SourceKind)}
	recordStage(ctx, stSiteLag, pub, listed, okOutcome, a...)
	recordStage(ctx, stPollGap, listed, disc, okOutcome, a...)
	recordStage(ctx, stQueue, disc, r.GrantedAt, okOutcome, a...)
	recordStage(ctx, stArtGet, r.GrantedAt, r.FetchedAt, okOutcome, a...)
	recordStage(ctx, stProcess, r.FetchedAt, r.ReportedAt, okOutcome, a...)
}
