package main

import (
	"context"
	"log/slog"
	"math"
	"path/filepath"
	"sync/atomic"
	"time"
)

const (
	setupFor   = 10 * time.Minute // the setup phase: 1 request/s per site
	kindHome   = "home"
	rateTau    = time.Hour     // memory of a source's rate of first finds
	exploreOne = 10            // every 10th poll explores
	evictAfter = 6 * time.Hour // a source without a first find this long gives its slot to a new one
	oldSlack   = time.Hour     // an item dated this long before the run start is old
	saveEvery  = 30 * time.Second
)

// Source is a page the worker polls for new article links (the homepage, a
// feed or a sitemap) and what it has learned about it.
type Source struct {
	URL       string    `json:"url"`
	Kind      string    `json:"kind"`   // home, feed or sitemap
	Origin    string    `json:"origin"` // how it was found
	Added     time.Time `json:"added"`
	LastPoll  time.Time `json:"last_poll"`
	LastOK    time.Time `json:"last_ok,omitzero"`    // its last good answer: what it listed then is known
	LastFirst time.Time `json:"last_first,omitzero"` // the last time it showed an article first
	Polls     int       `json:"polls"`
	Errors    int       `json:"errors"`
	Firsts    int       `json:"firsts"` // new articles it showed before any other source
	// FirstsD and HoursD are its first finds and the hours it was watched,
	// both decayed by rateTau: their ratio is its recent rate of first finds.
	FirstsD float64 `json:"firsts_d"`
	HoursD  float64 `json:"hours_d"`
}

// begin records a poll going out at now and decays what was learned.
func (s *Source) begin(now time.Time) {
	if !s.LastPoll.IsZero() {
		dt := now.Sub(s.LastPoll)
		d := math.Exp(-dt.Hours() / rateTau.Hours())
		s.FirstsD *= d
		s.HoursD = s.HoursD*d + dt.Hours()
	}
	s.LastPoll = now
	s.Polls++
}

// gain is how many first finds are probably waiting on s: its recent rate of
// first finds (one per hour while it is still unknown) times the hours since
// its last poll.
func (s *Source) gain(now time.Time) float64 {
	return (s.FirstsD + 1) / (s.HoursD + 1) * now.Sub(s.LastPoll).Hours()
}

// SiteStats is a site's article queue, once a minute (stream crawler_sites).
// Both rising means article fetches cannot keep up with discovery: the
// crawler is starving.
type SiteStats struct {
	Time    time.Time `json:"time"`
	Site    string    `json:"site"`
	Queue   int64     `json:"queue"`    // new articles found, not fetched yet
	OldestS float64   `json:"oldest_s"` // how long the oldest of them has waited
}

func (w *Worker) publish() {
	var oldest int64
	for _, p := range w.Queue {
		if t := p.Discovered.UnixNano(); oldest == 0 || t < oldest {
			oldest = t
		}
	}
	w.queued.Store(int64(len(w.Queue)))
	w.oldest.Store(oldest)
}

func (w *Worker) stats(now time.Time) SiteStats {
	st := SiteStats{Time: now, Site: w.site.Domain, Queue: w.queued.Load()}
	if t := w.oldest.Load(); t != 0 {
		st.OldestS = round1(now.Sub(time.Unix(0, t)).Seconds())
	}
	return st
}

// pending is a new article waiting to be fetched.
type pending struct {
	URL         string    `json:"url"`
	Source      string    `json:"source"`
	SourceKind  string    `json:"source_kind"`
	SourceTitle string    `json:"source_title,omitempty"`
	FeedPub     time.Time `json:"feed_pub,omitzero"` // what the feed or sitemap said
	FeedMod     time.Time `json:"feed_mod,omitzero"`
	PrevOK      time.Time `json:"prev_ok,omitzero"` // the source's previous good answer, which did not list it
	Discovered  time.Time `json:"discovered"`
	Retried     bool      `json:"retried,omitempty"`
}

// Worker crawls one site: one goroutine, one request at a time. It owns
// all of its state, so nothing is locked.
type Worker struct {
	state
	site     Site
	runStart time.Time
	budget   *Budget
	fetch    *Fetcher
	emit     func(Record)
	file     string // the state file
	turn     int    // requests made by this process
	polls    int
	tries    int // homepage addresses tried while none answers

	// The queue as of the last step, for stats read by another goroutine
	// while this one may wait on the budget for minutes.
	queued atomic.Int64
	oldest atomic.Int64 // the oldest queued article's discovery, unix ns; 0: none
}

