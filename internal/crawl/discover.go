package crawl

import (
	"context"
	"log/slog"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"exa-crawler/internal/fetch"
	"exa-crawler/internal/page"
)

// Discovery finds a site's sources by itself, from nothing but its domain:
// the homepage's <head> feeds and feed links, robots.txt and the sitemaps it
// names, common feed and sitemap paths, and the homepage's section links.
// Each candidate is fetched once (request kind "discover") and kept as a
// source if it lists articles. It runs on the site's own budget, one
// request in three while candidates wait, and again every rediscoverEvery
// with a small cap, so a source the site adds later (a new day's sitemap)
// is found too.

// Candidate kinds: what a URL is expected to be.
const (
	candRobots  = "robots"
	candFeed    = "feed"    // a feed, or a page listing feeds
	candSitemap = "sitemap" // a sitemap or sitemap index
	candGuess   = "guess"   // a common path: feed or sitemap, if anything
	candSection = "section"
)

// Discovery limits.
const (
	rediscoverEvery = 30 * time.Minute
	setupProbes     = 40 // probes in the first round
	roundProbes     = 8  // probes in each later round
	maxXMLSources   = 8  // feeds and sitemaps kept
	maxSections     = 4  // section pages kept
	sectionTries    = 8  // section links probed
	maxChildren     = 3  // sitemaps taken from one index
	freshFor        = 48 * time.Hour
)

// guessPaths are common feed and sitemap paths, tried when nothing better
// is known.
var guessPaths = []string{"/rss", "/feed", "/rss.xml", "/feed.xml", "/sitemap.xml", "/news-sitemap.xml", "/sitemap_news.xml"}

type candidate struct {
	url, kind, origin string
	prio              int // lower goes first
}

type discovery struct {
	queue    []candidate
	tried    map[string]bool // URL keys probed this round or kept as sources
	indexes  []string        // sitemap indexes: re-read each round for new children
	robots   string
	sections int // section candidates probed
	probes   int // probes this round
	total    int // probes since the start
	round    int
	started  time.Time // start of the current round
	fromHome bool      // take candidates from the next good homepage poll
}

func newDiscovery() *discovery {
	return &discovery{tried: map[string]bool{}, fromHome: true}
}

func (d *discovery) add(c candidate) {
	k := page.Key(c.url)
	if d.tried[k] || slices.ContainsFunc(d.queue, func(q candidate) bool { return page.Key(q.url) == k }) {
		return
	}
	d.queue = append(d.queue, c)
}

// fromHomepage queues the candidates a good homepage response offers, once
// per round.
func (w *Worker) fromHomepage(resp *fetch.Response) {
	d := w.disc
	if d == nil || !d.fromHome {
		return
	}
	d.fromHome = false
	ct := resp.Header.Get("Content-Type")
	head, anchors := page.FeedLinks(resp.FinalURL, resp.Body, ct)
	for _, u := range head {
		d.add(candidate{url: u, kind: candFeed, origin: "link-alternate", prio: 0})
	}
	for _, u := range anchors {
		if w.onSite(u) {
			d.add(candidate{url: u, kind: candFeed, origin: "homepage-link", prio: 2})
		}
	}
	base, err := url.Parse(resp.FinalURL)
	if err != nil {
		return
	}
	root := base.Scheme + "://" + base.Host
	d.robots = root + "/robots.txt"
	d.add(candidate{url: d.robots, kind: candRobots, origin: "robots", prio: 1})
	for _, u := range d.indexes {
		d.tried[page.Key(u)] = false
		d.add(candidate{url: u, kind: candSitemap, origin: "sitemap-index", prio: 3})
	}
	if d.round == 0 {
		for _, p := range guessPaths {
			d.add(candidate{url: root + p, kind: candGuess, origin: "guess", prio: 4})
		}
	}
	for _, u := range page.SectionLinks(resp.FinalURL, w.site.Domain, resp.Body, ct) {
		if d.sections >= sectionTries {
			break
		}
		d.add(candidate{url: u, kind: candSection, origin: "homepage-nav", prio: 5})
	}
}

