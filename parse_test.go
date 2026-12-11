package main

import (
	"slices"
	"testing"
	"time"
)

func TestParseXML(t *testing.T) {
	for _, c := range []struct {
		name, body, kind, url, title string
		published                    string
	}{
		{"rss", `<rss><channel><title>Site</title><item><title>A story</title><link>https://x.com/a/123456</link>
			<pubDate>Thu, 11 Dec 2026 10:00:00 +0100</pubDate></item></channel></rss>`,
			docFeed, "https://x.com/a/123456", "A story", "2026-12-11T09:00:00Z"},
		{"atom", `<feed xmlns="http://www.w3.org/2005/Atom"><title>Site</title><entry><title>B</title>
			<link rel="alternate" href="/b"/><published>2026-12-11T10:00:00Z</published></entry></feed>`,
			docFeed, "https://x.com/b", "B", "2026-12-11T10:00:00Z"},
		{"news sitemap", `<urlset xmlns:news="http://www.google.com/schemas/sitemap-news/0.9"><url><loc>https://x.com/c</loc>
			<news:news><news:publication_date>2026-12-11T12:00:00+08:00</news:publication_date><news:title>C</news:title></news:news></url></urlset>`,
			docSitemap, "https://x.com/c", "C", "2026-12-11T04:00:00Z"},
		{"index", `<sitemapindex><sitemap><loc>https://x.com/news.xml</loc></sitemap></sitemapindex>`,
			docIndex, "https://x.com/news.xml", "", ""},
		{"html", `<html><body>no</body></html>`, "", "", "", ""},
	} {
		kind, items := parseXML("https://x.com/feed", []byte(c.body))
		if kind != c.kind {
			t.Errorf("%s: kind %q, want %q", c.name, kind, c.kind)
			continue
		}
		if c.url == "" {
			continue
		}
		if len(items) != 1 || items[0].url != c.url || items[0].title != c.title {
			t.Errorf("%s: items %+v", c.name, items)
			continue
		}
		if want, _ := time.Parse(time.RFC3339, c.published); !items[0].published.Equal(want) {
			t.Errorf("%s: published %s, want %s", c.name, items[0].published, want)
		}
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

func TestParseRobots(t *testing.T) {
	maps, delay := parseRobots([]byte("User-agent: Googlebot\nCrawl-delay: 1\n\nUser-agent: *\nDisallow: /x\nCrawl-delay: 10\n# Sitemap: https://x.com/old.xml\nSitemap: https://x.com/news.xml\n"))
	if delay != 10 || len(maps) != 1 || maps[0] != "https://x.com/news.xml" {
		t.Errorf("parseRobots = %v, %v", maps, delay)
	}
}

func TestLooksLikeArticle(t *testing.T) {
	for u, want := range map[string]bool{
		"https://www.bbc.com/news/articles/c39m1gwwdlgo":                 true,
		"https://news.sina.com.cn/c/2026-12-11/doc-inhaxyz1234.shtml":    true,
		"https://www.elmundo.es/espana/un-titular-largo-de-noticia.html": true,
		"https://www.bbc.com/news":                                       false,
		"https://www.bbc.com/news/world":                                 false,
		"https://x.com/img/20261211123456.jpg":                           false,
		"https://www.bbc.com/audio/play/p0prl521":                        false,
	} {
		if got := looksLikeArticle(u); got != want {
			t.Errorf("looksLikeArticle(%s) = %v", u, got)
		}
	}
}

func TestKey(t *testing.T) {
	if a, b := key("https://www.bbc.com/news/x?at_medium=RSS&at_campaign=rss"), key("http://bbc.com/news/x"); a != b {
		t.Errorf("keys differ: %s, %s", a, b)
	}
	if a, b := key("https://x.com/a?id=1"), key("https://x.com/a?id=2"); a == b {
		t.Error("a real query must stay in the key")
	}
}

func TestFeedLinks(t *testing.T) {
	head, anchors := feedLinks("https://x.com/", []byte(`<html><head><link rel="alternate" type="application/rss+xml" href="/rss.xml"></head>
		<body><a href="/feeds">Feeds</a><a href="/india/2026/rss-chief-says-x">story</a><a href="/feedback">f</a></body></html>`), "text/html")
	if len(head) != 1 || head[0] != "https://x.com/rss.xml" || len(anchors) != 1 || anchors[0] != "https://x.com/feeds" {
		t.Errorf("feedLinks = %v, %v", head, anchors)
	}
}

func TestPickChildren(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	got := pickChildren([]item{
		{url: "https://x.com/sitemap-2019-01.xml", modified: now.AddDate(-7, 0, 0)},
		{url: "https://x.com/sitemap-video.xml", modified: now},
		{url: "https://x.com/sitemap-2026-12-11.xml"},
		{url: "https://x.com/news-sitemap.xml"},
		{url: "https://x.com/sitemap-2026-12-10.xml", modified: now.Add(-time.Hour)},
	}, now)
	slices.Sort(got)
	want := []string{"https://x.com/news-sitemap.xml", "https://x.com/sitemap-2026-12-10.xml", "https://x.com/sitemap-2026-12-11.xml"}
	if !slices.Equal(got, want) {
		t.Errorf("pickChildren = %v, want %v", got, want)
	}
}
