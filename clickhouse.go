package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// The article store: the sink writes every article record into the
// ClickHouse table articles. A redelivered message writes its row again;
// ReplacingMergeTree keeps one per (site, url), the latest report.
const articlesDDL = `CREATE TABLE IF NOT EXISTS articles (
	site           LowCardinality(String),
	url            String,
	canonical      String,
	title          String,
	description    String,
	language       LowCardinality(String),
	social         Map(String, String),
	text           String CODEC(ZSTD(3)),
	published_at   Nullable(DateTime64(3, 'UTC')),
	published_from LowCardinality(String),
	modified_at    Nullable(DateTime64(3, 'UTC')),
	class          LowCardinality(String),
	status         UInt16,
	error          String,
	source         String,
	source_kind    LowCardinality(String),
	source_title   String,
	source_prev_at Nullable(DateTime64(3, 'UTC')),
	discovered_at  DateTime64(3, 'UTC'),
	granted_at     DateTime64(3, 'UTC'),
	fetched_at     Nullable(DateTime64(3, 'UTC')),
	reported_at    DateTime64(3, 'UTC'),
	trace_id       String
) ENGINE = ReplacingMergeTree(reported_at)
PARTITION BY toYYYYMM(reported_at)
ORDER BY (site, url)`

const batchMax = 1000 // rows in one insert at most; one insert a second otherwise

type articleStore struct {
	conn driver.Conn
	in   chan pending
}

type pending struct {
	r    Record
	done chan error
}

// openArticles connects to the ClickHouse at dsn. The connection is lazy:
// run creates the table once ClickHouse answers, and writes wait until then.
func openArticles(dsn string) (*articleStore, error) {
	opts, err := clickhouse.ParseDSN(dsn)
	if err != nil {
		return nil, err
	}
	conn, err := clickhouse.Open(opts)
	if err != nil {
		return nil, err
	}
	return &articleStore{conn: conn, in: make(chan pending)}, nil
}

// write hands r to the next batch and returns once that batch is stored:
// its bus message is acked only then.
func (a *articleStore) write(ctx context.Context, r Record) error {
	done := make(chan error, 1)
	select {
	case a.in <- pending{r, done}:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// run inserts the waiting writes as one batch, every second or every
// batchMax rows, until ctx ends.
func (a *articleStore) run(ctx context.Context) {
	for err := a.conn.Exec(ctx, articlesDDL); err != nil; err = a.conn.Exec(ctx, articlesDDL) {
		slog.Error("clickhouse: create table, retrying", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var batch []pending
	for {
		select {
		case <-ctx.Done():
			return // the writers waiting give up; their messages come again
		case p := <-a.in:
			if batch = append(batch, p); len(batch) < batchMax {
				continue
			}
		case <-tick.C:
			if len(batch) == 0 {
				continue
			}
		}
		err := a.insert(ctx, batch)
		if err != nil {
			slog.Error("clickhouse: insert", "rows", len(batch), "err", err)
		}
		for _, p := range batch {
			p.done <- err
		}
		batch = nil
	}
}

func (a *articleStore) insert(ctx context.Context, ps []pending) error {
	b, err := a.conn.PrepareBatch(ctx, "INSERT INTO articles")
	if err != nil {
		return err
	}
	defer b.Close()
	for _, p := range ps {
		r := p.r
		social := r.Social
		if social == nil {
			social = map[string]string{}
		}
		if err := b.Append(r.Site, r.URL, r.Canonical, r.Title, r.Description, r.Language, social, r.Text,
			opt(r.PublishedAt), r.PublishedFrom, opt(r.ModifiedAt), r.Class, uint16(r.Status), r.Error,
			r.Source, r.SourceKind, r.SourceTitle, opt(r.SourcePrevAt),
			r.DiscoveredAt, r.GrantedAt, opt(r.FetchedAt), r.ReportedAt, r.TraceID); err != nil {
			return err
		}
	}
	return b.Send()
}

// opt is a time for a Nullable column: NULL when zero.
func opt(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
