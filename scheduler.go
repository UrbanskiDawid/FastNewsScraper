package main

import (
	"context"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"
)

// The scheduler owns each site's budget and decides what every granted
// request is for. One goroutine per site waits only on its budget: at each
// grant it picks an action, publishes it as a task and goes straight back
// to waiting. Fetches happen elsewhere, many at once, so a slow answer never
// delays the site's next request. What the answers held comes back as
// Parsed messages (apply) and updates what the site has learned.

// Site is one line of the site list.
type Site struct {
	Domain string // covers all of its subdomains
	RPM    int    // steady-state requests per minute
}

const (
	kindRobots  = "robots"
	kindHome    = "home"
	kindFeed    = "feed"
	kindSitemap = "sitemap"
	kindProbe   = "probe" // a discovery candidate
	kindArticle = "article"

	setupFor   = 10 * time.Minute // the setup phase: 1 request/s per site
	maxHops    = 5
	rateTau    = time.Hour     // memory of a source's rate of first finds
	exploreOne = 10            // every 10th poll explores
	oldSlack   = time.Hour     // an item dated this long before the run start is old
	queueTTL   = 2 * time.Hour // an article waiting this long to be fetched is dropped
	queueCap   = 500
	saveEvery  = 30 * time.Second
	sentTTL    = 2 * time.Minute // a task not answered by then is taken as lost
)

// shard is a scheduler's share of the sites: those whose domain hashes to
// i mod n. A site's budget must live in exactly one place, so each shard
// runs under a lease on the bus: a second scheduler of the same shard waits.
type shard struct{ i, n int }

func (h shard) has(domain string) bool {
	f := fnv.New32a()
	f.Write([]byte(domain))
	return int(f.Sum32()%uint32(h.n)) == h.i
}

func (h shard) String() string {
	if h.n == 1 {
		return ""
	}
	return fmt.Sprintf("-%d-of-%d", h.i, h.n)
}

// runScheduler runs the loop of every site of its shard and applies what
// parsers found for them, while it holds the shard's lease.
func runScheduler(ctx context.Context, b *bus, st *store, sites []Site, runStart time.Time, resumed bool, sh shard) error {
	var mine, subjects []string
	for _, d := range sites {
		if sh.has(d.Domain) {
			mine, subjects = append(mine, d.Domain), append(subjects, "parsed."+d.Domain)
		}
	}
	if sh.n == 1 {
		subjects = nil // every site: no filter, the consumer of an unsharded run
	}
	return b.lease(ctx, "scheduler"+sh.String(), func(ctx context.Context, waited bool) error {
		slog.Info("scheduling", "shard", sh.String(), "sites", mine)
		if err := b.dropStale(ctx, streamParsed, "schedule", sh); err != nil {
			return err
		}
		g, ctx := errgroup.WithContext(ctx)
		bySite := map[string]*site{}
		send := func(ctx context.Context, t Task) error { return b.publish(ctx, "task", t.Site, t) }
		for _, d := range sites {
			if !sh.has(d.Domain) {
				continue
			}
			s := newSite(d, runStart, st, send)
			if resumed || waited { // the last holder may have spent the last minute's budget
				s.notBefore = time.Now().Add(time.Minute)
			}
			bySite[d.Domain] = s
			g.Go(func() error { s.run(ctx); return nil })
		}
		g.Go(func() error {
			return consumeOnly(ctx, b, streamParsed, "schedule"+sh.String(), subjects, 64, func(ctx context.Context, domain string, p Parsed) error {
				if s := bySite[domain]; s != nil {
					s.apply(ctx, p)
				}
				return nil
			})
		})
		return g.Wait()
	})
}

// Source is a page polled for new article links (the homepage, a feed or a
// sitemap) and what has been learned about it.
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

