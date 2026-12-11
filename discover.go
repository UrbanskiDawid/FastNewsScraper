package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
)

// Discovery finds a site's sources from nothing but its domain: the feeds
// the homepage declares or links, robots.txt and the sitemaps it names
// (news ones first), the same on the site's other hosts, and common paths.
// Each candidate is fetched once and kept as a source if it lists fresh
// same-site items. It spends the site's own budget, one request in three
// while candidates wait; a new round every hour re-reads robots.txt and the
// sitemap indexes, so the next day's sitemap is found too.

const (
	rediscoverEvery = time.Hour
	firstRoundCap   = 40 // probes in the first round
	roundCap        = 8  // probes in each later round
	maxSources      = 8  // feeds and sitemaps kept
	maxFeeds        = 5  // of those, feeds: a feed directory must not take every slot
	freshFor        = 48 * time.Hour
)

// Candidate priorities: lower goes first.
const (
	prioHead    = iota // <link rel=alternate>: the publisher's own declaration
	prioNews           // robots.txt and sitemaps named news or today
	prioLink           // feed links in <a>, or on a page listing feeds
	prioSitemap        // other sitemaps, other hosts' robots.txt
	prioGuess          // common paths
)

var guessPaths = []string{"/rss", "/feed", "/rss.xml", "/feed.xml", "/sitemap.xml", "/news-sitemap.xml", "/sitemap_news.xml"}

type candidate struct {
	URL    string `json:"url"`
	Kind   string `json:"kind"`   // robots, feed (or a page listing feeds), sitemap, guess
	Origin string `json:"origin"` // how it was found
	Prio   int    `json:"prio"`
}

// discovery is a site's discovery progress, kept in its state file.
type discovery struct {
	Queue    []candidate     `json:"queue"`
	Tried    map[string]bool `json:"tried"`   // URL keys probed
	Indexes  []string        `json:"indexes"` // sitemap indexes, re-read every round
	Round    int             `json:"round"`
	RoundAt  time.Time       `json:"round_at"`
	Probes   int             `json:"probes"` // this round
	FromHome bool            `json:"from_home"`
}

func (d *discovery) add(c candidate) {
	k := key(c.URL)
	if !d.Tried[k] && !slices.ContainsFunc(d.Queue, func(q candidate) bool { return key(q.URL) == k }) {
		d.Queue = append(d.Queue, c)
	}
}

// due reports whether a probe should go out now, starting a new round when
// one is due (in steady state only). A new round re-reads the sitemap
// indexes now and every robots.txt with the next homepage answer.
func (d *discovery) due(now time.Time, steady bool) bool {
	if steady && now.Sub(d.RoundAt) >= rediscoverEvery {
		d.Round++
		d.RoundAt, d.Probes, d.FromHome, d.Queue = now, 0, true, nil
		for k := range d.Tried {
			if strings.HasSuffix(k, "/robots.txt") {
				delete(d.Tried, k)
			}
		}
		for _, u := range d.Indexes {
			delete(d.Tried, key(u))
			d.add(candidate{URL: u, Kind: "sitemap", Origin: "sitemap-index", Prio: sitemapPrio(u)})
		}
	}
	limit := roundCap
	if d.Round == 0 {
		limit = firstRoundCap
	}
	return len(d.Queue) > 0 && d.Probes < limit
}

// next takes the queued candidate with the lowest priority, first come first.
func (d *discovery) next() candidate {
	i := 0
	for j, c := range d.Queue {
		if c.Prio < d.Queue[i].Prio {
			i = j
		}
	}
	c := d.Queue[i]
	d.Queue = slices.Delete(d.Queue, i, i+1)
	return c
}

// sitemapPrio puts sitemaps named news or today first (bbc lists 30
// sitemaps, its news one late in the alphabet).
func sitemapPrio(u string) int {
	if l := strings.ToLower(u); strings.Contains(l, "news") || strings.Contains(l, "today") {
		return prioNews
	}
	return prioSitemap
}

