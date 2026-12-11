package page

import (
	"bytes"
	"compress/gzip"
	"net/url"
	"testing"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func TestParseXMLFeeds(t *testing.T) {
	cases := []struct {
		name, body string
		urls       []string
		pub        string // first item's publish time, RFC 3339 UTC; "" = none
	}{
		{"rss 2.0 with tracking params and guid", `<?xml version="1.0"?><rss version="2.0"><channel><title>BBC</title><link>https://www.bbc.com/news</link>
			<item><title>One</title><link>https://www.bbc.com/news/articles/c1abc23def4o?at_medium=RSS&amp;at_campaign=rss</link><pubDate>Thu, 10 Dec 2026 08:01:02 GMT</pubDate></item>
			<item><title>Two</title><guid isPermaLink="true">https://www.bbc.com/news/articles/c2</guid><pubDate>Thu, 10 Dec 2026 07:00:00 +0000</pubDate></item>
			</channel></rss>`,
			[]string{"https://www.bbc.com/news/articles/c1abc23def4o?at_medium=RSS&at_campaign=rss", "https://www.bbc.com/news/articles/c2"},
			"2026-12-10T08:01:02Z"},
		{"atom", `<feed xmlns="http://www.w3.org/2005/Atom"><title>x</title><link href="https://example.com/"/>
			<entry><title>A</title><link rel="alternate" href="/2026/12/10/a-b-c-d"/><link rel="enclosure" href="/img.jpg"/>
			<published>2026-12-10T16:00:00+08:00</published><updated>2026-12-10T16:05:00+08:00</updated></entry></feed>`,
			[]string{"https://example.com/2026/12/10/a-b-c-d"}, "2026-12-10T08:00:00Z"},
		{"rss 1.0 rdf with dc:date", `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns="http://purl.org/rss/1.0/" xmlns:dc="http://purl.org/dc/elements/1.1/">
			<channel><link>https://example.com/</link></channel>
			<item><title>A</title><link>https://example.com/a/123456</link><dc:date>2026-12-10T09:00:00+09:00</dc:date></item></rdf:RDF>`,
			[]string{"https://example.com/a/123456"}, "2026-12-10T00:00:00Z"},
		{"ambiguous zone name is no time", `<rss><channel><item><link>https://example.com/a/1</link><pubDate>Thu, 10 Dec 2026 08:01:02 CST</pubDate></item></channel></rss>`,
			[]string{"https://example.com/a/1"}, ""},
		{"news sitemap", `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9" xmlns:news="http://www.google.com/schemas/sitemap-news/0.9">
			<url><loc>https://example.com/n/1</loc><news:news><news:publication_date>2026-12-10T08:00:00Z</news:publication_date><news:title>T</news:title></news:news></url>
			<url><loc>https://example.com/n/2</loc><lastmod>2026-12-10T07:00:00Z</lastmod></url></urlset>`,
			[]string{"https://example.com/n/1", "https://example.com/n/2"}, "2026-12-10T08:00:00Z"},
	}
	for _, c := range cases {
		d := ParseXML("https://example.com/feed", []byte(c.body))
		if len(d.Items) != len(c.urls) {
			t.Fatalf("%s: got %d items %+v", c.name, len(d.Items), d.Items)
		}
		for i, u := range c.urls {
			if d.Items[i].URL != u {
				t.Errorf("%s: item %d url %s, want %s", c.name, i, d.Items[i].URL, u)
			}
		}
		got := ""
		if !d.Items[0].Published.IsZero() {
			got = d.Items[0].Published.UTC().Format(time.RFC3339)
		}
		if got != c.pub {
			t.Errorf("%s: published %q, want %q", c.name, got, c.pub)
		}
	}
	if d := ParseXML("https://example.com/", []byte(`<!doctype html><html><body><a href="/x">x</a></body></html>`)); d.Kind != "" {
		t.Errorf("html parsed as %s", d.Kind)
	}
}

func TestParseXMLIndexGzipAndCharset(t *testing.T) {
	idx := `<sitemapindex><sitemap><loc>https://example.com/sitemap-news.xml</loc><lastmod>2026-12-10T08:00:00Z</lastmod></sitemap></sitemapindex>`
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write([]byte(idx))
	zw.Close()
	d := ParseXML("https://example.com/sitemap.xml.gz", buf.Bytes())
	if d.Kind != DocIndex || len(d.Items) != 1 || d.Items[0].URL != "https://example.com/sitemap-news.xml" || d.Items[0].Modified.IsZero() {
		t.Fatalf("gzip index: %+v", d)
	}

	gbk, _ := simplifiedchinese.GBK.NewEncoder().String(`<?xml version="1.0" encoding="gbk"?><rss><channel><item><title>新闻标题</title><link>https://news.sina.com.cn/c/2026-12-10/doc-abc.shtml</link></item></channel></rss>`)
	d = ParseXML("https://news.sina.com.cn/", []byte(gbk))
	if len(d.Items) != 1 || d.Items[0].Title != "新闻标题" {
		t.Fatalf("gbk feed: %+v", d)
	}
}

func TestParseRobots(t *testing.T) {
	maps, delay := ParseRobots([]byte(`User-agent: Googlebot
Crawl-delay: 1
Disallow: /x

User-agent: Bingbot
User-agent: *
Crawl-delay: 10 # be nice
Sitemap: https://example.com/sitemap.xml
sitemap: https://example.com/news.xml`))
	if delay != 10 || len(maps) != 2 || maps[1] != "https://example.com/news.xml" {
		t.Fatalf("got %v %v", maps, delay)
	}
}

func TestFeedLinks(t *testing.T) {
	body := []byte(`<html><head><link rel="alternate" type="application/rss+xml" href="https://feeds.example.net/news.xml">
		<link rel="stylesheet" href="/s.css"></head><body>
		<nav><a href="/world">World</a><a href="/business/">Business</a><a href="/login">Log in</a><a href="/about-us">About</a></nav>
		<a href="/rss">RSS feeds</a><a href="/feedback">Feedback</a>
		<a href="/world/2026/12/10/a-long-story-slug">Story</a><a href="https://other.com/x">x</a></body></html>`)
	head, anchors := FeedLinks("https://www.example.com/", body, "text/html")
	if len(head) != 1 || head[0] != "https://feeds.example.net/news.xml" || len(anchors) != 1 || anchors[0] != "https://www.example.com/rss" {
		t.Fatalf("feeds: head %v anchors %v", head, anchors)
	}
}

func TestFeedPath(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://e.com/rss":                                        true,
		"https://e.com/rss/video.xml":                              true,
		"https://e.com/feeds/":                                     true,
		"https://e.com/feed":                                       true,
		"https://e.com/news/world/rss.xml":                         true,
		"https://e.com/top-stories-rss.xml":                        true,
		"https://e.com/rss/category/microsite/519056/":             true,
		"https://www.youm7.com/SectionRss?SectionID=298":           true,
		"https://e.com/api?format=rss":                             true,
		"https://e.com/topic/rss":                                  true,
		"https://e.com/india/2026/Nov/29/rss-chief-bhagwat-says-1": false,
		"https://e.com/nation/feed-the-hungry-drive-2026":          false,
		"https://e.com/feedback":                                   false,
		"https://e.com/world/2026/12/10/a-long-story-slug":         false,
		"https://e.com/about":                                      false,
	} {
		u, _ := url.Parse(raw)
		if got := feedPath(u); got != want {
			t.Errorf("feedPath(%s) = %v, want %v", raw, got, want)
		}
	}
}

