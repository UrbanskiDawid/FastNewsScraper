// crawler: loads sites.yaml, keeps it in sync while running, and runs one
// worker per site. Each worker paces itself with its own budget and emits
// the articles it finds to a JSONL file.
package main

import (
	"bufio"
	"context"
	"encoding/json"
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
	blockPath := flag.String("blocklist", "", "path to the URL blocklist (one glob per line; reloaded while running)")
	poll := flag.Duration("poll", 5*time.Second, "how often to re-read the site list")
	out := flag.String("out", "articles.jsonl", "where to append emitted articles")
	reqLog := flag.String("requests", "requests.jsonl", "where to append one line per request sent (redirect hops included)")
	cacheDir := flag.String("cache", "", "serve pages from this disk cache instead of the network (dev only; see cmd/prefetch)")
	record := flag.String("record", "", "fetch from the network and also save every response to this cache dir")
	runs := flag.String("runs", "", "keep the run in <runs>/<run_id>/ (articles.jsonl, requests.jsonl, crawler.log, state/, cache/); <runs>/current names the run, and a restart continues it")
	newRun := flag.Bool("new-run", false, "with -runs: start a new run (new baseline, nothing learned) instead of continuing <runs>/current")
	flag.Parse()

	runStart := time.Now()
	runID := runStart.UTC().Format("20060102-150405") // also the run directory name
	statsPath := "stats.jsonl"
	sourcesPath := "sources.jsonl"
	var logOut io.Writer = os.Stderr
	var runDir, stateDir string
	resumed := false
	if *runs != "" {
		if !*newRun {
			if m, ok := currentRun(*runs); ok {
				runID, runStart, resumed = m.RunID, m.RunStart, true
			}
		}
		dir := filepath.Join(*runs, runID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			slog.Error("create run dir", "err", err)
			os.Exit(1)
		}
		if !resumed {
			if err := startRun(*runs, runMeta{RunID: runID, RunStart: runStart}); err != nil {
				slog.Error("start run", "err", err)
				os.Exit(1)
			}
		}
		stateDir = filepath.Join(dir, "state")
		*out = filepath.Join(dir, "articles.jsonl")
		*reqLog = filepath.Join(dir, "requests.jsonl")
		statsPath = filepath.Join(dir, "stats.jsonl")
		sourcesPath = filepath.Join(dir, "sources.jsonl")
		if *cacheDir == "" {
			*record = filepath.Join(dir, "cache")
		}
		lf, err := os.OpenFile(filepath.Join(dir, "crawler.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			slog.Error("open log", "err", err)
			os.Exit(1)
		}
		defer lf.Close()
		logOut = io.MultiWriter(os.Stderr, lf)
		runDir = dir
	}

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
	switch {
	case resumed:
		slog.Info("run continued", "dir", runDir, "run_id", runID, "run_start", runStart.UTC().Format(time.RFC3339),
			"phase", map[bool]string{true: "setup", false: "steady"}[time.Now().Before(runStart.Add(setupDuration))])
	case runDir != "":
		slog.Info("run started", "dir", runDir, "run_id", runID)
	}
	// The requests an earlier process of this run sent in the last minute:
	// each site's budget starts from them, so a restart cannot burst.
	var prior map[string][]time.Time
	if resumed {
		prior = recentGrants(*reqLog, time.Now())
	}

	writeArt, closeOut := jsonl[crawl.Record](*out)
	defer closeOut()
	writeReq, closeReq := jsonl[fetch.RequestLog](*reqLog)
	defer closeReq()
	writeStats, closeStats := jsonl[crawl.SiteStats](statsPath)
	defer closeStats()
	writeSources, closeSources := jsonl[crawl.SourceStats](sourcesPath)
	defer closeSources()
	emit, logReq, stats, srcStats := writeArt, writeReq, writeStats, writeSources
	if ship != nil {
		srcStats = func(s crawl.SourceStats) { writeSources(s); ship.Send("crawler_source_stats", s) }
		emit = func(r crawl.Record) { writeArt(r); ship.Send("crawler_articles", r) }
		logReq = func(l fetch.RequestLog) { writeReq(l); ship.Send("crawler_requests", l) }
		stats = func(s crawl.SiteStats) { writeStats(s); ship.Send("crawler_site_stats", s) }
	}

	h := fetch.NewHTTP()
	h.Log = logReq
	h.RunID = runID
	var tr fetch.Transport = h
	offline := *cacheDir != ""
	switch {
	case offline:
		tr = fetch.Cache{Dir: *cacheDir}
		slog.Info("offline: serving pages from disk cache", "dir", *cacheDir)
	case *record != "":
		tr = fetch.Recorder{Next: tr, Cache: fetch.Cache{Dir: *record}}
	}
	var snapshot func(*fetch.Response) error
	if *record != "" {
		snapshot = fetch.Cache{Dir: *record}.Snapshot
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg := crawl.Config{
		Transport:   tr,
		Emit:        emit,
		SetupUntil:  runStart.Add(setupDuration),
		RunID:       runID,
		RunStart:    runStart,
		Stats:       stats,
		SourceStats: srcStats,
		Offline:     offline,
		Snapshot:    snapshot,
		StateDir:    stateDir,
	}
	if *blockPath != "" {
		bl, err := sites.WatchBlocklist(ctx, *blockPath, *poll)
		if err != nil {
			slog.Error("load blocklist", "path", *blockPath, "err", err)
			os.Exit(1)
		}
		cfg.Blocklist = bl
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

// runMeta is <runs>/<run_id>/run.json: what a restart needs to continue
// the run.
type runMeta struct {
	RunID    string    `json:"run_id"`
	RunStart time.Time `json:"run_start"`
}

// currentRun reads the run <runs>/current points to.
func currentRun(runs string) (runMeta, bool) {
	id, err := os.Readlink(filepath.Join(runs, "current"))
	if err != nil {
		return runMeta{}, false
	}
	raw, err := os.ReadFile(filepath.Join(runs, filepath.Base(id), "run.json"))
	var m runMeta
	if err == nil {
		err = json.Unmarshal(raw, &m)
	}
	if err != nil || m.RunID == "" || m.RunStart.IsZero() {
		slog.Warn("current run unreadable, starting a new one", "runs", runs, "current", id, "err", err)
		return runMeta{}, false
	}
	return m, true
}

// startRun writes the new run's run.json and points <runs>/current at it.
func startRun(runs string, m runMeta) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(runs, m.RunID, "run.json"), raw, 0o644); err != nil {
		return err
	}
	tmp := filepath.Join(runs, ".current.tmp")
	os.Remove(tmp)
	if err := os.Symlink(m.RunID, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(runs, "current"))
}

// recentGrants reads the end of a run's requests.jsonl and returns, per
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