// siteState is everything a site has learned; Pebble keeps it.
type siteState struct {
	Sources  []*Source              `json:"sources"` // [0] is the homepage
	Queue    []Task                 `json:"queue"`   // new articles to fetch, newest last
	Hops     []Task                 `json:"hops"`    // redirect hops and retries: they go first
	Cands    []candidate            `json:"cands"`
	Tried    map[string]time.Time   `json:"tried_at"` // candidate keys probed, forgotten after triedTTL
	Indexes  []string               `json:"indexes"`
	Robots   map[string]*robotsFile `json:"robots"` // by host
	MinGapS  float64                `json:"min_gap_s"`
	Round    int                    `json:"round"`
	RoundAt  time.Time              `json:"round_at"`
	Probes   int                    `json:"probes"` // this round
	FromHome bool                   `json:"from_home"`
	Turn     int                    `json:"turn"`
	Polls    int                    `json:"polls"`
	Tries    int                    `json:"tries"` // homepage addresses tried while none answered
}

// site is one site's scheduler.
type site struct {
	Site
	runStart time.Time
	store    *store
	send     func(context.Context, Task) error

	mu sync.Mutex
	siteState
	budget
	sent []time.Time // tasks out and not answered yet, oldest first

	queued, oldest, recent, inFlight, inFlightCap atomic.Int64 // for the gauges
}

func newSite(d Site, runStart time.Time, st *store, send func(context.Context, Task) error) *site {
	s := &site{Site: d, runStart: runStart, store: st, send: send,
		budget: budget{rpm: d.RPM, setupUntil: runStart.Add(setupFor)}}
	if ok, err := st.load(d.Domain, &s.siteState); !ok || err != nil {
		if err != nil {
			slog.Error("state unreadable, starting the site over", "site", d.Domain, "err", err)
		}
		now := time.Now()
		s.siteState = siteState{Sources: []*Source{{URL: "https://" + d.Domain + "/", Kind: kindHome, Origin: "domain", Added: now}},
			FromHome: true, RoundAt: now}
	}
	if s.Tried == nil {
		s.Tried = map[string]time.Time{}
	}
	if s.Robots == nil {
		s.Robots = map[string]*robotsFile{}
	}
	s.minGap = time.Duration(s.MinGapS * float64(time.Second))
	trackQueue("articles", d.Domain, func(context.Context) (int64, int64, time.Time) {
		if o := s.oldest.Load(); o != 0 {
			return s.queued.Load(), 0, time.Unix(0, o)
		}
		return s.queued.Load(), 0, time.Time{}
	})
	trackResource("site.inflight", d.Domain, func() (int64, int64) { return s.inFlight.Load(), s.inFlightCap.Load() })
	trackResource("budget", d.Domain, func() (int64, int64) {
		if time.Now().Before(s.setupUntil) {
			return s.recent.Load(), 60
		}
		return s.recent.Load(), int64(s.rpm)
	})
	return s
}

// run spends the site's budget until ctx ends. Each grant starts a trace
// that follows its request through fetch, parse and ingest.
func (s *site) run(ctx context.Context) {
	saved := time.Now()
	for ctx.Err() == nil {
		tctx, root := tracer.Start(ctx, "crawl.request", trace.WithNewRoot(), trace.WithAttributes(attrSite(s.Domain)))
		from := time.Now()
		granted, err := s.wait(tctx)
		if err != nil {
			root.End()
			break
		}
		recordStage(tctx, stBudgetWait, from, granted, okOutcome, attrSite(s.Domain))
		dctx, st := startStage(tctx, stDecide, attrSite(s.Domain))
		s.mu.Lock()
		t, ok := s.next(granted)
		s.publishStats(granted)
		s.mu.Unlock()
		if !ok { // nothing robots.txt allows yet: the grant goes unused
			st.end(skipped)
			root.End()
			continue
		}
		t.Granted = granted
		root.SetAttributes(attrKind(t.Kind), attribute.String("url.full", t.URL), attribute.String("reason", t.Reason))
		if t.Article != nil && t.Article.Poll != "" { // the article's trace links to the poll that found it
			root.AddLink(trace.LinkFromContext(otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier{"traceparent": t.Article.Poll})))
		}
		outcome := okOutcome
		if err := s.send(dctx, t); err != nil {
			outcome = errOutcome
			slog.ErrorContext(dctx, "publish task", "site", s.Domain, "url", t.URL, "err", err)
		} else {
			s.mu.Lock()
			s.sent = append(s.sent, granted)
			s.mu.Unlock()
		}
		st.end(outcome, attrKind(t.Kind))
		root.End()
		if time.Since(saved) >= saveEvery {
			s.save()
			saved = time.Now()
		}
	}
	s.save()
}

