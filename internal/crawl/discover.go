package crawl

import (
	"context"
	"fmt"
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
// names, and common feed and sitemap paths.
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
)

// Discovery limits.
const (
	rediscoverEvery = 30 * time.Minute
	setupProbes     = 40 // probes in the first round
	roundProbes     = 8  // probes in each later round
	maxXMLSources   = 8  // feeds and sitemaps kept (retired ones not counted)
	maxFeeds        = 5  // of those, feeds: a site's feed directory must not fill every slot before its news sitemap is probed (youm7)
	maxChildren     = 3  // sitemaps taken from one index
	maxIndexReads   = 3  // sitemap indexes re-read in a later round
	hostsPerRound   = 3  // other hosts of the site whose sources a round looks for
	freshFor        = 48 * time.Hour
)

// Candidate priorities (lower goes first).
const (
	prioHead    = 0 // <link rel=alternate> on the homepage: the publisher's own declaration
	prioNews    = 1 // robots.txt, and sitemaps named "news": where news sites list new articles first
	prioLink    = 2 // feed links on the homepage or a feed directory
	prioSitemap = 3 // other sitemaps
	prioGuess   = 4 // common paths
)

// sitemapPrio puts news sitemaps first: bbc's robots.txt lists 30 sitemaps
// in alphabetical order, its news one past the first round's probe cap.
// "today" names the same kind (timesofindia /sitemap/today).
func sitemapPrio(u string) int {
	if l := strings.ToLower(u); strings.Contains(l, "news") || strings.Contains(l, "today") {
		return prioNews
	}
	return prioSitemap
}

// guessPaths are common feed and sitemap paths, tried when nothing better
// is known.
var guessPaths = []string{"/rss", "/feed", "/rss.xml", "/feed.xml", "/sitemap.xml", "/news-sitemap.xml", "/sitemap_news.xml"}

type candidate struct {
	url, kind, origin string
	prio              int    // lower goes first
	parent            string // the sitemap index that listed it, if any
}

type discovery struct {
	queue    []candidate
	tried    map[string]bool // URL keys probed this round or kept as sources
	indexes  []string        // sitemap indexes: re-read in later rounds for new children
	useful   map[string]bool // indexes that gave a kept source
	robots   string
	probes   int // probes this round
	total    int // probes since the start
	round    int
	started  time.Time // start of the current round
	fromHome bool      // take candidates from the next good homepage poll
}

func newDiscovery() *discovery {
	return &discovery{tried: map[string]bool{}, useful: map[string]bool{}, fromHome: true}
}

// rereadIndexes picks the sitemap indexes a later round re-reads for new
// children (a new day's sitemap): those that gave a kept source, then news
// ones, then the others in turn, one round each, at most maxIndexReads in
// all. Re-reading every index used the whole round (bbc: 7 indexes, 8
// probes), so nothing new was ever probed.
func (d *discovery) rereadIndexes() []string {
	var out []string
	taken := map[string]bool{}
	pick := func(u string) {
		if len(out) < maxIndexReads && !taken[u] {
			taken[u] = true
			out = append(out, u)
		}
	}
	for _, u := range d.indexes {
		if d.useful[u] {
			pick(u)
		}
	}
	for _, u := range d.indexes {
		if sitemapPrio(u) == prioNews {
			pick(u)
		}
	}
	if n := len(d.indexes); n > 0 {
		for i := range n {
			if u := d.indexes[(d.round+i)%n]; !taken[u] {
				pick(u)
				break // one of the rest per round
			}
		}
	}
	return out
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
		d.add(candidate{url: u, kind: candFeed, origin: "link-alternate", prio: prioHead})
	}
	for _, u := range anchors {
		if w.onSite(u) {
			d.add(candidate{url: u, kind: candFeed, origin: "homepage-link", prio: prioLink})
		}
	}
	base, err := url.Parse(resp.FinalURL)
	if err != nil {
		return
	}
	root := base.Scheme + "://" + base.Host
	d.robots = root + "/robots.txt"
	d.add(candidate{url: d.robots, kind: candRobots, origin: "robots", prio: prioNews})
	if d.round > 0 {
		for _, u := range d.rereadIndexes() {
			d.tried[page.Key(u)] = false
			d.add(candidate{url: u, kind: candSitemap, origin: "sitemap-index", prio: sitemapPrio(u)})
		}
	}
	// Guess paths every round: they are only probed while untried, so after
	// round 0 they cost nothing unless an earlier round ran out of probes.
	for _, p := range guessPaths {
		d.add(candidate{url: root + p, kind: candGuess, origin: "guess", prio: prioGuess})
	}
	// Other hosts of the site: a share of the news often lives there, with
	// its own robots.txt and feeds (timesofindia.indiatimes.com, biz.chosun.com,
	// money.udn.com, jogja.antaranews.com). A few untried ones a round, most
	// linked first, so every host the homepage links is looked at in time.
	n := 0
	for _, h := range w.otherHosts(base.Host, resp) {
		r := "https://" + h + "/robots.txt"
		if n >= hostsPerRound || d.tried[page.Key(r)] {
			continue
		}
		n++
		d.add(candidate{url: r, kind: candRobots, origin: originHost, prio: prioSitemap})
		for _, p := range guessPaths {
			d.add(candidate{url: "https://" + h + p, kind: candGuess, origin: originHost, prio: prioGuess})
		}
	}
}

