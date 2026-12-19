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
		name, body, doc, url, published string
	}{
		{"rss", `<rss><channel><item><link>https://x.com/a/123456</link><pubDate>Thu, 11 Dec 2026 10:00:00 +0100</pubDate></item>
			<item><link>https://y.com/b</link></item></channel></rss>`,
			kindFeed, "https://x.com/a/123456", "2026-12-11T09:00:00Z"},
		{"atom", `<feed xmlns="http://www.w3.org/2005/Atom"><entry><link rel="alternate" href="https://x.com/b"/>
			<published>2026-12-11T10:00:00Z</published></entry></feed>`,
			kindFeed, "https://x.com/b", "2026-12-11T10:00:00Z"},
		{"news sitemap", `<urlset xmlns:news="http://www.google.com/schemas/sitemap-news/0.9"><url><loc>https://x.com/c</loc>
			<news:news><news:publication_date>2026-12-11T12:00:00+08:00</news:publication_date></news:news></url></urlset>`,
			kindSitemap, "https://x.com/c", "2026-12-11T04:00:00Z"},
		{"index", `<sitemapindex><sitemap><loc>https://x.com/news.xml</loc></sitemap></sitemapindex>`,
			"index", "https://x.com/news.xml", ""},
	} {
		doc, items, _ := list(Result{Task: Task{Site: "x.com", URL: "https://x.com/feed"}, Body: []byte(c.body), Header: http.Header{}})
		if doc != c.doc || len(items) != 1 || items[0].URL != c.url {
			t.Errorf("%s: doc %q items %+v", c.name, doc, items)
			continue
		}
		if want, _ := time.Parse(time.RFC3339, c.published); !items[0].Published.Equal(want) {
			t.Errorf("%s: published %s, want %s", c.name, items[0].Published, want)
		}
	}
}

func TestPage(t *testing.T) {
	body := `<html><head><link rel="alternate" type="application/rss+xml" href="/rss.xml"></head><body>
		<a href="/news">News</a><a href="https://y.com/news/2026/12/11/elsewhere">other site</a>
		<a href="/news/123456789">A story</a></body></html>`
	doc, items, feeds := page(Result{Task: Task{Site: "x.com", URL: "https://x.com/"}, Body: []byte(body), Header: http.Header{}})
	if doc != "html" || !slices.Equal(feeds, []string{"https://x.com/rss.xml"}) {
		t.Errorf("doc %q feeds %v", doc, feeds)
	}
	if len(items) != 1 || items[0].URL != "https://x.com/news/123456789" {
		t.Errorf("items %+v", items)
	}
}

func TestArticle(t *testing.T) {
	page := `<html><head><title>Rains flood the city | X News</title>
<link rel="canonical" href="/news/rains-flood-the-city-123456">
<meta name="description" content="Streets closed.">
<meta property="article:published_time" content="2026-12-11T13:00:00+01:00">
</head><body><h1>Rains flood the city</h1>
<article><p>Heavy rain flooded the old town on Thursday, closing streets and schools across the district.</p>
<p>The weather service expects more rain overnight, and residents were told to stay at home.</p></article></body></html>`
	r := Result{Task: Task{Site: "x.com", Kind: kindArticle, URL: "https://x.com/news/rains-flood-the-city-123456?utm_source=rss",
		Article: &Found{}}, Status: 200, Body: []byte(page), Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}}}
	a := article(r)
	want, _ := time.Parse(time.RFC3339, "2026-12-11T12:00:00Z")
	if a.Canonical != "https://x.com/news/rains-flood-the-city-123456" || !strings.HasPrefix(a.Title, "Rains flood the city") ||
		a.Description != "Streets closed." || !a.PublishedAt.Equal(want) || !strings.Contains(a.Text, "Heavy rain flooded") {
		t.Errorf("got %+v", a)
	}
}
