package main

import (
	"cmp"
	"context"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/temoto/robotstxt"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"
)

// The scheduler owns each site's budget and decides what every granted
// request is for. One goroutine per site waits only on its budget: at each
// grant it picks a task, publishes it and goes back to waiting. What the
// answers held comes back as Parsed messages (apply).

// Site is one line of the site list.
type Site struct {
	Domain string // covers all of its subdomains
	Home   string // the homepage's host; "": the domain
	RPM    int    // steady-state requests per minute
}

const (
	kindRobots  = "robots"
	kindHome    = "home"
	kindFeed    = "feed"
	kindSitemap = "sitemap"
	kindArticle = "article"

	maxHops    = 5  // redirects followed at most
	maxSources = 10 // per site, the homepage included
	queueCap   = 500
)

// runScheduler runs every site's loop and applies what parsers found.
func runScheduler(ctx context.Context, b *bus, sites []Site) error {
	g, ctx := errgroup.WithContext(ctx)
	bySite := map[string]*site{}
	send := func(ctx context.Context, t Task) error { return b.publish(ctx, "task", t.Site, t) }
	for _, d := range sites {
		s := newSite(d, send)
		bySite[d.Domain] = s
		g.Go(func() error { s.run(ctx); return nil })
	}
	g.Go(func() error {
		return consume(ctx, b, streamParsed, "schedule", 64, func(ctx context.Context, domain string, p Parsed) error {
			if s := bySite[domain]; s != nil {
				s.apply(ctx, p)
			}
			return nil
		})
	})
	return g.Wait()
}

// source is a page polled for article links: the homepage, a feed or a
// sitemap.
type source struct {
	URL, Kind string
	polled    time.Time
	read      bool // answered once: what it listed then is the baseline, not new
}

// site is one site's scheduler.
type site struct {
	Site
	send func(context.Context, Task) error
	budget

	mu      sync.Mutex
	sources []*source                        // [0] is the homepage
	queue   []Task                           // new articles to fetch, newest last
	seen    map[string]bool                  // link keys
	robots  map[string]*robotstxt.RobotsData // by host; nil: asked, no answer yet
	moved   map[string]Task                  // by host: where its robots.txt moved, to ask next
	turn    int
	queued  atomic.Int64 // for the gauge
}

func newSite(d Site, send func(context.Context, Task) error) *site {
	s := &site{Site: d, send: send, budget: budget{rpm: d.RPM, setupUntil: time.Now().Add(setupFor)},
		sources: []*source{{URL: "https://" + cmp.Or(d.Home, d.Domain) + "/", Kind: kindHome}},
		seen:    map[string]bool{}, robots: map[string]*robotstxt.RobotsData{}, moved: map[string]Task{}}
	trackQueue("articles", d.Domain, func(context.Context) (int64, int64, time.Time) { return s.queued.Load(), 0, time.Time{} })
	return s
}

// run spends the site's budget until ctx ends. Each grant starts a trace
// that follows its request through fetch, parse and ingest.
func (s *site) run(ctx context.Context) {
	for ctx.Err() == nil {
		tctx, root := tracer.Start(ctx, "crawl.request", trace.WithNewRoot(), trace.WithAttributes(attrSite(s.Domain)))
		from := time.Now()
		granted, err := s.wait(tctx)
		if err != nil {
			root.End()
			return
		}
		recordStage(tctx, stBudgetWait, from, granted, okOutcome, attrSite(s.Domain))
		dctx, st := startStage(tctx, stDecide, attrSite(s.Domain))
		s.mu.Lock()
		t, ok := s.next(granted)
		s.mu.Unlock()
		if !ok {
			st.end(skipped)
			root.End()
			continue
		}
		t.Granted = granted
		root.SetAttributes(attrKind(t.Kind), attribute.String("url.full", t.URL))
		outcome := okOutcome
		if err := s.send(dctx, t); err != nil {
			outcome = errOutcome
			slog.ErrorContext(dctx, "publish task", "site", s.Domain, "url", t.URL, "err", err)
		}
		st.end(outcome, attrKind(t.Kind))
		root.End()
	}
}

// next decides what the granted request is for:
//  1. a host's robots.txt, before anything else goes to it;
//  2. every 2nd grant, the newest queued article;
//  3. otherwise the source polled longest ago.
//
// false: robots.txt allows nothing yet, and the grant goes unused.
func (s *site) next(now time.Time) (Task, bool) {
	s.turn++
	if s.turn%2 == 0 && len(s.queue) > 0 {
		t := s.queue[len(s.queue)-1]
		s.queue = s.queue[:len(s.queue)-1]
		return s.allowed(t)
	}
	src := slices.MinFunc(s.sources, func(a, b *source) int { return a.polled.Compare(b.polled) })
	t, ok := s.allowed(Task{Site: s.Domain, Kind: src.Kind, URL: src.URL})
	if ok && t.Kind != kindRobots {
		src.polled = now
	}
	return t, ok
}

