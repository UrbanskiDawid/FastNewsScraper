// newscrawler finds new articles on a list of news sites as soon as they
// are published, within each site's request budget, and emits each one
// parsed. It measures where every article's latency goes and compares
// itself with Google News, live, in OpenObserve. See README.md.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Site is one line of the site list.
type Site struct {
	Domain string // covers all of its subdomains
	RPM    int    // steady-state requests per minute
}

func main() {
	sites := flag.String("sites", "sites.txt", "the site list: domain and requests/minute per line")
	data := flag.String("data", "data", "the run's directory: a restart continues the run kept there, an empty one starts a new run")
	boards := flag.Bool("dashboards", false, "only upsert the dashboards (OO_URL, OO_USER, OO_PASSWORD), without restarting the crawler")
	flag.Parse()
	if *boards {
		provision(context.Background())
		return
	}
	if err := run(*sites, *data); err != nil {
		slog.Error("crawler", "err", err)
		os.Exit(1)
	}
}

func run(sitesPath, dir string) error {
	if err := os.MkdirAll(filepath.Join(dir, "state"), 0o755); err != nil {
		return err
	}
	logFile, err := os.OpenFile(filepath.Join(dir, "crawler.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(io.MultiWriter(os.Stderr, logFile), nil)))
	sites, err := readSites(sitesPath)
	if err != nil {
		return err
	}
	start, resumed, err := runStart(dir)
	if err != nil {
		return err
	}
	slog.Info("run", "start", start.Format(time.RFC3339), "resumed", resumed, "sites", len(sites))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	oo := newShipper() // nil without OO_URL: then the files are all there is
	defer oo.Close()
	go provision(ctx)

	ref, err := newRef(start, sites, dir) // replays articles.jsonl: before anything is appended to it
	if err != nil {
		return err
	}
	writeArticle, err := appender[Record](filepath.Join(dir, "articles.jsonl"))
	if err != nil {
		return err
	}
	writeRequest, err := appender[RequestLog](filepath.Join(dir, "requests.jsonl"))
	if err != nil {
		return err
	}
	writeSite, err := appender[SiteStats](filepath.Join(dir, "sites.jsonl"))
	if err != nil {
		return err
	}
	fetcher := newFetcher(func(l RequestLog) { writeRequest(l); oo.Send("crawler_requests", l.Time, l) })
	emit := func(r Record) { writeArticle(r); oo.Send("crawler_articles", r.ReportedAt, r); ref.addOurs(r) }

	var wg sync.WaitGroup
	var workers []*Worker
	for _, s := range sites {
		w := newWorker(s, start, fetcher, emit, filepath.Join(dir, "state"))
		if resumed {
			// The previous process may have spent the last minute's budget.
			w.budget.pause(time.Now().Add(time.Minute))
		}
		workers = append(workers, w)
		wg.Go(func() { w.run(ctx) })
	}
	wg.Go(func() { ref.run(ctx, func(st RefStats) { oo.Send("crawler_ref", st.Time, st) }) })
	wg.Go(func() { // each site's queue, once a minute
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				for _, w := range workers {
					st := w.stats(now)
					writeSite(st)
					oo.Send("crawler_sites", now, st)
				}
			}
		}
	})
	wg.Wait()
	slog.Info("stopped")
	return nil
}

// readSites reads the site list: "domain rpm" per line, # comments; further
// columns (the appendix's expected volumes) are for the reader.
func readSites(path string) ([]Site, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []Site
	for i, line := range strings.Split(string(b), "\n") {
		line, _, _ = strings.Cut(line, "#")
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		rpm := 0
		if len(f) >= 2 {
			rpm, _ = strconv.Atoi(f[1])
		}
		if rpm < 1 {
			return nil, fmt.Errorf("%s:%d: want: domain rpm", path, i+1)
		}
		out = append(out, Site{Domain: strings.ToLower(f[0]), RPM: rpm})
	}
	return out, nil
}

// runStart reads the run's start from run.json, or starts a new run. The
// start is the "new article" cut-off and the end of setup + 10 min: a
// restart must not move it.
func runStart(dir string) (start time.Time, resumed bool, err error) {
	path := filepath.Join(dir, "run.json")
	var f struct {
		Start time.Time `json:"start"`
	}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &f); err != nil || f.Start.IsZero() {
			return time.Time{}, false, fmt.Errorf("%s unreadable (fix it, or empty the directory to start over): %v", path, err)
		}
		return f.Start, true, nil
	}
	f.Start = time.Now().UTC()
	b, _ := json.Marshal(f)
	return f.Start, false, os.WriteFile(path, b, 0o644)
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
