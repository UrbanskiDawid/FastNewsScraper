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

// xmlSite serves fixed bodies by URL.
type xmlSite map[string]string

func (s xmlSite) Get(_ context.Context, u string) (*fetch.Response, error) {
	body, ok := s[u]
	status := 200
	if !ok {
		status = 404
	}
	return &fetch.Response{URL: u, FinalURL: u, Status: status, FetchedAt: time.Now(),
		Header: http.Header{"Content-Type": {"application/xml"}}, Body: []byte(body)}, nil
}

func newsSitemap(n int) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
	for i := range n {
		fmt.Fprintf(&b, `<url><loc>https://example.com/news/2026/12/11/story-%d</loc><lastmod>%s</lastmod></url>`,
			i, time.Now().Add(-time.Duration(i)*time.Minute).UTC().Format(time.RFC3339))
	}
	b.WriteString(`</urlset>`)
	return b.String()
}

func discWorker(t xmlSite) *Worker {
	return New(sites.Site{Domain: "example.com", RPM: 5, P10: 8}, Config{Transport: t, RunStart: time.Now().Add(-time.Hour)})
}

func TestNewsSitemapsAreProbedFirst(t *testing.T) {
	var robots strings.Builder
	for _, name := range []string{"audio", "bbcx", "brasil", "cymru", "com-news", "mundo", "sport", "zhongwen"} {
		fmt.Fprintf(&robots, "Sitemap: https://example.com/sitemaps/%s.xml\n", name)
	}
	w := discWorker(xmlSite{"https://example.com/robots.txt": robots.String()})
	w.probe(context.Background(), candidate{url: "https://example.com/robots.txt", kind: candRobots, prio: prioNews})
	if c := w.disc.next(); c.url != "https://example.com/sitemaps/com-news.xml" {
		t.Fatalf("first candidate after robots.txt = %s, want the news sitemap", c.url)
	}
}

func TestRereadIndexesIsBounded(t *testing.T) {
	d := newDiscovery()
	d.round = 1
	for _, n := range []string{"a", "b", "c", "news-index", "e", "f", "g"} {
		d.indexes = append(d.indexes, "https://example.com/"+n+".xml")
	}
	d.useful["https://example.com/c.xml"] = true
	got := d.rereadIndexes()
	if len(got) != maxIndexReads || got[0] != "https://example.com/c.xml" || got[1] != "https://example.com/news-index.xml" {
		t.Fatalf("reread = %v", got)
	}
	d.round = 2
	if again := d.rereadIndexes(); again[2] == got[2] {
		t.Fatalf("the rest should take turns: %v then %v", got, again)
	}
}

func TestSitemapTakesSlotFromWeakestFeed(t *testing.T) {
	const sm = "https://example.com/sitemap/news"
	w := discWorker(xmlSite{sm: newsSitemap(20)})
	for i := range maxXMLSources {
		s := newSource(KindFeed, fmt.Sprintf("https://example.com/rss/section-%d", i), "feed-directory", time.Now())
		s.NewTotal = 10 + i
		w.srcs = append(w.srcs, s)
	}
	weakest := w.srcs[1]
	w.probe(context.Background(), candidate{url: sm, kind: candSitemap, prio: prioNews})
	if w.countSources(KindSitemap) != 1 {
		t.Fatal("the news sitemap was not kept")
	}
	if weakest.State != StateRetired || w.countSources(KindFeed, KindSitemap) != maxXMLSources {
		t.Fatalf("weakest feed state %s, xml sources %d", weakest.State, w.countSources(KindFeed, KindSitemap))
	}
}

func TestFeedSlotsAreCapped(t *testing.T) {
	w := discWorker(xmlSite{})
	for i := range maxFeeds {
		w.srcs = append(w.srcs, newSource(KindFeed, fmt.Sprintf("https://example.com/rss/%d", i), "x", time.Now()))
	}
	resp := &fetch.Response{URL: "https://example.com/rss/extra", FinalURL: "https://example.com/rss/extra", Status: 200}
	w.tryXML(KindFeed, candidate{url: resp.URL}, resp, time.Now())
	if n := w.countSources(KindFeed); n != maxFeeds {
		t.Fatalf("feeds = %d, want %d", n, maxFeeds)
	}
}