// wait blocks until the budget allows a request and the site is not busy,
// and grants it.
func (s *site) wait(ctx context.Context) (time.Time, error) {
	for {
		s.mu.Lock()
		now := time.Now()
		at := s.earliest(now)
		if s.busy(now) {
			at = later(at, now.Add(maxGrantAge))
		}
		if !at.After(now) {
			s.take(now)
			s.mu.Unlock()
			return now, nil
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return time.Time{}, ctx.Err()
		case <-time.After(at.Sub(now)):
		}
	}
}

// busy reports whether the site has as many tasks out as it may: twice
// what its budget grants in a fetch's timeout. Past that, a slow site or a
// full fetcher pool would only burn grants, and take slots from the other
// sites. Called with mu held.
func (s *site) busy(now time.Time) bool {
	for len(s.sent) > 0 && now.Sub(s.sent[0]) > sentTTL {
		s.sent = s.sent[1:]
	}
	perS := float64(s.rpm) / 60
	if now.Before(s.setupUntil) {
		perS = 1
	}
	limit := max(4, int(2*perS*fetchTimeout.Seconds()))
	s.inFlight.Store(int64(len(s.sent)))
	s.inFlightCap.Store(int64(limit))
	return len(s.sent) >= limit
}

// next decides what the granted request is for, first match wins:
//  1. the homepage host's robots.txt, before anything else;
//  2. a redirect hop or a retry;
//  3. one request in three, while discovery has candidates: a probe;
//  4. one request in two, while articles wait: the newest article;
//  5. a poll of the source with the most first finds probably waiting.
//
// Every choice passes its host's robots.txt first (gate); false: none did,
// and the grant goes unused.
func (s *site) next(now time.Time) (Task, bool) {
	s.Turn++
	home := s.Sources[0]
	if t, ok := s.robotsDue(home.URL, now); ok {
		return t, true
	}
	if len(s.Hops) > 0 {
		t := s.Hops[0]
		s.Hops = s.Hops[1:]
		if t, ok := s.gate(t, now); ok {
			return t, true
		}
	}
	if s.Turn%3 == 0 && !home.LastOK.IsZero() && s.discoveryDue(now) {
		c := s.Cands[0]
		s.Cands, s.Probes, s.Tried[key(c.URL)] = s.Cands[1:], s.Probes+1, now
		if t, ok := s.gate(Task{Site: s.Domain, Kind: c.Kind, URL: c.URL, Of: c.URL, Reason: "probe:" + c.Origin}, now); ok {
			return t, true
		}
	}
	if s.Turn%2 == 0 {
		if t, ok := s.popArticle(now); ok {
			if t, ok := s.gate(t, now); ok {
				return t, true
			}
		}
	}
	src := s.pick(now)
	t, ok := s.gate(Task{Site: s.Domain, Kind: src.Kind, URL: src.URL, Of: src.URL, Reason: "poll"}, now)
	if ok && t.URL == src.URL { // not its host's robots.txt instead
		src.begin(now)
	}
	return t, ok
}

