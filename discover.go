package main

import (
	"context"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
)

// Discovery finds a site's sources from nothing but its domain: the feeds
// its homepage names, the sitemaps its robots.txt names (and the children of
// sitemap indexes), common feed paths, and the robots.txt of the other hosts
// it links articles on. Each candidate is probed once and kept as a source
// if it lists fresh same-site items. A new round every hour re-reads them,
// so tomorrow's sitemap is found too.

const (
	rediscoverEvery = time.Hour
	firstRoundCap   = 40 // probes in the first discovery round
	roundCap        = 8  // and in each later one
	maxSources      = 8  // feeds and sitemaps kept, besides the homepage
	evictAfter      = 6 * time.Hour
	freshFor        = 48 * time.Hour
	triedTTL        = 7 * 24 * time.Hour // a probed candidate may be tried again after this
)

var guessPaths = []string{"/rss", "/feed", "/sitemap.xml", "/news-sitemap.xml"}

// candidate is a URL that may become a source. It is probed once: a robots
// candidate as robots.txt (for its sitemaps), any other as a probe.
type candidate struct {
	URL    string `json:"url"`
	Kind   string `json:"kind"` // robots or probe
	Origin string `json:"origin"`
}

// discoveryDue reports whether a probe should go out, starting a new round
// every rediscoverEvery in steady state: it re-reads the homepage's feeds,
// the homepage host's robots.txt and the sitemap indexes.
func (s *site) discoveryDue(now time.Time) bool {
	if !now.Before(s.setupUntil) && now.Sub(s.RoundAt) >= rediscoverEvery {
		s.Round++
		s.RoundAt, s.Probes, s.FromHome, s.Cands = now, 0, true, nil
		delete(s.Robots, hostOf(s.Sources[0].URL))
		maps.DeleteFunc(s.Tried, func(_ string, at time.Time) bool { return now.Sub(at) > triedTTL })
		for _, u := range s.Indexes {
			delete(s.Tried, key(u))
			s.addCand(candidate{URL: u, Kind: kindProbe, Origin: "sitemap-index"})
		}
	}
	limit := roundCap
	if s.Round == 0 {
		limit = firstRoundCap
	}
	return len(s.Cands) > 0 && s.Probes < limit
}

// addCand queues a candidate not tried yet; news sitemaps and feeds the
// page declares go first.
func (s *site) addCand(c candidate) {
	k := key(c.URL)
	if _, tried := s.Tried[k]; tried || slices.ContainsFunc(s.Cands, func(q candidate) bool { return key(q.URL) == k }) ||
		slices.ContainsFunc(s.Sources, func(q *Source) bool { return key(q.URL) == k }) {
		return
	}
	if c.Origin == "page" || strings.Contains(strings.ToLower(c.URL), "news") {
		s.Cands = append([]candidate{c}, s.Cands...)
		return
	}
	s.Cands = append(s.Cands, c)
}

// fromHome queues what a homepage offers, once per round: the feeds it
// names, common feed paths, and the robots.txt of the 3 other hosts it
// links the most articles on (timesofindia.indiatimes.com).
func (s *site) fromHome(p Parsed) {
	if !s.FromHome {
		return
	}
	s.FromHome = false
	for _, f := range p.Feeds {
		s.addCand(candidate{URL: f, Kind: kindProbe, Origin: "page"})
	}
	base, err := url.Parse(p.URL)
	if err != nil {
		return
	}
	for _, g := range guessPaths {
		s.addCand(candidate{URL: base.Scheme + "://" + base.Host + g, Kind: kindProbe, Origin: "guess"})
	}
	n := map[string]int{}
	for _, it := range p.Items {
		if u, err := url.Parse(it.URL); err == nil && !strings.EqualFold(u.Host, base.Host) {
			n[strings.ToLower(u.Host)]++
		}
	}
	hosts := make([]string, 0, len(n))
	for h := range n {
		hosts = append(hosts, h)
	}
	sort.Slice(hosts, func(i, j int) bool {
		return n[hosts[i]] > n[hosts[j]] || n[hosts[i]] == n[hosts[j]] && hosts[i] < hosts[j]
	})
	for _, h := range hosts[:min(3, len(hosts))] {
		s.addCand(candidate{URL: "https://" + h + "/robots.txt", Kind: kindRobots, Origin: "subdomain"})
	}
}