func (w *Worker) onSite(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && page.SameSite(u, w.site.Domain)
}

// discoveryDue reports whether the next request should probe a candidate,
// starting a new round when one is due.
func (w *Worker) discoveryDue(now time.Time) bool {
	d := w.disc
	if d == nil {
		return false
	}
	if d.started.IsZero() {
		d.started = now
	}
	if now.Sub(d.started) >= rediscoverEvery && w.budget.Phase(now) == "steady" {
		d.round++
		d.started, d.probes, d.fromHome = now, 0, true
		d.queue = nil
		if d.robots != "" {
			d.tried[page.Key(d.robots)] = false
		}
	}
	limit := roundProbes
	if d.round == 0 {
		limit = setupProbes
	}
	return len(d.queue) > 0 && d.probes < limit
}

// nextCandidate takes the queued candidate with the lowest prio (FIFO
// within one).
func (d *discovery) next() candidate {
	i := 0
	for j, c := range d.queue {
		if c.prio < d.queue[i].prio {
			i = j
		}
	}
	c := d.queue[i]
	d.queue = slices.Delete(d.queue, i, i+1)
	return c
}

func (w *Worker) countSources(kinds ...string) int {
	n := 0
	for _, s := range w.srcs {
		if slices.Contains(kinds, s.Kind) {
			n++
		}
	}
	return n
}

// probe fetches one candidate and keeps it as a source if it lists articles.
func (w *Worker) probe(ctx context.Context, c candidate) {
	d := w.disc
	d.probes++
	d.total++
	d.tried[page.Key(c.url)] = true
	if c.kind == candSection {
		d.sections++
	}
	resp, err := w.cfg.Transport.Get(fetch.WithKind(ctx, "discover"), c.url)
	if ctx.Err() != nil {
		return
	}
	now := time.Now()
	if _, challenged := w.observe(resp, err, false, now); challenged {
		w.updateHealth(now)
		return
	}
	if err != nil || resp.Status != 200 {
		status := 0
		if resp != nil {
			status = resp.Status
		}
		slog.Debug("candidate source failed", "site", w.site.Domain, "url", c.url, "status", status, "err", err)
		return
	}
	if c.kind == candRobots {
		maps, delay := page.ParseRobots(resp.Body)
		for _, m := range maps {
			d.add(candidate{url: m, kind: candSitemap, origin: "robots", prio: 3})
		}
		if delay > 0 && d.round == 0 {
			slog.Info("robots.txt crawl delay", "site", w.site.Domain, "seconds", delay, "applied", false)
		}
		return
	}
	if c.kind == candSection {
		w.trySection(c, resp, now)
		return
	}
	doc := page.ParseXML(resp.FinalURL, resp.Body)
	switch doc.Kind {
	case page.DocIndex:
		if !slices.Contains(d.indexes, c.url) {
			d.indexes = append(d.indexes, c.url)
		}
		for _, child := range pickChildren(doc.Items, now) {
			d.add(candidate{url: child, kind: candSitemap, origin: "sitemap-index", prio: 3})
		}
	case page.DocFeed, page.DocSitemap:
		kind := KindFeed
		if doc.Kind == page.DocSitemap {
			kind = KindSitemap
		}
		w.tryXML(kind, c, resp, now)
	default:
		// An HTML page found as a feed link is often a page listing the
		// site's feeds (antaranews.com/rss, hurriyet.com.tr/rss).
		if c.kind == candFeed {
			head, anchors := page.FeedLinks(resp.FinalURL, resp.Body, resp.Header.Get("Content-Type"))
			for _, u := range append(head, anchors...) {
				if w.onSite(u) && u != c.url {
					d.add(candidate{url: u, kind: candFeed, origin: "feed-directory", prio: 2})
				}
			}
		}
	}
}