// fromHomepage queues what a good homepage answer offers, once per round.
func (w *Worker) fromHomepage(resp *Response) {
	d := &w.Disc
	if !d.FromHome {
		return
	}
	d.FromHome = false
	ct := resp.Header.Get("Content-Type")
	head, anchors := feedLinks(resp.FinalURL, resp.Body, ct)
	for _, u := range head {
		d.add(candidate{URL: u, Kind: "feed", Origin: "link-alternate", Prio: prioHead})
	}
	for _, u := range anchors {
		if onSite(u, w.site.Domain) {
			d.add(candidate{URL: u, Kind: "feed", Origin: "homepage-link", Prio: prioLink})
		}
	}
	base, err := url.Parse(resp.FinalURL)
	if err != nil {
		return
	}
	root := base.Scheme + "://" + base.Host
	d.add(candidate{URL: root + "/robots.txt", Kind: "robots", Origin: "robots", Prio: prioNews})
	for _, p := range guessPaths {
		d.add(candidate{URL: root + p, Kind: "guess", Origin: "guess", Prio: prioGuess})
	}
	// The site's other hosts carry a share of its news (timesofindia.
	// indiatimes.com, biz.chosun.com): the robots.txt of the three with the
	// most article links.
	for i, h := range w.otherHosts(base.Host, resp) {
		if i == 3 {
			break
		}
		d.add(candidate{URL: "https://" + h + "/robots.txt", Kind: "robots", Origin: "subdomain", Prio: prioSitemap})
	}
}

