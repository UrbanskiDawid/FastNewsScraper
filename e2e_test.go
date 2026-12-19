package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The whole pipeline, offline: a fake site behind every host name, and the
// scheduler, fetchers, parsers and sink on the embedded bus. The crawler
// must read robots.txt, find the news sitemap it names, and report the
// article published during the run, parsed — and never touch what
// robots.txt disallows.
func TestEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("end to end")
	}
	start := time.Now().Add(-setupFor - time.Minute) // steady state from the first request
	pub := start.Add(time.Minute).UTC().Format(time.RFC3339)
	var mu sync.Mutex
	asked, robotsDone, early := map[string]int{}, false, ""
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked[r.URL.Path]++
		if r.URL.Path != "/robots.txt" && !robotsDone && early == "" {
			early = r.URL.Path
		}
		mu.Unlock()
		switch r.URL.Path {
		case "/robots.txt":
			time.Sleep(2 * time.Second) // slower than the next grants
			mu.Lock()
			robotsDone = true
			mu.Unlock()
			fmt.Fprint(w, "User-agent: *\nDisallow: /private\nSitemap: https://x.test/news.xml\n")
		case "/":
			fmt.Fprint(w, `<html><body><a href="/private/2026/a-secret-story-here">x</a></body></html>`)
		case "/news.xml":
			fmt.Fprintf(w, `<urlset xmlns:news="http://www.google.com/schemas/sitemap-news/0.9">
				<url><loc>https://x.test/news/2026/flood-closes-the-schools</loc><news:news><news:publication_date>%s</news:publication_date>
				<news:title>Flood closes the schools</news:title></news:news></url>
				<url><loc>https://x.test/private/2026/a-secret-story-here</loc><news:news><news:publication_date>%s</news:publication_date></news:news></url>
				</urlset>`, pub, pub)
		case "/news/2026/flood-closes-the-schools":
			fmt.Fprintf(w, `<html><head><title>Flood closes the schools</title><meta property="og:title" content="Flood closes the schools">
				<meta property="article:published_time" content="%s"></head><body><article><p>Heavy rain flooded the town on Thursday,
				closing every school in the district until further notice from the council.</p></article></body></html>`, pub)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := newHTTPClient()
	tr := client.Transport.(*http.Transport)
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) { // every host is the fake site
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dir := t.TempDir()
	b, err := openBus(ctx, "", filepath.Join(dir, "nats"))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	st, err := openStore(filepath.Join(dir, "pebble"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sites := []Site{{Domain: "x.test", RPM: 600}}
	var roles sync.WaitGroup
	roles.Go(func() { runScheduler(ctx, b, st, sites, start, false) })
	roles.Go(func() { runFetchers(ctx, b, 8, client) })
	roles.Go(func() { runParsers(ctx, b, 2) })
	roles.Go(func() { runSink(ctx, b, dir) })

	var rec Record
	for rec.URL == "" && ctx.Err() == nil {
		time.Sleep(100 * time.Millisecond)
		readJSONL(filepath.Join(dir, "articles.jsonl"), func(r Record) { rec = r })
	}
	cancel()
	roles.Wait()
	if rec.Class != "new" || rec.Title != "Flood closes the schools" || rec.SourceKind != kindSitemap || !strings.Contains(rec.Text, "Heavy rain") {
		b, _ := os.ReadFile(filepath.Join(dir, "articles.jsonl"))
		t.Fatalf("record %s", b)
	}
	mu.Lock()
	defer mu.Unlock()
	if early != "" {
		t.Errorf("asked %s before robots.txt answered", early)
	}
	if asked["/private/2026/a-secret-story-here"] > 0 {
		t.Error("fetched a page robots.txt disallows")
	}
}