func newWorker(s Site, runStart time.Time, f *Fetcher, emit func(Record), stateDir string) *Worker {
	w := &Worker{site: s, runStart: runStart, budget: newBudget(s.Domain, s.RPM, runStart.Add(setupFor)),
		fetch: f, emit: emit, file: filepath.Join(stateDir, s.Domain+".json")}
	if !w.load() {
		now := time.Now()
		w.state = state{
			Sources: []*Source{{URL: "https://" + s.Domain + "/", Kind: kindHome, Origin: "domain", Added: now}},
			Seen:    map[string]int64{},
			Disc:    discovery{Tried: map[string]bool{}, FromHome: true, RoundAt: now},
		}
	}
	w.budget.setMinGap(time.Duration(w.CrawlDelayS * float64(time.Second)))
	return w
}

// run spends the site's budget until ctx ends. The pacing is the budget's:
// every request waits on it inside Fetcher.Get.
func (w *Worker) run(ctx context.Context) {
	saved := time.Now()
	for ctx.Err() == nil {
		w.publish()
		w.step(ctx)
		if time.Since(saved) >= saveEvery {
			w.save()
			saved = time.Now()
		}
	}
	w.save()
}

// step makes one request:
//   - first, robots.txt: its Crawl-delay paces everything after it;
//   - while discovery has candidates, one request in three probes one;
//   - while new articles wait, every other request fetches one (newest
//     first): a poll sets the discovery time, a fetch only fills in the
//     details, so polls never stop;
//   - every other request polls the source pick chooses.
func (w *Worker) step(ctx context.Context) {
	now := time.Now()
	w.turn++
	switch {
	case !w.RobotsRead:
		w.firstRobots(ctx)
	case w.turn%3 == 0 && !w.Sources[0].LastOK.IsZero() && w.Disc.due(now, !w.budget.setup(now)):
		w.probe(ctx, w.Disc.next())
	case w.turn%2 == 0 && len(w.Queue) > 0:
		w.fetchArticle(ctx)
	default:
		w.poll(ctx, w.pick(now))
	}
}

// firstRobots reads the site's robots.txt before anything else.
func (w *Worker) firstRobots(ctx context.Context) {
	u := "https://" + w.site.Domain + "/robots.txt"
	resp, err := w.fetch.Get(ctx, w.budget, "discover", u)
	if ctx.Err() != nil {
		return
	}
	w.RobotsRead = true
	w.Disc.Tried[key(u)] = true
	if err == nil && resp.Status == 200 {
		w.readRobots(resp.Body, true)
		slog.Info("robots.txt read", "site", w.site.Domain, "crawl_delay_s", w.CrawlDelayS)
	}
}

// pick chooses the source to poll: every exploreOne-th poll the one polled
// longest ago, so a losing source is still checked and can win back;
// otherwise the one with the most first finds probably waiting.
func (w *Worker) pick(now time.Time) *Source {
	w.polls++
	explore := w.polls%exploreOne == 0
	best := w.Sources[0]
	for _, s := range w.Sources[1:] {
		if explore && s.LastPoll.Before(best.LastPoll) || !explore && s.gain(now) > best.gain(now) {
			best = s
		}
	}
	return best
}

func (w *Worker) poll(ctx context.Context, s *Source) {
	s.begin(time.Now())
	resp, err := w.fetch.Get(ctx, w.budget, s.Kind, s.URL)
	if ctx.Err() != nil {
		return
	}
	if err != nil || resp.Status != 200 {
		s.Errors++
		slog.Warn("poll failed", "site", w.site.Domain, "kind", s.Kind, "url", s.URL, "status", status(resp), "err", err)
		if s.Kind == kindHome && s.LastOK.IsZero() { // never answered: try the next address
			w.tries++
			c := homeCandidates(w.site.Domain)
			s.URL = c[w.tries%len(c)]
		}
		return
	}
	if resp.FinalURL != s.URL && onSite(resp.FinalURL, w.site.Domain) {
		s.URL = resp.FinalURL // poll the redirect target from now on: every hop costs a request
	}
	if s.Kind == kindHome {
		w.fromHomepage(resp)
	}
	w.ingest(s, w.extract(s.Kind, resp), time.Now())
}

