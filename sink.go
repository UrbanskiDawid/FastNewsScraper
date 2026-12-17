package main

import (
	"bufio"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

var articlesReported, _ = meter.Int64Counter("crawler.articles", metricDesc("Articles reported, by class and source kind"))

// runSink writes every article record to articles.jsonl (the product),
// hands it to the Google News comparison, and reports it: one wide
// "article" event, and for a new article where its time went, as the
// article.* stages of its trace.
func runSink(ctx context.Context, b *bus, dir string, ref *Ref) error {
	write, err := appender[Record](filepath.Join(dir, "articles.jsonl"))
	if err != nil {
		return err
	}
	return consume(ctx, b, streamArticles, "sink", 1, func(ctx context.Context, site string, r Record) {
		ctx, st := startStage(ctx, stSink, attrSite(site))
		write(r)
		ref.addOurs(r)
		articlesReported.Add(ctx, 1, metric.WithAttributes(attrSite(site), attrKind(r.SourceKind), attribute.String("class", r.Class)))
		if r.Class == "new" {
			r.segments(ctx)
		}
		slog.InfoContext(ctx, "article", "site", site, "url", r.URL, "class", r.Class, "status", r.Status, "source_kind", r.SourceKind,
			"published_at", r.PublishedAt, "published_from", r.PublishedFrom, "discovered_at", r.DiscoveredAt,
			"reported_at", r.ReportedAt, "delay_s", r.DiscoveredAt.Sub(r.PublishedAt).Seconds(), "title", r.Title)
		st.end(okOutcome)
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

// appender opens a JSONL file for appending and returns a goroutine-safe
// writer of one line per value.
func appender[T any](path string) (func(T), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	var mu sync.Mutex
	enc := json.NewEncoder(f)
	return func(v T) {
		mu.Lock()
		defer mu.Unlock()
		if err := enc.Encode(v); err != nil {
			slog.Error("write", "path", path, "err", err)
		}
	}, nil
}

// readJSONL calls f with every line of a JSONL file that decodes; a missing
// file has none.
func readJSONL[T any](path string, f func(T)) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	r := bufio.NewReaderSize(file, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		var v T
		if len(line) > 0 && json.Unmarshal(line, &v) == nil {
			f(v)
		}
		if err != nil {
			return
		}
	}
}
