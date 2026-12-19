package main

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"
)

// Records written at once land in one batch, a record written twice is
// one row, and every field reads back. Needs a ClickHouse: CH_DSN, e.g.
// clickhouse://crawler:pw@127.0.0.1:9000/default (docker compose up clickhouse).
func TestArticleStore(t *testing.T) {
	dsn := os.Getenv("CH_DSN")
	if dsn == "" {
		t.Skip("CH_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a, err := openArticles(dsn)
	if err != nil {
		t.Fatal(err)
	}
	go a.run(ctx)
	site := "test-" + time.Now().Format("150405.000")
	now := time.Now().UTC().Truncate(time.Millisecond)
	recs := []Record{
		{Site: site, URL: "https://x.test/a", Title: "A", Class: "new", Social: map[string]string{"og:type": "article"},
			PublishedAt: now.Add(-time.Minute), DiscoveredAt: now, GrantedAt: now, ReportedAt: now},
		{Site: site, URL: "https://x.test/b", Class: "failed", Status: 404, DiscoveredAt: now, GrantedAt: now, ReportedAt: now},
	}
	recs = append(recs, recs[0]) // a redelivery
	var wg sync.WaitGroup
	for _, r := range recs {
		wg.Go(func() {
			if err := a.write(ctx, r); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	defer a.conn.Exec(context.Background(), "ALTER TABLE articles DELETE WHERE site = ?", site)

	var n uint64
	var title string
	var pub *time.Time
	var social map[string]string
	if err := a.conn.QueryRow(ctx, "SELECT count() FROM articles FINAL WHERE site = ?", site).Scan(&n); err != nil || n != 2 {
		t.Fatalf("%d rows, want 2 (err %v)", n, err)
	}
	if err := a.conn.QueryRow(ctx, "SELECT title, published_at, social FROM articles FINAL WHERE site = ? AND url = ?", site, "https://x.test/a").
		Scan(&title, &pub, &social); err != nil {
		t.Fatal(err)
	}
	if title != "A" || pub == nil || !pub.Equal(recs[0].PublishedAt) || social["og:type"] != "article" {
		t.Errorf("read back %q %v %v", title, pub, social)
	}
}