// homeCandidates are the homepage addresses tried in turn until one
// answers (ce.cn: the bare host times out, https://www. redirects to http).
func homeCandidates(domain string) []string {
	return []string{"https://" + domain + "/", "https://www." + domain + "/", "http://www." + domain + "/", "http://" + domain + "/"}
}

// extract reads a source's article links: on the homepage the same-site
// links that look like articles, in a feed or sitemap every same-site item.
func (w *Worker) extract(kind string, resp *Response) []item {
	if kind != kindHome {
		_, items := parseXML(resp.FinalURL, resp.Body)
		return w.sameSite(items)
	}
	var out []item
	for _, l := range links(resp.FinalURL, resp.Body, resp.Header.Get("Content-Type")) {
		if onSite(l.url, w.site.Domain) && looksLikeArticle(l.url) {
			out = append(out, item{url: l.url, title: l.text})
		}
	}
	return out
}

func (w *Worker) sameSite(items []item) []item {
	var out []item
	for _, it := range items {
		if onSite(it.url, w.site.Domain) {
			out = append(out, it)
		}
	}
	return out
}

// ingest records what a good answer of s listed and queues the new
// articles: links no source has shown before. A source's first answer is
// its baseline: those links were there before we watched it, so they never
// count, unless the feed dates one after the run start. A link dated more
// than oldSlack before the start is an old article newly listed.
func (w *Worker) ingest(s *Source, items []item, now time.Time) (queued int) {
	baseline, prev := s.LastOK.IsZero(), s.LastOK
	for i := len(items) - 1; i >= 0; i-- { // the top of a page last: fetched first
		it := items[i]
		k := key(it.url)
		if _, ok := w.Seen[k]; ok {
			continue
		}
		w.Seen[k] = now.Unix()
		dated := !it.published.IsZero()
		datedNew := dated && !it.published.Before(w.runStart)
		old := dated && it.published.Before(w.runStart.Add(-oldSlack))
		if baseline && !datedNew || old {
			continue
		}
		s.Firsts++
		s.FirstsD++
		s.LastFirst = now
		w.Queue = append(w.Queue, pending{URL: clean(it.url), Source: s.URL, SourceKind: s.Kind, SourceTitle: it.title,
			FeedPub: it.published, FeedMod: it.modified, PrevOK: prev, Discovered: now})
		queued++
		slog.Info("new article", "site", w.site.Domain, "url", it.url, "source", s.Kind, "source_url", s.URL)
	}
	s.LastOK = now
	return queued
}

// fetchArticle fetches the newest queued article and emits its record.
func (w *Worker) fetchArticle(ctx context.Context) {
	p := w.Queue[len(w.Queue)-1]
	w.Queue = w.Queue[:len(w.Queue)-1]
	r := Record{Site: w.site.Domain, URL: p.URL, Source: p.Source, SourceKind: p.SourceKind, SourceTitle: p.SourceTitle,
		SourcePrevAt: p.PrevOK, DiscoveredAt: p.Discovered, DequeuedAt: time.Now()}
	resp, err := w.fetch.Get(ctx, w.budget, "article", p.URL)
	switch {
	case ctx.Err() != nil:
		w.Queue = append(w.Queue, p) // shutting down: the saved state keeps it
		return
	case err == nil && (resp.Status == 429 || resp.Status == 503) && !p.Retried:
		p.Retried = true
		w.Queue = append(w.Queue, p) // once more, after the cool-off
		return
	case err != nil:
		r.Error = err.Error()
	default:
		r.Status, r.FetchedAt, r.Hops, r.WaitMS, r.WireMS = resp.Status, resp.FetchedAt, resp.Hops, resp.WaitMS, resp.WireMS
		if resp.Status == 200 {
			r.Article = parseArticle(resp.Body, resp.Header.Get("Content-Type"), resp.FinalURL, p.FeedPub, p.FeedMod, resp.FetchedAt)
		}
	}
	r.ReportedAt = time.Now()
	r.classify(w.runStart)
	w.emit(r)
}