// originHost marks candidates on another host of the site.
const originHost = "subdomain"

// otherHosts lists the site's hosts other than home that the homepage
// links to, those with the most article links first, then the most links.
func (w *Worker) otherHosts(home string, resp *fetch.Response) []string {
	type count struct{ articles, links int }
	counts := map[string]*count{}
	for _, raw := range page.Links(resp.FinalURL, resp.Body, resp.Header.Get("Content-Type")) {
		u, err := url.Parse(raw)
		if err != nil || !page.SameSite(u, w.site.Domain) || strings.EqualFold(u.Host, home) {
			continue
		}
		h := strings.ToLower(u.Host)
		c := counts[h]
		if c == nil {
			c = &count{}
			counts[h] = c
		}
		c.links++
		if page.LooksLikeArticle(u) {
			c.articles++
		}
	}
	hosts := make([]string, 0, len(counts))
	for h := range counts {
		hosts = append(hosts, h)
	}
	sort.Slice(hosts, func(i, j int) bool {
		a, b := counts[hosts[i]], counts[hosts[j]]
		if a.articles != b.articles {
			return a.articles > b.articles
		}
		if a.links != b.links {
			return a.links > b.links
		}
		return hosts[i] < hosts[j]
	})
	return hosts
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
		if slices.Contains(kinds, s.Kind) && s.State != StateRetired {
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
		slog.Info("candidate source failed", "site", w.site.Domain, "url", c.url, "status", status, "err", err)
		return
	}
	if c.kind == candRobots {
		// Only the site's own robots.txt sets the Crawl-delay.
		w.handleRobots(resp.Body, c.origin != originHost)
		return
	}
	doc := page.ParseXML(resp.FinalURL, resp.Body)
	switch doc.Kind {
	case page.DocIndex:
		if !slices.Contains(d.indexes, c.url) {
			d.indexes = append(d.indexes, c.url)
		}
		for _, child := range pickChildren(doc.Items, now) {
			d.add(candidate{url: child, kind: candSitemap, origin: "sitemap-index", prio: sitemapPrio(child), parent: c.url})
		}
	case page.DocFeed, page.DocSitemap:
		kind := KindFeed
		if doc.Kind == page.DocSitemap {
			kind = KindSitemap
		}
		w.tryXML(kind, c, resp, now)
	default:
		// An HTML page found as a feed link or at a guessed path is often a
		// page listing the site's feeds (antaranews.com/rss,
		// jogja.antaranews.com/rss, hurriyet.com.tr/rss).
		if c.kind == candFeed || c.kind == candGuess {
			head, anchors := page.FeedLinks(resp.FinalURL, resp.Body, resp.Header.Get("Content-Type"))
			for _, u := range append(head, anchors...) {
				if w.onSite(u) && u != c.url {
					d.add(candidate{url: u, kind: candFeed, origin: "feed-directory", prio: prioLink})
				}
			}
		}
	}
}

// tryXML keeps a feed or sitemap that lists same-site articles, at least
// one of them recent (or undated): many sites still link feeds that stopped
// years ago.
func (w *Worker) tryXML(kind string, c candidate, resp *fetch.Response, now time.Time) {
	reject := func(why string, items int) {
		slog.Info("candidate source rejected", "site", w.site.Domain, "kind", kind, "url", resp.FinalURL, "reason", why, "items", items)
	}
	if kind == KindFeed && w.countSources(KindFeed) >= maxFeeds {
		reject(fmt.Sprintf("feed slots full (%d)", maxFeeds), 0)
		return
	}
	var evict *Source
	if w.countSources(KindFeed, KindSitemap) >= maxXMLSources {
		// A sitemap takes the slot of the weakest feed past maxFeeds (state
		// from before maxFeeds existed: youm7 kept 8 section feeds).
		if weak := w.weakestFeed(); kind == KindSitemap && weak != nil && w.countSources(KindFeed) > maxFeeds {
			evict = weak
		} else {
			if kind == KindSitemap {
				// Not tried for good: the index or robots.txt offers it
				// again in a later round, by when a slot may be free.
				w.disc.tried[page.Key(c.url)] = false
			}
			reject(fmt.Sprintf("source slots full (%d)", maxXMLSources), 0)
			return
		}
	}
	items := w.extract(kind, resp)
	if len(items) == 0 {
		reject("no same-site article links", 0)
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
		reject(fmt.Sprintf("stale: no item from the last %s", freshFor), len(items))
		return
	}
	if dated == 0 && kind == KindSitemap && len(items) > 2000 {
		reject("undated archive: over 2000 items, none dated", len(items)) // nothing tells new from old
		return
	}
	if evict != nil {
		w.retire(evict, "slot given to sitemap "+resp.FinalURL)
	}
	if w.addSource(kind, resp, c.origin, items, now) && c.parent != "" {
		w.disc.useful[c.parent] = true
	}
}

// addSource starts polling a new source; the response that found it is its
// baseline.
func (w *Worker) addSource(kind string, resp *fetch.Response, origin string, items []found, now time.Time) bool {
	k := page.Key(resp.FinalURL)
	for _, s := range w.srcs {
		if page.Key(s.URL) == k {
			return false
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
	return true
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