// tryXML keeps a feed or sitemap that lists same-site articles, at least
// one of them recent (or undated): many sites still link feeds that stopped
// years ago.
func (w *Worker) tryXML(kind string, c candidate, resp *fetch.Response, now time.Time) {
	if w.countSources(KindFeed, KindSitemap) >= maxXMLSources {
		return
	}
	items := w.extract(kind, resp)
	if len(items) == 0 {
		return
	}
	fresh, dated := 0, 0
	for _, it := range items {
		t := it.published
		if t.IsZero() {
			t = it.modified
		}
		if t.IsZero() {
			continue
		}
		dated++
		if now.Sub(t) < freshFor {
			fresh++
		}
	}
	if dated > 0 && fresh == 0 {
		slog.Debug("candidate source is stale", "site", w.site.Domain, "url", resp.FinalURL, "items", len(items))
		return
	}
	if dated == 0 && kind == KindSitemap && len(items) > 2000 {
		return // an undated archive sitemap: nothing tells new from old
	}
	w.addSource(kind, resp, c.origin, items, now)
}

// trySection keeps a section page that shows enough article links the
// homepage does not.
func (w *Worker) trySection(c candidate, resp *fetch.Response, now time.Time) {
	if w.countSources(KindSection) >= maxSections {
		return
	}
	items := w.extract(KindSection, resp)
	own := 0
	for _, it := range items {
		if !w.homeSrc.known[page.Key(it.url)] {
			own++
		}
	}
	if len(items) < 5 || float64(own) < 0.3*float64(len(items)) {
		return
	}
	w.addSource(KindSection, resp, c.origin, items, now)
}

// addSource starts polling a new source; the response that found it is its
// baseline.
func (w *Worker) addSource(kind string, resp *fetch.Response, origin string, items []found, now time.Time) {
	k := page.Key(resp.FinalURL)
	for _, s := range w.srcs {
		if page.Key(s.URL) == k {
			return
		}
	}
	w.disc.tried[k] = true
	s := newSource(kind, resp.FinalURL, origin, now)
	s.begin(now)
	s.OK++
	s.val = fetch.Validators{ETag: resp.Header.Get("ETag"), LastModified: resp.Header.Get("Last-Modified")}
	w.srcs = append(w.srcs, s)
	n := w.ingest(s, items, now)
	slog.Info("source found", "site", w.site.Domain, "kind", kind, "url", s.URL, "origin", origin, "items", len(items), "new", n)
}

// pickChildren chooses which child sitemaps of an index to try: news ones,
// then those named after today, then the most recently modified.
func pickChildren(items []page.Item, now time.Time) []string {
	today := []string{
		now.UTC().Format("2006-01-02"), now.UTC().Format("20060102"), now.UTC().Format("2006/01/02"),
		now.UTC().Format("2006-01"), now.UTC().Format("200601"),
	}
	type scored struct {
		url   string
		score int
		mod   time.Time
	}
	var cs []scored
	for _, it := range items {
		l := strings.ToLower(it.URL)
		if strings.Contains(l, "image") || strings.Contains(l, "video") || strings.Contains(l, "tag") || strings.Contains(l, "author") {
			continue
		}
		s := scored{url: it.URL, mod: it.Modified}
		if strings.Contains(l, "news") {
			s.score += 3
		}
		for i, t := range today {
			if strings.Contains(l, strings.ToLower(t)) {
				s.score += 2
				if i < 3 {
					s.score++ // the day, not only the month
				}
				break
			}
		}
		if !it.Modified.IsZero() && now.Sub(it.Modified) < freshFor {
			s.score++
		}
		cs = append(cs, s)
	}
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].score != cs[j].score {
			return cs[i].score > cs[j].score
		}
		return cs[i].mod.After(cs[j].mod)
	})
	var out []string
	for _, c := range cs {
		if len(out) == maxChildren {
			break
		}
		if c.score == 0 && !c.mod.IsZero() && now.Sub(c.mod) > freshFor {
			continue // nothing says it is current
		}
		out = append(out, c.url)
	}
	return out
}
