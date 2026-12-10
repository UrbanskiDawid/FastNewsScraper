// prefetch fills the disk cache used by `crawler -cache`: for every site it
// fetches the homepage and then up to -articles of the article links found
// on it, at most 1 request per second per site (redirects included). Development only: a
// scored run must not use pages fetched outside that run.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"exa-crawler/internal/fetch"
	"exa-crawler/internal/page"
	"exa-crawler/internal/sites"
)

func main() {
	path := flag.String("sites", "sites.yaml", "path to the site list")
	dir := flag.String("cache", "cache", "cache directory")
	articles := flag.Int("articles", 30, "max articles to fetch per site")
	only := flag.String("site", "", "prefetch only this domain")
	flag.Parse()

	cfg, err := sites.Load(*path)
	if err != nil {
		slog.Error("load sites", "err", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cache := fetch.Cache{Dir: *dir}
	rec := fetch.Recorder{Next: fetch.NewHTTP(), Cache: cache}
	// Same budget as a run's setup phase: 1 request/s per site, redirect
	// hops included (spent inside the transport).
	setupForever := time.Now().Add(24 * time.Hour)

	var wg sync.WaitGroup
	for _, s := range cfg.Sites {
		if *only != "" && s.Domain != sites.NormalizeDomain(*only) {
			continue
		}
		b := fetch.NewBudget(s.Domain, s.RPM, setupForever)
		wg.Go(func() { site(fetch.WithBudget(ctx, b), rec, cache, s.Domain, *articles) })
	}
	wg.Wait()
}

func site(ctx context.Context, rec fetch.Recorder, cache fetch.Cache, domain string, max int) {
	home := "https://" + domain + "/"
	resp, err := rec.Get(ctx, home) // always refreshed: the homepage is what changes
	if err != nil {
		slog.Error("homepage", "site", domain, "err", err)
		return
	}
	links := page.ArticleLinks(resp.FinalURL, domain, resp.Body, resp.Header.Get("Content-Type"))
	slog.Info("homepage", "site", domain, "status", resp.Status, "final", resp.FinalURL, "bytes", len(resp.Body), "articles", len(links))

	got, cached, failed := 0, 0, 0
	for _, l := range links {
		u := l.URL
		if got+cached >= max {
			break
		}
		if cache.Has(u) {
			cached++
			continue
		}
		if ctx.Err() != nil {
			return
		}
		r, err := rec.Get(ctx, u)
		if err != nil || r.Status != 200 {
			failed++
			slog.Warn("article", "site", domain, "url", u, "err", err, "status", statusOf(r))
			continue
		}
		got++
	}
	slog.Info("done", "site", domain, "fetched", got, "already_cached", cached, "failed", failed)
}

func statusOf(r *fetch.Response) int {
	if r == nil {
		return 0
	}
	return r.Status
}
