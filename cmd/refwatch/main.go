// refwatch compares the crawler with outside references ("golden sources":
// GDELT and Google News) per site: how many articles each side has, which
// ones only one side has, and who had each shared article first.
//
// It is evaluation only and runs beside the crawler. It contacts only the
// references' own hosts (never a crawled site: that would spend the site's
// budget), reads the crawler's articles.jsonl read-only, and writes only
// under <data>/ref/:
//
//	ref/<ref>.jsonl     every item a reference listed (stream crawler_reference)
//	ref/polls.jsonl     every poll of a reference (stream crawler_ref_polls)
//	ref/compare.jsonl   one row per article and reference, once it is -settle
//	                    old (stream crawler_ref_compare, Crawler · Reference)
//	ref/state.json      what survives a restart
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
	"strings"
	"sync"
	"syscall"
	"time"

	"exa-crawler/internal/oo"
	"exa-crawler/internal/refsrc"
	"exa-crawler/internal/sites"
)

// PollRecord is one poll of a reference for one site.
type PollRecord struct {
	Time   time.Time `json:"time"`
	Site   string    `json:"site"`
	Ref    string    `json:"ref"`
	Items  int       `json:"items"`  // items for the site in the answer
	Fresh  int       `json:"fresh"`  // items not seen in an earlier poll
	Capped bool      `json:"capped"` // the answer hit the reference's cap: it may miss articles
	Ms     int64     `json:"ms"`
	Error  string    `json:"error"` // "" = ok
}

func main() {
	sitesPath := flag.String("sites", "sites.yaml", "the crawler's site list")
	dataDir := flag.String("data", "data", "the crawler's data directory: articles.jsonl and start.json are read, ref/ is written")
	settle := flag.Duration("settle", 3*time.Hour, "judge an article this long after either side first had it")
	refs := flag.String("refs", "gdelt,gnews", "references to poll")
	gdeltEvery := flag.Duration("gdelt-every", 15*time.Minute, "GDELT poll interval per site")
	gnewsEvery := flag.Duration("gnews-every", 5*time.Minute, "Google News poll interval per site")
	flag.Parse()

	var ship *oo.Shipper
	var handler slog.Handler = slog.NewTextHandler(os.Stderr, nil)
	if c, ok := oo.FromEnv(); ok {
		ship = oo.New(c)
		defer ship.Close()
		handler = oo.NewHandler(ship, "refwatch_logs", handler)
	}
	slog.SetDefault(slog.New(handler))
	if ship != nil {
		ship.Send("crawler_ref_compare", refsrc.SchemaRow(time.Now())) // every field in the schema from the start
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	start, ok := waitStart(ctx, *dataDir)
	if !ok {
		return
	}
	refDir := filepath.Join(*dataDir, "ref")
	if err := os.MkdirAll(refDir, 0o755); err != nil {
		slog.Error("create ref dir", "err", err)
		os.Exit(1)
	}

	client := refsrc.NewClient()
	var sources []refsrc.Source
	for _, name := range strings.Split(*refs, ",") {
		switch strings.TrimSpace(name) {
		case "gdelt":
			sources = append(sources, &refsrc.GDELT{Client: client, Every: *gdeltEvery})
		case "gnews":
			sources = append(sources, &refsrc.GNews{Client: client, Every: *gnewsEvery})
		case "":
		default:
			slog.Error("unknown reference", "ref", name)
			os.Exit(1)
		}
	}
	res := map[string]time.Duration{}
	for _, s := range sources {
		res[s.Name()] = s.Resolution()
	}

	tr := refsrc.NewTracker(start, *settle, res)
	statePath := filepath.Join(refDir, "state.json")
	if err := tr.Load(statePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("ref state not loaded, starting fresh", "err", err)
	}

	// Our articles: everything in articles.jsonl now (before the first
	// Prune, so restored judgements apply), then whatever is appended.
	tail := &tailer{path: filepath.Join(*dataDir, "articles.jsonl"), keep: tr.Keep}
	n := tail.read(tr)
	slog.Info("refwatch started", "start", start.UTC().Format(time.RFC3339), "refs", *refs, "settle", settle.String(), "our_articles", n)

	writeItem, closeItems := jsonlByRef(refDir)
	defer closeItems()
	writePoll, closePolls := jsonl[PollRecord](filepath.Join(refDir, "polls.jsonl"))
	defer closePolls()
	writeRow, closeRows := jsonl[refsrc.Row](filepath.Join(refDir, "compare.jsonl"))
	defer closeRows()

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
	for _, src := range sources {
		wg.Go(func() {
			poller{src: src, tr: tr, sites: siteList, onPoll: func(p PollRecord, fresh []refsrc.Item) {
				writePoll(p)
				for _, it := range fresh {
					writeItem(it)
				}
				if ship != nil {
					ship.SendAt("crawler_ref_polls", p.Time, p)
					for _, it := range fresh {
						ship.SendAt("crawler_reference", it.SeenAt, it)
					}
				}
			}}.run(ctx)
		})
	}

	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	lastPrune := time.Now()
	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			if err := tr.Save(statePath); err != nil {
				slog.Error("save ref state", "err", err)
			}
			return
		case <-tick.C:
		}
		tail.read(tr)
		now := time.Now()
		rows := tr.Finalise(now)
		for _, r := range rows {
			writeRow(r)
			if ship != nil {
				ship.SendAt("crawler_ref_compare", r.Time, r)
			}
		}
		if now.Sub(lastPrune) > 30*time.Minute {
			tr.Prune(now)
			lastPrune = now
		}
		if err := tr.Save(statePath); err != nil {
			slog.Error("save ref state", "err", err)
		}
		if len(rows) > 0 {
			slog.Info("articles judged", "rows", len(rows))
		}
	}
}

