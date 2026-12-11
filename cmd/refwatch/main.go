// refwatch compares the crawler with Google News, per site, on two values
// (METRICS.md → Reference comparison):
//
//	found %  of the articles Google News listed, the share we reported too
//	lead     median of (Google News first listed it − we reported it), minutes
//
// It is evaluation only and runs beside the crawler. It contacts only
// news.google.com (never a crawled site: that would spend the site's
// budget), reads the crawler's articles.jsonl, and writes only under
// <data>/ref/:
//
//	ref/gnews.jsonl   every item Google News listed, with its first sighting
//	ref/stats.jsonl   every 5 min, one row per site (stream crawler_ref_stats)
//	ref/missed.jsonl  the newest snapshot's items we have no match for
//	                  (rewritten each time): where to look when found % is low
//
// A restart rebuilds everything from gnews.jsonl and articles.jsonl.
//
//	go run ./cmd/refwatch -sites sites.yaml -data data
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"exa-crawler/internal/oo"
	"exa-crawler/internal/page"
	"exa-crawler/internal/refsrc"
	"exa-crawler/internal/sites"
)

const (
	pollEvery = 5 * time.Minute // each site's Google News search
	pollGap   = 3 * time.Second // between two Google News requests
	statEvery = 5 * time.Minute // snapshots
)

func main() {
	sitesPath := flag.String("sites", "sites.yaml", "the crawler's site list")
	dataDir := flag.String("data", "data", "the crawler's data directory: articles.jsonl and start.json are read, ref/ is written")
	flag.Parse()

	var ship *oo.Shipper
	var handler slog.Handler = slog.NewTextHandler(os.Stderr, nil)
	if c, ok := oo.FromEnv(); ok {
		ship = oo.New(c)
		defer ship.Close()
		handler = oo.NewHandler(ship, "refwatch_logs", handler)
	}
	slog.SetDefault(slog.New(handler))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runStart, ok := waitStart(ctx, *dataDir)
	if !ok {
		return
	}
	refDir := filepath.Join(*dataDir, "ref")
	if err := os.MkdirAll(refDir, 0o755); err != nil {
		slog.Error("create ref dir", "err", err)
		os.Exit(1)
	}

	store := refsrc.NewStore()
	itemsPath := filepath.Join(refDir, "gnews.jsonl")
	n := readItems(itemsPath, store)
	ours := &tailer{path: filepath.Join(*dataDir, "articles.jsonl")}
	m := ours.read(store)
	slog.Info("refwatch started", "run_start", runStart.UTC().Format(time.RFC3339), "gnews_items", n, "our_articles", m)

	writeItem, closeItems := jsonl[refsrc.Item](itemsPath)
	defer closeItems()
	writeStat, closeStats := jsonl[refsrc.Stats](filepath.Join(refDir, "stats.jsonl"))
	defer closeStats()

	var mu sync.Mutex
	var current []sites.Site
	if err := sites.Watch(ctx, *sitesPath, 30*time.Second, func(c *sites.Config) {
		mu.Lock()
		current = c.Sites
		mu.Unlock()
	}); err != nil {
		slog.Error("load sites", "path", *sitesPath, "err", err)
		os.Exit(1)
	}
	siteList := func() []sites.Site {
		mu.Lock()
		defer mu.Unlock()
		return current
	}

	var wg sync.WaitGroup
	wg.Go(func() { poll(ctx, store, siteList, writeItem) })

	snapshot := func() {
		ours.read(store)
		now := time.Now()
		store.Prune(now)
		rows := 0
		var missed []refsrc.Item
		for _, s := range siteList() {
			missed = append(missed, store.Missed(s.Domain, now, runStart)...)
			st, ok := store.Snapshot(s.Domain, now, runStart)
			if !ok {
				continue // too few Google News items: skipped
			}
			rows++
			writeStat(st)
			if ship != nil {
				ship.SendAt("crawler_ref_stats", st.Time, st)
			}
		}
		if err := writeAll(filepath.Join(refDir, "missed.jsonl"), missed); err != nil {
			slog.Warn("write missed items", "err", err)
		}
		slog.Info("reference snapshot", "sites", rows, "missed", len(missed))
	}
	snapshot() // gnews.jsonl holds hours of history: show it at once
	tick := time.NewTicker(statEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		case <-tick.C:
			snapshot()
		}
	}
}

