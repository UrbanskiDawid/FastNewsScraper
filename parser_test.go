package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestList(t *testing.T) {
	for _, c := range []struct {
		name, body, doc, url, title, published string
	}{
		{"rss", `<rss><channel><title>Site</title><item><title>A story</title><link>https://x.com/a/123456</link>
			<pubDate>Thu, 11 Dec 2026 10:00:00 +0100</pubDate></item><item><title>Elsewhere</title><link>https://y.com/b</link></item></channel></rss>`,
			kindFeed, "https://x.com/a/123456", "A story", "2026-12-11T09:00:00Z"},
		{"atom", `<feed xmlns="http://www.w3.org/2005/Atom"><title>Site</title><entry><title>B</title>
			<link rel="alternate" href="https://x.com/b"/><published>2026-12-11T10:00:00Z</published></entry></feed>`,
			kindFeed, "https://x.com/b", "B", "2026-12-11T10:00:00Z"},
		{"news sitemap", `<urlset xmlns:news="http://www.google.com/schemas/sitemap-news/0.9"><url><loc>https://x.com/c</loc>
			<news:news><news:publication_date>2026-12-11T12:00:00+08:00</news:publication_date><news:title>C</news:title></news:news></url></urlset>`,
			kindSitemap, "https://x.com/c", "C", "2026-12-11T04:00:00Z"},
		{"index", `<sitemapindex><sitemap><loc>https://x.com/news.xml</loc><lastmod>2026-12-11T10:00:00Z</lastmod></sitemap></sitemapindex>`,
			"index", "https://x.com/news.xml", "", ""},
	} {
		doc, items, _ := list(Result{Task: Task{Site: "x.com", URL: "https://x.com/feed"}, Body: []byte(c.body), Header: http.Header{}})
		if doc != c.doc || len(items) != 1 || items[0].URL != c.url || items[0].Title != c.title {
			t.Errorf("%s: doc %q items %+v", c.name, doc, items)
			continue
		}
		if want, _ := time.Parse(time.RFC3339, c.published); c.published != "" && !items[0].Published.Equal(want) {
			t.Errorf("%s: published %s, want %s", c.name, items[0].Published, want)
		}
	}
}

func TestPage(t *testing.T) {
	body := `<html><head><link rel="alternate" type="application/rss+xml" href="/rss.xml"></head><body>
		<a href="/feeds">Feeds</a><a href="/india/2026/rss-chief-says-x">RSS chief says x</a><a href="/feedback">f</a>
		<a href="https://y.com/news/2026/12/11/elsewhere">other site</a><a href="/news/123456789"> A   story </a></body></html>`
	doc, items, feeds := page(Result{Task: Task{Site: "x.com", URL: "https://x.com/"}, Body: []byte(body), Header: http.Header{}})
	if doc != "html" || !slices.Equal(feeds, []string{"https://x.com/rss.xml", "https://x.com/feeds"}) {
		t.Errorf("doc %q feeds %v", doc, feeds)
	}
	if len(items) != 2 || items[0].URL != "https://x.com/india/2026/rss-chief-says-x" || items[1].Title != "A story" {
		t.Errorf("items %+v", items)
	}
}

func TestParseTimeNeedsZone(t *testing.T) {
	for s, ok := range map[string]bool{
		"2026-12-11T10:00:00+09:00":       true,
		"Thu, 11 Dec 2026 10:00:00 GMT":   true,
		"Thu, 11 Dec 2026 06:34:00 Z":     true, // hurriyet
		"2026-12-11 10:00:00":             false,
		"Thu, 11 Dec 2026 10:00:00 CST":   false, // China or US Central?
		"2026年12月11日 10:00":               false,
		"Thu, 11 Dec 2026 10:00:00 +0800": true,
	} {
		if _, got := parseTime(s); got != ok {
			t.Errorf("parseTime(%q) ok = %v, want %v", s, got, ok)
		}
	}
}

func TestArticle(t *testing.T) {
	page := `<html><head><title>Rains flood the city | X News</title>
<link rel="canonical" href="/news/rains-flood-the-city-123456">
<meta name="description" content="Streets closed.">
<meta property="og:title" content="Rains flood the city">
<meta property="og:image" content="https://x.com/i.jpg">
<meta name="twitter:card" content="summary">
<meta property="article:published_time" content="2026-12-11T13:00:00+01:00">
<meta property="article:modified_time" content="2026-12-11T12:30:00Z">
</head><body><nav><p>Home News Sport Weather Video Live and a long navigation paragraph</p></nav>
<h1>Rains flood the city</h1>
<article><p>Heavy rain flooded the old town on Thursday, closing streets and schools across the district.</p>
<p>The weather service expects more rain overnight, and residents were told to stay at home.</p></article>
<footer><p>© X News. All rights reserved. Terms, privacy, cookies and contact.</p></footer></body></html>`
	r := Result{Task: Task{Site: "x.com", Kind: kindArticle, URL: "https://x.com/news/rains-flood-the-city-123456?utm_source=rss",
		Article: &Found{RunStart: t0.Add(-time.Hour), Discovered: t0}}, Status: 200, Body: []byte(page),
		Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}}}
	a := article(r)
	if a.Canonical != "https://x.com/news/rains-flood-the-city-123456" || a.Title != "Rains flood the city" || a.Description != "Streets closed." ||
		!a.PublishedAt.Equal(t0) || a.PublishedFrom != "meta" || !a.ModifiedAt.Equal(t0.Add(30*time.Minute)) || a.Class != "new" {
		t.Errorf("got %+v", a)
	}
	if a.Social["og:image"] != "https://x.com/i.jpg" || a.Social["twitter:card"] != "summary" || len(a.Social) != 5 {
		t.Errorf("social %v", a.Social)
	}
	if !strings.Contains(a.Text, "Heavy rain flooded") || strings.Contains(a.Text, "rights reserved") {
		t.Errorf("text %q", a.Text)
	}
	r.Status = 404
	if a := article(r); a.Class != "failed" {
		t.Errorf("a 404 is class %q", a.Class)
	}
}

func TestAttemptDone(t *testing.T) {
	f := &Found{}
	for _, c := range []struct {
		p    Parsed
		done bool
	}{
		{Parsed{Status: 200, Task: Task{Article: f}}, true},
		{Parsed{Status: 301, Location: "https://x.com/b", Task: Task{Article: f}}, false},
		{Parsed{Status: 301, Location: "https://x.com/b", Task: Task{Article: f, Hop: maxHops - 1}}, true},
		{Parsed{Status: 429, Task: Task{Article: f}}, false},
		{Parsed{Status: 429, Task: Task{Article: &Found{Retried: true}}}, true},
		{Parsed{Error: errExpired, Task: Task{Article: f}}, false},
	} {
		if got := attemptDone(c.p); got != c.done {
			t.Errorf("%+v: done %v, want %v", c.p, got, c.done)
		}
	}
}
