package crawl

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"exa-crawler/internal/fetch"
	"exa-crawler/internal/sites"
)

func homeItems(ids ...string) []found {
	var out []found
	for _, id := range ids {
		out = append(out, found{url: "https://example.com/news/2026/12/10/story-" + id})
	}
	return out
}

func TestAttributionLeadAndLag(t *testing.T) {
	captureLog(t)
	t0 := time.Now()
	w := New(sites.Site{Domain: "example.com", RPM: 5}, Config{NoDiscovery: true, RunStart: t0.Add(-time.Minute)})
	feed := newSource(KindFeed, "https://example.com/rss", "test", t0)
	w.srcs = append(w.srcs, feed)
	// Baselines: neither counts.
	w.ingest(w.homeSrc, homeItems("old"), t0)
	w.ingest(feed, homeItems("old"), t0)
	// The feed shows n1 first; the homepage two minutes later.
	w.ingest(feed, homeItems("old", "n1"), t0.Add(time.Minute))
	w.ingest(w.homeSrc, homeItems("old", "n1"), t0.Add(3*time.Minute))
	if feed.NewTotal != 1 || feed.Seconds != 0 || w.homeSrc.Seconds != 1 || w.homeSrc.NewTotal != 0 {
		t.Fatalf("feed new=%d seconds=%d, home new=%d seconds=%d", feed.NewTotal, feed.Seconds, w.homeSrc.NewTotal, w.homeSrc.Seconds)
	}
	if feed.LeadS != 120 || w.homeSrc.LagS != 120 {
		t.Fatalf("lead %v lag %v, want 120 120", feed.LeadS, w.homeSrc.LagS)
	}
	if len(w.queue) != 1 || w.queue[0].sourceKind != KindFeed {
		t.Fatalf("queue %+v", w.queue)
	}
	if feed.FirstShare() <= w.homeSrc.FirstShare() {
		t.Fatalf("first share feed %.2f <= home %.2f", feed.FirstShare(), w.homeSrc.FirstShare())
	}
}

func TestBaselineDatedAfterStartIsNew(t *testing.T) {
	captureLog(t)
	start := time.Now().Add(-5 * time.Minute)
	w := New(sites.Site{Domain: "example.com", RPM: 5}, Config{NoDiscovery: true, RunStart: start})
	feed := newSource(KindFeed, "https://example.com/rss", "test", time.Now())
	w.srcs = append(w.srcs, feed)
	items := []found{
		{url: "https://example.com/a/1", published: start.Add(-time.Hour)},  // before the run: baseline
		{url: "https://example.com/a/2", published: start.Add(time.Minute)}, // published during the run: new
		{url: "https://example.com/a/3"},                                    // undated: baseline
	}
	if n := w.ingest(feed, items, time.Now()); n != 1 || len(w.queue) != 1 || w.queue[0].url != "https://example.com/a/2" {
		t.Fatalf("queued %d: %+v", n, w.queue)
	}
	// An old item that appears later is stale, not new.
	if n := w.ingest(feed, append(items, found{url: "https://example.com/a/4", published: start.Add(-3 * time.Hour)}), time.Now()); n != 0 || feed.Stale != 1 {
		t.Fatalf("queued %d, stale %d", n, feed.Stale)
	}
}

// TestSchedulerMovesToFasterSource simulates a site that publishes every
// 3 minutes: its feed shows each article at once, its homepage 2 minutes
// later. The scheduler must learn that and give the feed most polls while
// still checking the homepage.
func TestSchedulerMovesToFasterSource(t *testing.T) {
	captureLog(t)
	t0 := time.Now()
	w := New(sites.Site{Domain: "example.com", RPM: 5, P10: 10}, Config{NoDiscovery: true, RunStart: t0, SetupUntil: t0})
	feed := newSource(KindFeed, "https://example.com/rss", "test", t0)
	w.srcs = append(w.srcs, feed)
	visible := func(at time.Time, delay time.Duration) []found {
		var out []found
		for i := 0; ; i++ {
			pub := t0.Add(time.Duration(i) * 3 * time.Minute)
			if pub.Add(delay).After(at) {
				break
			}
			out = append(out, found{url: fmt.Sprintf("https://example.com/news/2026/12/10/story-%d", i)})
		}
		return out
	}
	polls := map[string]int{}
	gap := time.Minute / 5
	for i := 1; i <= 5*60*2; i++ { // two hours at 5 rpm
		now := t0.Add(time.Duration(i) * gap)
		s := w.pick(now)
		s.begin(now)
		delay := time.Duration(0)
		if s == w.homeSrc {
			delay = 2 * time.Minute
		}
		w.ingest(s, visible(now, delay), now)
		if i > 5*60 { // count the second hour only
			polls[s.Kind]++
		}
	}
	share := float64(polls[KindFeed]) / float64(polls[KindFeed]+polls[KindHome])
	t.Logf("second hour: feed %d polls, home %d (share %.2f); feed first share %.2f lead %.0fs, home lag %.0fs",
		polls[KindFeed], polls[KindHome], float64(polls[KindFeed])/float64(polls[KindFeed]+polls[KindHome]), feed.FirstShare(), feed.LeadS, w.homeSrc.LagS)
	if share < 0.6 || polls[KindHome] == 0 {
		t.Fatalf("feed share %.2f (feed %d, home %d): want > 0.6 and the homepage still checked", share, polls[KindFeed], polls[KindHome])
	}
	if best := w.bestSource(); best != feed {
		t.Fatalf("best source %v, want the feed", best)
	}
	if feed.LeadS < 60 {
		t.Fatalf("feed lead %.0fs, want about 2 min", feed.LeadS)
	}
}