// poller polls one reference, one site at a time: the site whose last poll
// is oldest once its interval has passed, at least Gap apart, backing off
// when the reference throttles.
type poller struct {
	src    refsrc.Source
	tr     *refsrc.Tracker
	sites  func() []sites.Site
	onPoll func(PollRecord, []refsrc.Item)
}

func (p poller) run(ctx context.Context) {
	last := map[string]time.Time{}
	var backoff time.Duration
	var prev time.Time
	for {
		wait := p.src.Gap() - time.Since(prev)
		if backoff > 0 {
			wait = backoff
		}
		if !sleep(ctx, max(wait, time.Second)) {
			return
		}
		var due *sites.Site
		for _, s := range p.sites() {
			if time.Since(last[s.Domain]) < p.src.Interval() {
				continue
			}
			if due == nil || last[s.Domain].Before(last[due.Domain]) {
				due = &s
			}
		}
		if due == nil {
			continue
		}
		prev = time.Now()
		pctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		items, capped, err := p.src.Poll(pctx, *due)
		cancel()
		if ctx.Err() != nil {
			return
		}
		now := time.Now()
		rec := PollRecord{Time: now, Site: due.Domain, Ref: p.src.Name(), Items: len(items), Capped: capped, Ms: now.Sub(prev).Milliseconds()}
		switch {
		case errors.Is(err, refsrc.ErrThrottled):
			backoff = min(max(2*backoff, 30*time.Second), 10*time.Minute)
			rec.Error = err.Error()
			slog.Warn("reference throttled, backing off", "ref", p.src.Name(), "site", due.Domain, "for", backoff.String())
			p.onPoll(rec, nil)
			continue // the same site stays due
		case err != nil:
			backoff = 0
			rec.Error = err.Error()
			slog.Warn("reference poll failed", "ref", p.src.Name(), "site", due.Domain, "err", err)
			last[due.Domain] = now.Add(-p.src.Interval() + time.Minute) // retry in a minute
			p.onPoll(rec, nil)
			continue
		}
		backoff = 0
		// A poll after none (start, restart) or after a long gap sees items
		// listed at an unknown time before it.
		baseline := last[due.Domain].IsZero() || now.Sub(last[due.Domain]) > 2*p.src.Interval()
		last[due.Domain] = now
		p.tr.Polled(p.src.Name(), due.Domain, now, p.src.Lookback())
		fresh := p.tr.AddRef(items, now, baseline)
		rec.Fresh = len(fresh)
		if capped {
			slog.Warn("reference answer capped: it may leave out articles", "ref", p.src.Name(), "site", due.Domain, "items", len(items))
		}
		p.onPoll(rec, fresh)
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
		raw, err := os.ReadFile(filepath.Join(dir, "start.json"))
		if err == nil {
			var f struct {
				Start time.Time `json:"start"`
			}
			if json.Unmarshal(raw, &f) == nil && !f.Start.IsZero() {
				return f.Start, true
			}
		}
		slog.Info("waiting for the crawler's start.json", "dir", dir)
		if !sleep(ctx, 10*time.Second) {
			return time.Time{}, false
		}
	}
}

// tailer reads articles.jsonl incrementally. A file that shrank was
// replaced: it is read again from the start.
type tailer struct {
	path string
	keep time.Duration
	off  int64
}

func (t *tailer) read(tr *refsrc.Tracker) int {
	f, err := os.Open(t.path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("read articles", "err", err)
		}
		return 0
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && fi.Size() < t.off {
		t.off = 0
	}
	if _, err := f.Seek(t.off, io.SeekStart); err != nil {
		return 0
	}
	cut := time.Now().Add(-t.keep)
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
		tr.AddOurs(o)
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

// jsonlByRef writes each reference's items to ref/<ref>.jsonl.
func jsonlByRef(dir string) (write func(refsrc.Item), close func()) {
	var mu sync.Mutex
	writers := map[string]func(refsrc.Item){}
	var closers []func()
	return func(it refsrc.Item) {
			mu.Lock()
			w := writers[it.Ref]
			if w == nil {
				var c func()
				w, c = jsonl[refsrc.Item](filepath.Join(dir, it.Ref+".jsonl"))
				writers[it.Ref] = w
				closers = append(closers, c)
			}
			mu.Unlock()
			w(it)
		}, func() {
			mu.Lock()
			defer mu.Unlock()
			for _, c := range closers {
				c()
			}
		}
}