func TestRetireSourceThatNeverLeads(t *testing.T) {
	w := discWorker(xmlSite{})
	now := time.Now()
	idle := newSource(KindSitemap, "https://example.com/sitemap/video.xml", "robots", now)
	idle.Baselined, idle.BaselinedAt = true, now.Add(-4*time.Hour)
	leader := newSource(KindSitemap, "https://example.com/sitemap/news.xml", "robots", now)
	leader.Baselined, leader.BaselinedAt, leader.NewTotal = true, now.Add(-4*time.Hour), 25
	young := newSource(KindFeed, "https://example.com/rss", "guess", now)
	young.Baselined, young.BaselinedAt = true, now.Add(-time.Hour)
	w.srcs = append(w.srcs, idle, leader, young)
	w.newLinks = 25
	w.retireIdle(now)
	if idle.State != StateRetired || leader.State != StateActive || young.State != StateActive || w.homeSrc.State != StateActive {
		t.Fatalf("states: idle %s leader %s young %s home %s", idle.State, leader.State, young.State, w.homeSrc.State)
	}

	// A quiet site retires nothing: no one found anything either.
	w2 := discWorker(xmlSite{})
	quiet := newSource(KindSitemap, "https://example.com/s.xml", "robots", now)
	quiet.Baselined, quiet.BaselinedAt = true, now.Add(-5*time.Hour)
	w2.srcs = append(w2.srcs, quiet)
	w2.newLinks = 3
	w2.retireIdle(now)
	if quiet.State != StateActive {
		t.Fatal("retired on a quiet site")
	}

	// Back on the first article it shows first.
	w.ingest(idle, []found{{url: "https://example.com/news/2026/12/11/brand-new"}}, now)
	if idle.State != StateActive {
		t.Fatalf("retired source that led is %s", idle.State)
	}
}

// A subdomain carrying the news (timesofindia.indiatimes.com) is found from
// the homepage's links: its robots.txt sitemaps become candidates, its
// Crawl-delay is not applied, and hosts are taken most-linked first, a few
// a round.
func TestOtherHostsAreDiscovered(t *testing.T) {
	home := `<html><body>
<a href="https://www.example.com/about">about</a>
<a href="https://news.example.com/india/story-one-two-three/123456.cms">a</a>
<a href="https://news.example.com/india/story-four-five-six/123457.cms">b</a>
<a href="https://shop.example.com/">shop</a>
<a href="https://a.example.com/">a</a><a href="https://b.example.com/">b</a><a href="https://c.example.com/">c</a>
<a href="https://other.org/x">off site</a></body></html>`
	site := xmlSite{"https://news.example.com/robots.txt": "Crawl-delay: 30\nSitemap: https://news.example.com/sitemap/today\nSitemap: https://other.org/s.xml\n"}
	w := discWorker(site)
	resp := &fetch.Response{FinalURL: "https://www.example.com/", Status: 200, Body: []byte(home),
		Header: http.Header{"Content-Type": {"text/html"}}}
	if got := w.otherHosts("www.example.com", resp); len(got) != 5 || got[0] != "news.example.com" {
		t.Fatalf("otherHosts = %v, want news.example.com first of 5", got)
	}
	w.fromHomepage(resp)
	var robots []string
	for _, c := range w.disc.queue {
		if c.kind == candRobots && c.origin == originHost {
			robots = append(robots, c.url)
		}
	}
	if len(robots) != hostsPerRound || robots[0] != "https://news.example.com/robots.txt" {
		t.Fatalf("subdomain robots queued = %v", robots)
	}
	w.probe(context.Background(), candidate{url: robots[0], kind: candRobots, origin: originHost, prio: prioSitemap})
	if w.budget.CrawlDelay() != 0 {
		t.Fatalf("a subdomain's Crawl-delay was applied: %v", w.budget.CrawlDelay())
	}
	today := false
	for _, c := range w.disc.queue {
		if strings.Contains(c.url, "other.org") {
			t.Fatalf("off-site sitemap queued: %s", c.url)
		}
		today = today || (c.url == "https://news.example.com/sitemap/today" && c.prio == prioNews)
	}
	if !today {
		t.Fatalf("the subdomain's today sitemap is not queued as a news sitemap: %+v", w.disc.queue)
	}
}