// probed reads a candidate's answer: an index offers child sitemaps, a feed
// or sitemap may become a source, a page may list feeds.
func (s *site) probed(ctx context.Context, p Parsed, now time.Time) {
	if p.Status != 200 {
		slog.InfoContext(ctx, "candidate failed", "site", s.Domain, "url", p.URL, "status", p.Status, "err", p.Error)
		return
	}
	switch p.Doc {
	case "index":
		if !slices.Contains(s.Indexes, p.Of) {
			s.Indexes = append(s.Indexes, p.Of)
		}
		for _, u := range pickChildren(p.Items, now) {
			s.addCand(candidate{URL: u, Kind: kindProbe, Origin: "sitemap-index"})
		}
	case kindFeed, kindSitemap:
		s.accept(ctx, p, now)
	default:
		for _, f := range p.Feeds {
			s.addCand(candidate{URL: f, Kind: kindProbe, Origin: "feed-directory"})
		}
	}
}

// accept keeps a feed or sitemap that lists same-site items, at least one
// recent if any is dated (many sites still link feeds that stopped years
// ago), and reads it as the new source's baseline.
func (s *site) accept(ctx context.Context, p Parsed, now time.Time) {
	reject := func(why string) {
		slog.InfoContext(ctx, "candidate rejected", "site", s.Domain, "doc", p.Doc, "url", p.URL, "reason", why, "items", len(p.Items))
	}
	if s.source(p.URL) != nil {
		return
	}
	fresh, dated := 0, 0
	for _, it := range p.Items {
		if t := later(it.Published, it.Modified); !t.IsZero() {
			dated++
			if now.Sub(t) < freshFor {
				fresh++
			}
		}
	}
	switch {
	case len(p.Items) == 0:
		reject("no same-site items")
	case dated > 0 && fresh == 0:
		reject("stale")
	case dated == 0 && len(p.Items) > 2000:
		reject("undated archive")
	case !s.makeRoom(now):
		delete(s.Tried, key(p.Of)) // a later round may find a free slot
		reject("source slots full")
	default:
		src := &Source{URL: p.URL, Kind: p.Doc, Origin: strings.TrimPrefix(p.Reason, "probe:"), Added: now}
		src.begin(now)
		s.Sources = append(s.Sources, src)
		n := s.ingest(ctx, src, p.Items, now)
		slog.InfoContext(ctx, "source found", "site", s.Domain, "kind", src.Kind, "url", src.URL, "origin", src.Origin, "items", len(p.Items), "new", n)
	}
}

// makeRoom reports whether a new source fits. When the slots are full it
// drops the source that has gone longest without a first find, if that is
// longer than evictAfter.
func (s *site) makeRoom(now time.Time) bool {
	if len(s.Sources)-1 < maxSources {
		return true
	}
	lastFirst := func(c *Source) time.Time { return later(c.Added, c.LastFirst) }
	weakest := slices.MinFunc(s.Sources[1:], func(a, b *Source) int { return lastFirst(a).Compare(lastFirst(b)) })
	if now.Sub(lastFirst(weakest)) < evictAfter {
		return false
	}
	s.Sources = slices.DeleteFunc(s.Sources, func(c *Source) bool { return c == weakest })
	delete(s.Tried, key(weakest.URL))
	slog.Info("source dropped", "site", s.Domain, "kind", weakest.Kind, "url", weakest.URL, "reason", "no first find for "+now.Sub(lastFirst(weakest)).Round(time.Minute).String())
	return true
}

// pickChildren chooses up to 3 child sitemaps of an index: news ones first,
// then the most recently modified; never image or video ones.
func pickChildren(items []Item, now time.Time) []string {
	score := func(it Item) int {
		sc := 0
		if strings.Contains(strings.ToLower(it.URL), "news") {
			sc += 2
		}
		if !it.Modified.IsZero() && now.Sub(it.Modified) < freshFor {
			sc++
		}
		return sc
	}
	cs := slices.DeleteFunc(slices.Clone(items), func(it Item) bool {
		l := strings.ToLower(it.URL)
		return strings.Contains(l, "image") || strings.Contains(l, "video")
	})
	sort.SliceStable(cs, func(i, j int) bool {
		if a, b := score(cs[i]), score(cs[j]); a != b {
			return a > b
		}
		return cs[i].Modified.After(cs[j].Modified)
	})
	var out []string
	for _, c := range cs[:min(3, len(cs))] {
		out = append(out, c.URL)
	}
	return out
}