// fakeSite serves fixed bodies by URL; anything else is a 404.
type fakeSite struct {
	pages map[string]string
	log   []string
}

func (f *fakeSite) Get(_ context.Context, u string) (*fetch.Response, error) {
	f.log = append(f.log, u)
	body, ok := f.pages[u]
	status := 200
	if !ok {
		status, body = 404, "not found"
	}
	ct := "text/html"
	if strings.HasPrefix(body, "<?xml") || strings.HasPrefix(body, "<rss") || strings.HasPrefix(body, "<urlset") || strings.HasPrefix(body, "<sitemapindex") {
		ct = "application/xml"
	}
	return &fetch.Response{URL: u, FinalURL: u, Status: status, FetchedAt: time.Now(),
		Header: http.Header{"Content-Type": {ct}}, Body: []byte(body)}, nil
}

func TestDiscoveryFindsSources(t *testing.T) {
	captureLog(t)
	now := time.Now().UTC()
	fresh := now.Add(-10 * time.Minute).Format(time.RFC1123Z)
	old := now.AddDate(-3, 0, 0).Format(time.RFC1123Z)
	day := now.Format("2006-01-02")
	var sec strings.Builder
	for i := range 6 {
		fmt.Fprintf(&sec, `<a href="/world/2026/12/10/world-story-number-%d">w</a>`, i)
	}
	site := &fakeSite{pages: map[string]string{
		"https://example.com/": `<html><head><link rel="alternate" type="application/rss+xml" href="/rss/main.xml"></head><body>
			<nav><a href="/world">World</a><a href="/sport">Sport</a></nav><a href="/rss/old.xml">old feed</a>
			<a href="/news/2026/12/10/home-story-a-b">a</a></body></html>`,
		"https://example.com/robots.txt":   "User-agent: *\nSitemap: https://example.com/sitemap_index.xml\n",
		"https://example.com/rss/main.xml": `<rss><channel><item><link>https://example.com/news/2026/12/10/feed-story-a-b</link><pubDate>` + fresh + `</pubDate></item></channel></rss>`,
		"https://example.com/rss/old.xml":  `<rss><channel><item><link>https://example.com/news/2019/1/1/dead-feed-a-b</link><pubDate>` + old + `</pubDate></item></channel></rss>`,
		"https://example.com/sitemap_index.xml": `<sitemapindex><sitemap><loc>https://example.com/sitemap-images.xml</loc></sitemap>
			<sitemap><loc>https://example.com/sitemap-news-` + day + `.xml</loc></sitemap></sitemapindex>`,
		"https://example.com/sitemap-news-" + day + ".xml": `<urlset><url><loc>https://example.com/news/2026/12/10/map-story-a-b</loc><lastmod>` + now.Format(time.RFC3339) + `</lastmod></url></urlset>`,
		"https://example.com/world":                        sec.String(),
		"https://example.com/sport":                        `<a href="/news/2026/12/10/home-story-a-b">a</a>`, // nothing of its own
	}}
	w := New(sites.Site{Domain: "example.com", RPM: 5}, Config{Transport: site, RunStart: now, SetupUntil: now.Add(10 * time.Minute)})
	ctx := fetch.WithBudget(context.Background(), fetch.NewBudget("example.com", 6000, time.Time{}))
	w.pollHome(ctx)
	for w.discoveryDue(time.Now()) {
		w.probe(ctx, w.disc.next())
	}
	got := map[string]string{}
	for _, s := range w.srcs {
		got[s.URL] = s.Kind
	}
	want := map[string]string{
		"https://example.com/":                             KindHome,
		"https://example.com/rss/main.xml":                 KindFeed,
		"https://example.com/sitemap-news-" + day + ".xml": KindSitemap,
	}
	if len(got) != len(want) {
		t.Fatalf("sources %v, want %v\nrequests: %v", got, want, site.log)
	}
	for u, k := range want {
		if got[u] != k {
			t.Errorf("source %s: kind %q, want %q", u, got[u], k)
		}
	}
	for _, u := range site.log {
		if strings.Contains(u, "sitemap-images") {
			t.Errorf("image sitemap should not be probed")
		}
	}
	// Baselines: the homepage's link is a startup article, the feed's and
	// the sitemap's are only seen; nothing is new.
	if len(w.queue) != 0 || len(w.backlog) != 1 || w.newLinks != 0 {
		t.Fatalf("queue %d backlog %d new %d", len(w.queue), len(w.backlog), w.newLinks)
	}
}

