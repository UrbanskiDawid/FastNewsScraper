package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// A record written reads back. Needs a ClickHouse: CH_DSN, e.g.
// clickhouse://crawler:pw@127.0.0.1:9000/default (docker compose up clickhouse).
func TestArticleStore(t *testing.T) {
	dsn := os.Getenv("CH_DSN")
	if dsn == "" {
		t.Skip("CH_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	write, err := openArticles(dsn)
	if err != nil {
		t.Fatal(err)
	}
	site, now := "test-"+time.Now().Format("150405.000"), time.Now().UTC().Truncate(time.Millisecond)
	if err := write(ctx, Record{Site: site, URL: "https://x.test/a", Title: "A", PublishedAt: now.Add(-time.Minute),
		DiscoveredAt: now, FetchedAt: now}); err != nil {
		t.Fatal(err)
	}
	opts, _ := clickhouse.ParseDSN(dsn)
	conn, err := clickhouse.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Exec(context.Background(), "ALTER TABLE articles DELETE WHERE site = ?", site)
	var title string
	var pub *time.Time
	if err := conn.QueryRow(ctx, "SELECT title, published_at FROM articles WHERE site = ?", site).Scan(&title, &pub); err != nil {
		t.Fatal(err)
	}
	if title != "A" || pub == nil || !pub.Equal(now.Add(-time.Minute)) {
		t.Errorf("read back %q %v", title, pub)
	}
}