// poll searches Google News for each site in turn, every pollEvery per
// site and pollGap apart, backing off when throttled.
func poll(ctx context.Context, store *refsrc.Store, siteList func() []sites.Site, write func(refsrc.Item)) {
	g := &refsrc.GNews{Client: refsrc.NewClient()}
	last := map[string]time.Time{}
	var backoff time.Duration
	for {
		if !sleep(ctx, max(pollGap, backoff)) {
			return
		}
		var due *sites.Site
		for _, s := range siteList() {
			if time.Since(last[s.Domain]) >= pollEvery && (due == nil || last[s.Domain].Before(last[due.Domain])) {
				due = &s
			}
		}
		if due == nil {
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, time.Minute)
		items, err := g.Poll(pctx, *due)
		cancel()
		now := time.Now()
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, refsrc.ErrThrottled):
			backoff = min(max(2*backoff, 30*time.Second), 10*time.Minute)
			slog.Warn("google news throttled, backing off", "site", due.Domain, "for", backoff.String())
			continue
		case err != nil:
			backoff = 0
			slog.Warn("google news poll failed", "site", due.Domain, "err", err)
			last[due.Domain] = now.Add(time.Minute - pollEvery) // retry in a minute
			continue
		}
		backoff = 0
		// The first poll of a site after a start (or a gap) lists items
		// Google News got at an unknown time: no lead for those.
		baseline := last[due.Domain].IsZero() || now.Sub(last[due.Domain]) > 2*pollEvery
		last[due.Domain] = now
		for _, it := range store.AddItems(items, now, baseline) {
			write(it)
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// waitStart reads the crawler's start.json, waiting for the crawler to
// write it on a fresh run.
func waitStart(ctx context.Context, dir string) (time.Time, bool) {
	for {
		var f struct {
			Start time.Time `json:"start"`
		}
		if raw, err := os.ReadFile(filepath.Join(dir, "start.json")); err == nil && json.Unmarshal(raw, &f) == nil && !f.Start.IsZero() {
			return f.Start, true
		}
		slog.Info("waiting for the crawler's start.json", "dir", dir)
		if !sleep(ctx, 10*time.Second) {
			return time.Time{}, false
		}
	}
}

// readItems restores the Google News items written by earlier runs, with
// their first sightings.
func readItems(path string, store *refsrc.Store) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	cut := time.Now().Add(-refsrc.Keep)
	n := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var it refsrc.Item
		// Older files hold items from before ParseGNews dropped non-headlines.
		if json.Unmarshal(sc.Bytes(), &it) != nil || it.SeenAt.Before(cut) || !page.Headline(it.Title) {
			continue
		}
		n += len(store.AddItems([]refsrc.Item{it}, it.SeenAt, it.Baseline))
	}
	return n
}

// tailer reads articles.jsonl incrementally. A file that shrank was
// replaced: it is read again from the start.
type tailer struct {
	path string
	off  int64
}

func (t *tailer) read(store *refsrc.Store) int {
	f, err := os.Open(t.path)
	if err != nil {
		return 0
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && fi.Size() < t.off {
		t.off = 0
	}
	if _, err := f.Seek(t.off, io.SeekStart); err != nil {
		return 0
	}
	cut := time.Now().Add(-refsrc.Keep)
	r := bufio.NewReaderSize(f, 1<<20)
	n := 0
	for {
		line, err := r.ReadBytes('\n')
		if err != nil { // EOF or a partial last line: read it next time
			return n
		}
		t.off += int64(len(line))
		var o refsrc.Ours
		if json.Unmarshal(line, &o) != nil || o.DiscoveredAt.Before(cut) {
			continue
		}
		store.AddOurs(o)
		n++
	}
}

// jsonl opens path for appending and returns a goroutine-safe writer of one
// JSON line per value.
func jsonl[T any](path string) (write func(T), close func()) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		slog.Error("open output", "path", path, "err", err)
		os.Exit(1)
	}
	var mu sync.Mutex
	enc := json.NewEncoder(f)
	return func(v T) {
		mu.Lock()
		defer mu.Unlock()
		if err := enc.Encode(v); err != nil {
			slog.Error("write", "path", path, "err", err)
		}
	}, func() { f.Close() }
}

// writeAll replaces path with one JSON line per item, atomically.
func writeAll[T any](path string, items []T) error {
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	for _, it := range items {
		if err := enc.Encode(it); err != nil {
			f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