// Coverage is estimated from the articles the homepage and a feed both
// showed after their baselines.
func TestWorkerCoverage(t *testing.T) {
	captureLog(t)
	t0 := time.Now()
	w := New(sites.Site{Domain: "example.com", RPM: 60}, Config{NoDiscovery: true, RunStart: t0})
	feed := newSource(KindFeed, "https://example.com/rss", "guess", t0)
	w.srcs = append(w.srcs, feed)
	u := func(i int) found { return found{url: fmt.Sprintf("https://example.com/news/2026/12/10/story-%d", i)} }
	var home, rss []found
	w.ingest(w.homeSrc, nil, t0) // baselines
	w.ingest(feed, nil, t0)
	// 20 new articles: the homepage shows 0..13, the feed 6..19 (overlap 8).
	for i := range 20 {
		if i < 14 {
			home = append(home, u(i))
		}
		if i >= 6 {
			rss = append(rss, u(i))
		}
	}
	w.ingest(w.homeSrc, home, t0.Add(time.Minute))
	w.ingest(feed, rss, t0.Add(2*time.Minute))
	var s SiteStats
	w.coverage(&s)
	if s.CoveragePct == nil || s.CoverageSeen != 20 || s.CoverageOverlap != 8 {
		t.Fatalf("got %+v", s)
	}
	// Chapman: 15·15/9 − 1 = 24 → 20/24 ≈ 83%
	if *s.CoveragePct < 80 || *s.CoveragePct > 87 {
		t.Fatalf("coverage %.1f", *s.CoveragePct)
	}
	if s.SingleSourcePct != 60 {
		t.Fatalf("single source %.1f%%, want 60", s.SingleSourcePct)
	}
}

// TestDelaySplit: a link first listed on a feed's third answer was absent
// from its second, so the poll gap runs from that answer, a 304 counts as
// an answer, and the rest of the delay is the site's lag.
func TestDelaySplit(t *testing.T) {
	captureLog(t)
	t0 := time.Now().Add(-time.Hour)
	w := New(sites.Site{Domain: "example.com", RPM: 5}, Config{NoDiscovery: true, RunStart: t0.Add(-time.Minute)})
	feed := newSource(KindFeed, "https://example.com/rss", "test", t0)
	w.srcs = append(w.srcs, feed)
	w.ingest(feed, homeItems("old"), t0)                          // baseline
	feed.LastSeen = t0.Add(2 * time.Minute)                       // a 304 at +2 min
	w.ingest(feed, homeItems("old", "n1"), t0.Add(3*time.Minute)) // found at +3 min
	if len(w.queue) != 1 || !w.queue[0].prevSeen.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("queue %+v", w.queue)
	}
	if !feed.LastSeen.Equal(t0.Add(3 * time.Minute)) {
		t.Fatalf("LastSeen %v", feed.LastSeen)
	}
	// Published at +1 min (zoned JSON-LD): delay 120 s = 60 s poll gap + 60 s site lag.
	r := Record{DiscoveredAt: t0.Add(3 * time.Minute), SourcePrevSeen: w.queue[0].prevSeen,
		PublishedAt: t0.Add(time.Minute), PublishedSource: "jsonld"}
	w.derive(&r)
	if r.DelayS == nil || r.PollGapS == nil || r.SiteLagS == nil {
		t.Fatalf("class %s delay %v gap %v lag %v", r.Class, r.DelayS, r.PollGapS, r.SiteLagS)
	}
	if *r.DelayS != 120 || *r.PollGapS != 60 || *r.SiteLagS != 60 {
		t.Fatalf("delay %v gap %v lag %v, want 120 60 60", *r.DelayS, *r.PollGapS, *r.SiteLagS)
	}
	// Published inside the gap: the site lag is 0, not negative.
	r = Record{DiscoveredAt: t0.Add(3 * time.Minute), SourcePrevSeen: t0.Add(2 * time.Minute),
		PublishedAt: t0.Add(150 * time.Second), PublishedSource: "jsonld"}
	w.derive(&r)
	if r.SiteLagS == nil || *r.SiteLagS != 0 || *r.PollGapS != 60 {
		t.Fatalf("gap %v lag %v, want 60 0", r.PollGapS, r.SiteLagS)
	}
	// No earlier answer: no split.
	r = Record{DiscoveredAt: t0.Add(3 * time.Minute), PublishedAt: t0.Add(time.Minute), PublishedSource: "jsonld"}
	w.derive(&r)
	if r.PollGapS != nil || r.SiteLagS != nil {
		t.Fatalf("split without a previous answer: %v %v", r.PollGapS, r.SiteLagS)
	}
}
