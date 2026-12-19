package main

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// The article store: one row per article in the ClickHouse table articles.
const articlesDDL = `CREATE TABLE IF NOT EXISTS articles (
	site          LowCardinality(String),
	url           String,
	canonical     String,
	title         String,
	description   String,
	language      LowCardinality(String),
	text          String CODEC(ZSTD(3)),
	published_at  Nullable(DateTime64(3, 'UTC')),
	source        String,
	source_kind   LowCardinality(String),
	discovered_at DateTime64(3, 'UTC'),
	fetched_at    DateTime64(3, 'UTC'),
	stored_at     DateTime64(3, 'UTC'),
	trace_id      String
) ENGINE = MergeTree
PARTITION BY toYYYYMM(stored_at)
ORDER BY (site, stored_at)`

// openArticles returns a writer of article rows into the ClickHouse at dsn.
// Inserts are asynchronous: ClickHouse batches them, and each returns once
// its batch is stored. The table is created at the first write, so the
// crawler starts whether ClickHouse is up or not.
func openArticles(dsn string) (func(context.Context, Record) error, error) {
	opts, err := clickhouse.ParseDSN(dsn)
	if err != nil {
		return nil, err
	}
	conn, err := clickhouse.Open(opts)
	if err != nil {
		return nil, err
	}
	var ready atomic.Bool
	return func(ctx context.Context, r Record) error {
		if !ready.Load() {
			if err := conn.Exec(ctx, articlesDDL); err != nil {
				return err
			}
			ready.Store(true)
		}
		ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"async_insert": 1, "wait_for_async_insert": 1}))
		return conn.Exec(ctx, `INSERT INTO articles VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.Site, r.URL, r.Canonical, r.Title, r.Description, r.Language, r.Text, nullable(r.PublishedAt),
			r.Source, r.SourceKind, r.DiscoveredAt, r.FetchedAt, time.Now(), r.TraceID)
	}, nil
}

// nullable is a time for a Nullable column: NULL when zero.
func nullable(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