// otherHosts lists the site's hosts other than home that the homepage
// links to with article links, the most linked first.
func (w *Worker) otherHosts(home string, resp *Response) []string {
	n := map[string]int{}
	for _, l := range links(resp.FinalURL, resp.Body, resp.Header.Get("Content-Type")) {
		if u, err := url.Parse(l.url); err == nil && onSite(l.url, w.site.Domain) && !strings.EqualFold(u.Host, home) && looksLikeArticle(l.url) {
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
	return hosts
}

// probe fetches one candidate and keeps it as a source if it lists articles.
func (w *Worker) probe(ctx context.Context, c candidate) {
	d := &w.Disc
	d.Probes++
	d.Tried[key(c.URL)] = true
	resp, err := w.fetch.Get(ctx, w.budget, "discover", c.URL)
	if ctx.Err() != nil {
		return
	}
	if err != nil || resp.Status != 200 {
		slog.Info("candidate failed", "site", w.site.Domain, "url", c.URL, "err", err, "status", status(resp))
		return
	}
	if c.Kind == "robots" {
		w.readRobots(resp.Body, c.Origin != "subdomain")
		return
	}
	kind, items := parseXML(resp.FinalURL, resp.Body)
	switch kind {
	case docIndex:
		if !slices.Contains(d.Indexes, c.URL) {
			d.Indexes = append(d.Indexes, c.URL)
		}
		for _, u := range pickChildren(items, time.Now()) {
			d.add(candidate{URL: u, Kind: "sitemap", Origin: "sitemap-index", Prio: sitemapPrio(u)})
		}
	case docFeed, docSitemap:
		w.accept(kind, c.Origin, resp, items)
	default:
		// An HTML page at a feed link or a guessed path often lists the
		// site's feeds (antaranews.com/rss, hurriyet.com.tr/rss).
		if c.Kind == "feed" || c.Kind == "guess" {
			head, anchors := feedLinks(resp.FinalURL, resp.Body, resp.Header.Get("Content-Type"))
			for _, u := range append(head, anchors...) {
				if onSite(u, w.site.Domain) {
					d.add(candidate{URL: u, Kind: "feed", Origin: "feed-directory", Prio: prioLink})
				}
			}
		}
	}
}

// readRobots queues a robots.txt's sitemaps and, for the site's own
// robots.txt (not another host's), applies its Crawl-delay to the budget.
func (w *Worker) readRobots(body []byte, own bool) {
	maps, delay := parseRobots(body)
	for _, m := range maps {
		if onSite(m, w.site.Domain) {
			w.Disc.add(candidate{URL: m, Kind: "sitemap", Origin: "robots", Prio: sitemapPrio(m)})
		}
	}
	if own {
		w.CrawlDelayS = min(max(delay, 0), 600) // a broken value must not stall the site for good
		w.budget.setMinGap(time.Duration(w.CrawlDelayS * float64(time.Second)))
	}
}

// accept keeps a feed or sitemap that lists same-site items, at least one
// of them recent (many sites still link feeds that stopped years ago), and
// reads it as the new source's baseline.
func (w *Worker) accept(kind, origin string, resp *Response, all []item) {
	reject := func(why string) {
		slog.Info("candidate rejected", "site", w.site.Domain, "kind", kind, "url", resp.FinalURL, "reason", why, "items", len(all))
	}
	for _, s := range w.Sources {
		if key(s.URL) == key(resp.FinalURL) {
			return
		}
	}
	items := w.sameSite(all)
	fresh, dated := 0, 0
	for _, it := range items {
		t := it.published
		if t.IsZero() {
			t = it.modified
		}
		if !t.IsZero() {
			dated++
			if time.Since(t) < freshFor {
				fresh++
			}
		}
	}
	switch {
	case len(items) == 0:
		reject("no same-site items")
	case dated > 0 && fresh == 0:
		reject(fmt.Sprintf("stale: nothing from the last %s", freshFor))
	case dated == 0 && len(items) > 2000:
		reject("undated archive")
	case !w.makeRoom(kind):
		delete(w.Disc.Tried, key(resp.URL)) // a later round may find a free slot
		reject("source slots full")
	default:
		s := &Source{URL: resp.FinalURL, Kind: kind, Origin: origin, Added: time.Now()}
		s.begin(s.Added)
		w.Sources = append(w.Sources, s)
		n := w.ingest(s, items, s.Added)
		slog.Info("source found", "site", w.site.Domain, "kind", kind, "url", s.URL, "origin", origin, "items", len(items), "new", n)
	}
}

// makeRoom reports whether a source of kind fits: at most maxSources feeds
// and sitemaps, of them at most maxFeeds feeds. When the slots are full it
// drops the source that has gone longest without a first find, if that is
// longer than evictAfter (yesterday's sitemap, a feed that never leads).
func (w *Worker) makeRoom(kind string) bool {
	feeds, kept := 0, 0
	var weakest *Source
	for _, s := range w.Sources[1:] {
		kept++
		if s.Kind == docFeed {
			feeds++
		}
		if (kind == docSitemap || s.Kind == docFeed) && (weakest == nil || lastFirst(s).Before(lastFirst(weakest))) {
			weakest = s
		}
	}
	if kept < maxSources && (kind != docFeed || feeds < maxFeeds) {
		return true
	}
	if weakest == nil || time.Since(lastFirst(weakest)) < evictAfter {
		return false
	}
	w.Sources = slices.DeleteFunc(w.Sources, func(s *Source) bool { return s == weakest })
	delete(w.Disc.Tried, key(weakest.URL))
	slog.Info("source dropped", "site", w.site.Domain, "kind", weakest.Kind, "url", weakest.URL, "reason", "no first find for "+time.Since(lastFirst(weakest)).Round(time.Minute).String())
	return true
}

// lastFirst is when s last showed an article first, or when it was added.
func lastFirst(s *Source) time.Time { return later(s.Added, s.LastFirst) }

// pickChildren chooses up to 3 child sitemaps of an index: news ones, then
// those named after today, then the most recently modified.
func pickChildren(items []item, now time.Time) []string {
	day, month := now.UTC().Format("2006-01-02"), now.UTC().Format("2006-01")
	alt := []string{now.UTC().Format("20060102"), now.UTC().Format("2006/01/02")}
	score := func(it item) int {
		l, s := strings.ToLower(it.url), 0
		if strings.Contains(l, "news") {
			s += 3
		}
		if strings.Contains(l, day) || strings.Contains(l, alt[0]) || strings.Contains(l, alt[1]) {
			s += 3
		} else if strings.Contains(l, month) {
			s += 2
		}
		if !it.modified.IsZero() && now.Sub(it.modified) < freshFor {
			s++
		}
		return s
	}
	var cs []item
	for _, it := range items {
		l := strings.ToLower(it.url)
		if !strings.Contains(l, "image") && !strings.Contains(l, "video") && !strings.Contains(l, "tag") && !strings.Contains(l, "author") &&
			(score(it) > 0 || it.modified.IsZero()) {
			cs = append(cs, it)
		}
	}
	sort.SliceStable(cs, func(i, j int) bool {
		if a, b := score(cs[i]), score(cs[j]); a != b {
			return a > b
		}
		return cs[i].modified.After(cs[j].modified)
	})
	var out []string
	for _, c := range cs[:min(3, len(cs))] {
		out = append(out, c.url)
	}
	return out
}

func status(r *Response) int {
	if r == nil {
		return 0
	}
	return r.Status
}