func TestKey(t *testing.T) {
	same := []string{
		"https://www.bbc.com/news/articles/c1?at_medium=RSS&at_campaign=rss",
		"http://bbc.com/news/articles/c1",
		"https://www.bbc.com/news/articles/c1?utm_source=x",
	}
	for _, u := range same {
		if Key(u) != Key(same[0]) {
			t.Errorf("Key(%s) = %s, want %s", u, Key(u), Key(same[0]))
		}
	}
	if Key("https://example.com/a?id=1") == Key("https://example.com/a?id=2") {
		t.Error("real query parameters must stay")
	}
	if c := Clean("https://www.bbc.com/news/articles/c1?at_medium=RSS&id=3"); c != "https://www.bbc.com/news/articles/c1?id=3" {
		t.Errorf("Clean: %s", c)
	}
}

func TestParseFeedTimeZones(t *testing.T) {
	for _, c := range []struct {
		in string
		ok bool
	}{
		{"Fri, 11 Dec 2026 05:16:00 Z", true}, // hurriyet
		{"Fri, 11 Dec 2026 05:16:00 +0300", true},
		{"Fri, 11 Dec 2026 05:16:00 GMT", true},
		{"Fri, 11 Dec 2026 05:16:00 CST", false}, // China or US Central
	} {
		got, ok := ParseFeedTime(c.in)
		if ok != c.ok {
			t.Errorf("ParseFeedTime(%q) ok = %v, want %v", c.in, ok, c.ok)
		}
		if ok && c.in[len(c.in)-1] == 'Z' && !got.Equal(time.Date(2026, 12, 11, 5, 16, 0, 0, time.UTC)) {
			t.Errorf("ParseFeedTime(%q) = %v", c.in, got)
		}
	}
}