// putBack keeps a task that has to wait: an article or hop goes first next
// time, a candidate back to discovery. A poll just happens later.
func (s *site) putBack(t Task) {
	switch {
	case t.Kind == kindArticle || t.Hop > 0:
		s.Hops = append([]Task{t}, s.Hops...)
	case t.Kind == kindProbe || t.Kind == kindRobots:
		delete(s.Tried, key(t.URL))
		s.Cands = append([]candidate{{URL: t.URL, Kind: t.Kind, Origin: strings.TrimPrefix(t.Reason, "probe:")}}, s.Cands...)
	}
}

// popArticle takes the newest queued article; those waiting longer than
// queueTTL are dropped on the way.
func (s *site) popArticle(now time.Time) (Task, bool) {
	for len(s.Queue) > 0 {
		t := s.Queue[len(s.Queue)-1]
		s.Queue = s.Queue[:len(s.Queue)-1]
		if now.Sub(t.Article.Discovered) <= queueTTL {
			t.Reason = "article"
			return t, true
		}
		slog.Warn("article waited too long, dropped", "site", s.Domain, "url", t.URL, "waited", now.Sub(t.Article.Discovered).Round(time.Second).String())
	}
	return Task{}, false
}

// pick chooses the source to poll: every exploreOne-th poll the one polled
// longest ago, so a losing source can win back; otherwise the one with the
// most first finds probably waiting.
func (s *site) pick(now time.Time) *Source {
	s.Polls++
	explore := s.Polls%exploreOne == 0
	best := s.Sources[0]
	for _, c := range s.Sources[1:] {
		if explore && c.LastPoll.Before(best.LastPoll) || !explore && c.gain(now) > best.gain(now) {
			best = c
		}
	}
	return best
}

// apply learns from what one response held.
func (s *site) apply(ctx context.Context, p Parsed) {
	_, st := startStage(ctx, stIngest, attrSite(s.Domain), attrKind(p.Kind))
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if len(s.sent) > 0 { // one task answered; which one doesn't matter for the count
		s.sent = s.sent[1:]
	}
	switch {
	case p.Status == 429 || p.Status == 503:
		d := s.pushBack(now, time.Duration(p.RetryAfterS*float64(time.Second)))
		slog.WarnContext(ctx, "site pushed back, cooling off", "site", s.Domain, "status", p.Status, "url", p.URL, "for", d.String())
	case p.Status >= 200 && p.Status < 400: // the site answers normally again
		s.strikes = 0
	}
	switch {
	case p.Error == errExpired && p.Kind == kindRobots:
		delete(s.Robots, hostOf(p.Of)) // ask again at the next grant
	case p.Error == errExpired:
		s.putBack(p.Task)
	case p.Location != "":
		if p.Hop+1 < maxHops {
			s.Hops = append(s.Hops, Task{Site: s.Domain, Kind: p.Kind, URL: p.Location, Of: p.Of, Hop: p.Hop + 1, Reason: "redirect", Article: p.Article})
		} else {
			slog.WarnContext(ctx, "too many redirects", "site", s.Domain, "of", p.Of)
		}
	case p.Kind == kindRobots:
		s.robotsRead(p, now)
	case p.Kind == kindArticle:
		if !attemptDone(p) { // the first 429/503: once more, after the cool-off
			t := p.Task
			t.Article.Retried = true
			s.Hops = append(s.Hops, t)
		}
	case p.Kind == kindProbe:
		s.probed(ctx, p, now)
	default:
		s.polled(ctx, p, now)
	}
	s.publishStats(now)
	st.end(okOutcome)
}