// allowed passes t if its host's robots.txt allows it. Until the host's
// robots.txt has answered, it is asked instead, and an article waits in
// the queue.
func (s *site) allowed(t Task) (Task, bool) {
	u, err := url.Parse(t.URL)
	if err != nil {
		return Task{}, false
	}
	host := strings.ToLower(u.Host)
	r, asked := s.robots[host]
	if r == nil {
		if t.Kind == kindArticle {
			s.queue = append(s.queue, t)
		}
		if next, ok := s.moved[host]; ok {
			delete(s.moved, host)
			return next, true
		}
		if asked {
			return Task{}, false
		}
		s.robots[host] = nil
		return Task{Site: s.Domain, Kind: kindRobots, URL: u.Scheme + "://" + host + "/robots.txt"}, true
	}
	if !r.TestAgent(u.RequestURI(), agentName) {
		slog.Warn("disallowed by robots.txt", "site", s.Domain, "kind", t.Kind, "url", t.URL)
		return Task{}, false
	}
	return t, true
}

// apply learns from what one response held.
func (s *site) apply(ctx context.Context, p Parsed) {
	_, st := startStage(ctx, stIngest, attrSite(s.Domain), attrKind(p.Kind))
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case p.Kind == kindRobots:
		s.robotsRead(p)
	case p.Location != "" && p.Kind == kindArticle && p.Hop+1 < maxHops: // moved: fetch it there
		t := p.Task
		t.URL, t.Hop = p.Location, p.Hop+1
		s.queue = append(s.queue, t)
	case p.Location != "": // a moved source: poll its new address from now on
		if src := s.source(p.URL); src != nil {
			src.URL = p.Location
		}
	case p.Kind != kindArticle && p.Status == 200:
		s.polled(ctx, p)
	}
	s.queued.Store(int64(len(s.queue)))
	st.end(okOutcome)
}

// robotsRead keeps a host's robots.txt (none usable: everything allowed).
// A moved one is asked again at its new address, up to maxHops, and its
// rules are the first host's. The sitemaps the homepage host's names
// become sources.
func (s *site) robotsRead(p Parsed) {
	host := cmp.Or(p.For, hostOf(p.URL))
	if p.Location != "" && p.Hop+1 < maxHops {
		s.moved[host] = Task{Site: s.Domain, Kind: kindRobots, URL: p.Location, Hop: p.Hop + 1, For: host}
		slog.Info("robots.txt moved", "site", s.Domain, "host", host, "url", p.Location)
		return
	}
	status := p.Status
	if status/100 != 2 {
		status = 404
	}
	r, err := robotstxt.FromStatusAndBytes(status, p.Robots)
	if err != nil {
		r, _ = robotstxt.FromStatusAndBytes(404, nil)
	}
	s.robots[host] = r
	if host == hostOf(s.sources[0].URL) {
		for _, m := range r.Sitemaps {
			s.addSource(m, kindSitemap)
		}
	}
}

// polled reads a source's answer: the feeds it names and an index's child
// sitemaps become sources, and links not seen before are queued. A
// source's first answer is its baseline: those links were there before we
// watched it.
func (s *site) polled(ctx context.Context, p Parsed) {
	src := s.source(p.URL)
	if src == nil {
		return
	}
	for _, f := range p.Feeds {
		s.addSource(f, kindFeed)
	}
	if p.Doc == "index" {
		for _, it := range p.Items {
			s.addSource(it.URL, kindSitemap)
		}
		return
	}
	baseline := !src.read
	src.read = true
	for _, it := range p.Items {
		k := key(it.URL)
		if s.seen[k] {
			continue
		}
		s.seen[k] = true
		if baseline {
			continue
		}
		s.queue = append(s.queue, Task{Site: s.Domain, Kind: kindArticle, URL: it.URL,
			Article: &Found{Source: src.URL, SourceKind: src.Kind, Published: it.Published, Discovered: time.Now()}})
		slog.InfoContext(ctx, "found", "site", s.Domain, "url", it.URL, "source", src.URL, "published", it.Published)
	}
	if n := len(s.queue) - queueCap; n > 0 {
		s.queue = s.queue[n:] // the oldest give way
	}
}

func (s *site) source(u string) *source {
	for _, c := range s.sources {
		if c.URL == u {
			return c
		}
	}
	return nil
}

func (s *site) addSource(u, kind string) {
	if len(s.sources) >= maxSources || !onSite(u, s.Domain) || s.source(u) != nil {
		return
	}
	s.sources = append(s.sources, &source{URL: u, Kind: kind})
	slog.Info("source added", "site", s.Domain, "kind", kind, "url", u)
}
