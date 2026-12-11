package page

import (
	"slices"
	"testing"
)

func parse(t *testing.T, html string) Article {
	t.Helper()
	a, _ := ParseArticleTimed([]byte(html), "text/html; charset=utf-8")
	return a
}

// The cases follow pages of the crawled sites as they were on 11 Dec 2026:
// most give an absolute <link rel="canonical">; sina.com.cn and
// biobiochile.cl only og:url; eastmoney.com and ce.cn nothing at all.
func TestPickCanonical(t *testing.T) {
	const final = "https://news.example.com/2026/12/11/story-a-b-c.html"
	cases := []struct {
		name, head, want, source string
	}{
		{"absolute link",
			`<link rel="canonical" href="https://www.example.com/2026/12/11/story-a-b-c">`,
			"https://www.example.com/2026/12/11/story-a-b-c", "link"},
		{"relative link: resolved against the final URL",
			`<link rel="canonical" href="/2026/12/11/story-a-b-c">`,
			"https://news.example.com/2026/12/11/story-a-b-c", "link"},
		{"protocol-relative link",
			`<link rel="canonical" href="//www.example.com/a/story-1">`,
			"https://www.example.com/a/story-1", "link"},
		{"rel with more tokens, href with spaces and a fragment",
			`<link rel="Canonical alternate" href="  https://www.example.com/a/story-1#top ">`,
			"https://www.example.com/a/story-1", "link"},
		{"no link, og:url (sina.com.cn, biobiochile.cl)",
			`<meta property="og:url" content="https://finance.example.com/doc-inkctemu6065220.shtml">`,
			"https://finance.example.com/doc-inkctemu6065220.shtml", "og"},
		{"link to the homepage: a site bug, og:url wins",
			`<link rel="canonical" href="https://www.example.com/"><meta property="og:url" content="https://www.example.com/a/story-1">`,
			"https://www.example.com/a/story-1", "og"},
		{"only JSON-LD mainEntityOfPage (@id form)",
			`<script type="application/ld+json">{"@type":"NewsArticle","mainEntityOfPage":{"@type":"WebPage","@id":"https://www.example.com/a/story-2"},"url":"https://www.example.com/logo.png"}</script>`,
			"https://www.example.com/a/story-2", "jsonld"},
		{"only JSON-LD mainEntityOfPage (string form)",
			`<script type="application/ld+json">{"@type":"NewsArticle","mainEntityOfPage":"https://www.example.com/a/story-3"}</script>`,
			"https://www.example.com/a/story-3", "jsonld"},
		{"a query-only article URL is not a site root",
			`<link rel="canonical" href="https://www.example.com/?id=42">`,
			"https://www.example.com/?id=42", "link"},
		{"nothing (eastmoney.com, ce.cn): the final URL",
			`<title>八个维度读懂明年经济工作“施工图” _ 东方财富网</title>`,
			final, "final"},
		{"a non-http canonical is ignored",
			`<link rel="canonical" href="javascript:void(0)">`,
			final, "final"},
	}
	for _, c := range cases {
		a := parse(t, "<html><head>"+c.head+"</head><body></body></html>")
		got, src := PickCanonical(a, final)
		if got != c.want || src != c.source {
			t.Errorf("%s: got %q (%s), want %q (%s)", c.name, got, src, c.want, c.source)
		}
	}
}

func TestPickCanonicalFinalURLWithoutTracking(t *testing.T) {
	got, src := PickCanonical(Article{}, "https://www.example.com/a/story-1?utm_source=rss&id=7")
	if got != "https://www.example.com/a/story-1?id=7" || src != "final" {
		t.Errorf("got %q (%s)", got, src)
	}
}

func TestSocialTags(t *testing.T) {
	a := parse(t, `<html><head>
<meta property="og:title" content="Headline">
<meta property="og:image" content="https://img.example.com/1.jpg">
<meta property="og:image" content="https://img.example.com/2.jpg">
<meta property="og:site_name" content="Example">
<meta property="og:site_name" content="Example">
<meta name="twitter:card" content="summary_large_image">
<meta property="twitter:title" content="Headline">
<meta property="article:section" content="Politics">
<meta property="article:tag" content="election">
<meta property="article:tag" content="parliament">
<meta property="article:tag" content="election">
<meta property="article:published_time" content="2026-12-11T05:00:00+09:00">
<meta property="article:modified_time" content="2026-12-11T06:00:00+09:00">
</head><body></body></html>`)
	want := map[string]string{
		"og:title": "Headline", "og:image": "https://img.example.com/1.jpg", "og:site_name": "Example",
		"twitter:card": "summary_large_image", "twitter:title": "Headline",
		"article:section": "Politics", "article:tag": "election",
		"article:published_time": "2026-12-11T05:00:00+09:00", "article:modified_time": "2026-12-11T06:00:00+09:00",
	}
	for k, v := range want {
		if a.Social[k] != v {
			t.Errorf("social[%s] = %q, want %q", k, a.Social[k], v)
		}
	}
	if len(a.Social) != len(want) {
		t.Errorf("social has %d tags, want %d: %v", len(a.Social), len(want), a.Social)
	}
	multi := map[string][]string{
		"og:image":    {"https://img.example.com/1.jpg", "https://img.example.com/2.jpg"},
		"article:tag": {"election", "parliament"},
	}
	if len(a.SocialMulti) != len(multi) {
		t.Errorf("social_multi = %v, want only %v (a repeat of the same value is not a second value)", a.SocialMulti, multi)
	}
	for k, v := range multi {
		if !slices.Equal(a.SocialMulti[k], v) {
			t.Errorf("social_multi[%s] = %q, want %q", k, a.SocialMulti[k], v)
		}
	}
	// The article:* times are still date candidates.
	var pub, mod bool
	for _, d := range a.Dates {
		pub = pub || d.Source == SrcMeta && d.Key == "article:published_time"
		mod = mod || d.Source == SrcModified && d.Key == "article:modified_time"
	}
	if !pub || !mod {
		t.Errorf("article:published_time / article:modified_time not among the dates: %+v", a.Dates)
	}
}

// Modified times are date candidates wherever the page gives them; which one
// becomes the article's modified time is measure.ResolveModified's choice.
func TestModifiedCandidates(t *testing.T) {
	a := parse(t, `<html><head>
<script type="application/ld+json">{"@type":"NewsArticle","datePublished":"2026-12-11T05:00:00.000Z","dateModified":"2026-12-11T05:23:23.219Z"}</script>
<meta property="og:updated_time" content="2026-12-11T05:30:00Z">
</head><body><time itemprop="dateModified" datetime="2026-12-11T05:40:00Z">5:40</time></body></html>`)
	var got []string
	for _, d := range a.Dates {
		if d.Source == SrcModified {
			got = append(got, d.Key+"="+d.Value)
		}
	}
	want := []string{"og:updated_time=2026-12-11T05:30:00Z", KeyLDModified + "=2026-12-11T05:23:23.219Z", KeyTimeModified + "=2026-12-11T05:40:00Z"}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("modified candidates = %q, want %q", got, want)
	}
	if a.Modified != "" {
		t.Errorf("Modified = %q: it is set by the caller, not the parser", a.Modified)
	}
}
