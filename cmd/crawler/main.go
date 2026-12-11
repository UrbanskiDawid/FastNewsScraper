// crawler: loads sites.yaml, keeps it in sync while running, and runs one
// worker per site. Each worker paces itself with its own budget and emits
// the articles it finds to a JSONL file.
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

	"exa-crawler/internal/crawl"
	"exa-crawler/internal/fetch"
	"exa-crawler/internal/oo"
	"exa-crawler/internal/sites"
)

// Setup phase: for the first 10 minutes of a run every site may use 1 req/s.
const setupDuration = 10 * time.Minute

type running struct {
	w      *crawl.Worker
	cancel context.CancelFunc
}

func main() {
	path := flag.String("sites", "sites.yaml", "path to the site list")
	poll := flag.Duration("poll", 5*time.Second, "how often to re-read the site list")
	dataDir := flag.String("data", "data", "where everything is kept (articles.jsonl, requests.jsonl, stats.jsonl, sources.jsonl, crawler.log, state/, start.json); a restart continues from it, an empty dir starts over")
	flag.Parse()

	dir := *dataDir
	if err := os.MkdirAll(dir, 0o755); err != nil {
		slog.Error("create data dir", "err", err)
		os.Exit(1)
	}
	start, resumed := readStart(dir)
	if !resumed {
		start = time.Now()
		if err := writeStart(dir, start); err != nil {
			slog.Error("write start", "err", err)
			os.Exit(1)
		}
	}
	reqLog := filepath.Join(dir, "requests.jsonl")
	lf, err := os.OpenFile(filepath.Join(dir, "crawler.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		slog.Error("open log", "err", err)
		os.Exit(1)
	}
	defer lf.Close()
	logOut := io.MultiWriter(os.Stderr, lf)

	// Logs (and request/article records) also go to OpenObserve when
	// OO_URL is set. Shipping never blocks: if it is down, records are
	// dropped there and still land on stderr / crawler.log / the JSONL files.
	var ship *oo.Shipper
	var handler slog.Handler = slog.NewTextHandler(logOut, nil)
	if c, ok := oo.FromEnv(); ok {
		ship = oo.New(c)
		defer ship.Close()
		handler = oo.NewHandler(ship, "crawler_logs", handler)
	}
	slog.SetDefault(slog.New(handler))
	if ship != nil {
		slog.Info("shipping logs to openobserve", "url", os.Getenv("OO_URL"), "org", os.Getenv("OO_ORG"))
	}
	if resumed {
		slog.Info("continued", "dir", dir, "start", start.UTC().Format(time.RFC3339),
			"phase", map[bool]string{true: "setup", false: "steady"}[time.Now().Before(start.Add(setupDuration))])
	} else {
		slog.Info("started", "dir", dir)
	}
	// The requests an earlier process sent in the last minute:
	// each site's budget starts from them, so a restart cannot burst.
	var prior map[string][]time.Time
	if resumed {
		prior = recentGrants(reqLog, time.Now())
	}

	writeArt, closeOut := jsonl[crawl.Record](filepath.Join(dir, "articles.jsonl"))
	defer closeOut()
	writeReq, closeReq := jsonl[fetch.RequestLog](reqLog)
	defer closeReq()
	writeStats, closeStats := jsonl[crawl.SiteStats](filepath.Join(dir, "stats.jsonl"))
	defer closeStats()
	writeSources, closeSources := jsonl[crawl.SourceStats](filepath.Join(dir, "sources.jsonl"))
	defer closeSources()
	emit, logReq, stats, srcStats := writeArt, writeReq, writeStats, writeSources
	if ship != nil {
		srcStats = func(s crawl.SourceStats) { writeSources(s); ship.SendAt("crawler_source_stats", s.Time, s) }
		emit = func(r crawl.Record) { writeArt(r); ship.Send("crawler_articles", r) }
		logReq = func(l fetch.RequestLog) { writeReq(l); ship.SendAt("crawler_requests", l.Time, l) }
		stats = func(s crawl.SiteStats) { writeStats(s); ship.SendAt("crawler_site_stats", s.Time, s) }
	}

	h := fetch.NewHTTP()
	h.Log = logReq

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg := crawl.Config{
		Transport:   h,
		Emit:        emit,
		SetupUntil:  start.Add(setupDuration),
		RunStart:    start,
		Stats:       stats,
		SourceStats: srcStats,
		StateDir:    filepath.Join(dir, "state"),
	}
	workers := map[string]*running{}
	var wg sync.WaitGroup // workers save their state on the way out

	// apply runs on the watcher goroutine only, so workers needs no lock.
	apply := func(c *sites.Config) {
		want := map[string]sites.Site{}
		for _, s := range c.Sites {
			want[s.Domain] = s
		}
		for d, r := range workers {
			if _, ok := want[d]; !ok {
				r.cancel()
				delete(workers, d)
				slog.Info("site removed", "site", d)
			}
		}
		for d, s := range want {
			if r, ok := workers[d]; ok {
				r.w.Update(s)
				continue
			}
			wctx, cancel := context.WithCancel(ctx)
			w := crawl.New(s, cfg)
			if resumed {
				w.Budget().Seed(prior[d], time.Now())
			}
			workers[d] = &running{w: w, cancel: cancel}
			wg.Go(func() { w.Run(wctx) })
			slog.Info("site added", "site", d, "rpm", s.RPM, "restored", w.Restored())
		}
	}

	if err := sites.Watch(ctx, *path, *poll, apply); err != nil {
		slog.Error("load sites", "path", *path, "err", err)
		os.Exit(1)
	}
	<-ctx.Done()
	slog.Info("shutting down")
	wg.Wait()
}

// start.json keeps the start time: the "new article" cut-off and the end of
// the setup phase, which a restart must not move.
type startFile struct {
	Start time.Time `json:"start"`
}

// readStart reads <dir>/start.json; false means start over.
func readStart(dir string) (time.Time, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, "start.json"))
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, false
	}
	var f startFile
	if err == nil {
		err = json.Unmarshal(raw, &f)
	}
	if err != nil || f.Start.IsZero() {
		slog.Warn("start.json unreadable, starting over", "dir", dir, "err", err)
		return time.Time{}, false
	}
	return f.Start, true
}

func writeStart(dir string, t time.Time) error {
	raw, err := json.MarshalIndent(startFile{Start: t}, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "start.json.tmp")
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "start.json"))
}

// recentGrants reads the end of requests.jsonl and returns, per
// site, the grant times of the requests sent in the minute before now.
func recentGrants(path string, now time.Time) map[string][]time.Time {
	out := map[string][]time.Time{}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	const tail = 8 << 20 // far more than a minute of requests
	if fi, err := f.Stat(); err == nil && fi.Size() > tail {
		f.Seek(fi.Size()-tail, io.SeekStart)
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	cut := now.Add(-time.Minute)
	for sc.Scan() {
		var r fetch.RequestLog
		if json.Unmarshal(sc.Bytes(), &r) != nil || !r.Time.After(cut) { // the first line may be cut
			continue
		}
		out[r.Site] = append(out[r.Site], r.Time)
	}
	return out
}

// jsonl opens path for appending and returns a goroutine-safe writer of one
// JSON line per value. It exits the program if the file cannot be opened.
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