// polled ingests a source's answer.
func (s *site) polled(ctx context.Context, p Parsed, now time.Time) {
	src := s.source(p.Of)
	if src == nil {
		return // dropped meanwhile
	}
	if p.Status != 200 {
		src.Errors++
		slog.WarnContext(ctx, "poll failed", "site", s.Domain, "kind", src.Kind, "url", p.URL, "status", p.Status, "err", p.Error)
		if src.Kind == kindHome && src.LastOK.IsZero() { // never answered: try the next address
			s.Tries++
			c := homeCandidates(s.Domain)
			src.URL = c[s.Tries%len(c)]
		}
		return
	}
	if p.URL != src.URL && onSite(p.URL, s.Domain) {
		src.URL = p.URL // poll the redirect target from now on: every hop costs a request
	}
	if src.Kind == kindHome {
		s.fromHome(p)
	}
	s.ingest(ctx, src, p.Items, now)
}

// homeCandidates are the homepage addresses tried in turn until one
// answers (ce.cn: the bare host times out, https://www. redirects to http).
func homeCandidates(domain string) []string {
	return []string{"https://" + domain + "/", "https://www." + domain + "/", "http://www." + domain + "/", "http://" + domain + "/"}
}

func (s *site) source(u string) *Source {
	for _, c := range s.Sources {
		if c.URL == u {
			return c
		}
	}
	return nil
}

// ingest records what a good answer of src listed and queues the new
// articles: links no source has shown before. A source's first answer is
// its baseline: those links were there before we watched it, so they never
// count, unless the source dates one after the run start. A link dated more
// than oldSlack before the start is an old article newly listed. The seen
// marks and, when it queued any, the site's state are stored as one write.
func (s *site) ingest(ctx context.Context, src *Source, items []Item, now time.Time) (queued int) {
	baseline, prev := src.LastOK.IsZero(), src.LastOK
	poll := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, poll)
	b := s.store.batch()
	defer b.Close()
	for i := len(items) - 1; i >= 0; i-- { // the top of a page last: fetched first
		it := items[i]
		first, err := s.store.firstSeen(b, s.Domain, key(it.URL), now)
		if err != nil {
			slog.ErrorContext(ctx, "store", "site", s.Domain, "err", err)
			return queued
		}
		dated := !it.Published.IsZero()
		datedNew := dated && !it.Published.Before(s.runStart)
		old := dated && it.Published.Before(s.runStart.Add(-oldSlack))
		if !first || baseline && !datedNew || old {
			continue
		}
		src.Firsts++
		src.FirstsD++
		src.LastFirst = now
		s.Queue = append(s.Queue, Task{Site: s.Domain, Kind: kindArticle, URL: clean(it.URL), Of: src.URL, Article: &Found{
			Source: src.URL, SourceKind: src.Kind, SourceTitle: it.Title, FeedPub: it.Published, FeedMod: it.Modified,
			PrevOK: prev, Discovered: now, RunStart: s.runStart, Poll: poll["traceparent"]}})
		if len(s.Queue) > queueCap {
			s.Queue = s.Queue[1:] // the oldest gives way
		}
		queued++
		slog.InfoContext(ctx, "found", "site", s.Domain, "url", it.URL, "source_kind", src.Kind, "source", src.URL,
			"published", it.Published, "title", it.Title)
	}
	src.LastOK = now
	var state any
	if queued > 0 {
		state = &s.siteState
	}
	if err := s.store.commit(b, s.Domain, state); err != nil {
		slog.ErrorContext(ctx, "store", "site", s.Domain, "err", err)
	}
	return queued
}

// publishStats refreshes what the gauges read. Called with mu held.
func (s *site) publishStats(now time.Time) {
	var oldest int64
	for _, t := range s.Queue {
		if d := t.Article.Discovered.UnixNano(); oldest == 0 || d < oldest {
			oldest = d
		}
	}
	s.queued.Store(int64(len(s.Queue)))
	s.oldest.Store(oldest)
	n := 0
	for _, g := range s.grants {
		if now.Sub(g) < time.Minute {
			n++
		}
	}
	s.recent.Store(int64(n))
}

func (s *site) save() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.store.save(s.Domain, &s.siteState); err != nil {
		slog.Error("save state", "site", s.Domain, "err", err)
	}
}
