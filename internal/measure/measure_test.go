package measure

import (
	"strings"
	"testing"
	"time"

	"exa-crawler/internal/page"
	"exa-crawler/internal/sites"
)

func TestClassify(t *testing.T) {
	start := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	found := start.Add(time.Hour)
	at := func(s string) time.Time { t, _ := ParseTime(s); return t }
	cases := []struct {
		name  string
		p     Published
		class string
		delay time.Duration
	}{
		{"new", Published{At: at("2026-12-10T12:30:00+08:00"), Source: page.SrcJSONLD}, ClassNew, 30 * time.Minute},
		{"old", Published{At: at("2026-12-10T03:00:00Z"), Source: page.SrcMeta}, ClassResurfaced, 0},
		{"future", Published{At: at("2026-12-10T06:00:00Z"), Source: page.SrcMeta}, ClassFuture, 0},
		{"skew", Published{At: at("2026-12-10T05:05:00Z"), Source: page.SrcMeta}, ClassNew, -5 * time.Minute},
		{"fallback", Published{At: found, Source: SrcFetched}, ClassUnknown, 0},
		{"old day", Published{At: at("2026-12-08T00:00:00Z"), Source: SrcURLDay, Day: true}, ClassResurfaced, 0},
		{"today day", Published{At: at("2026-12-10T00:00:00Z"), Source: SrcURLDay, Day: true}, ClassUnknown, 0},
		{"modified after start", Published{At: at("2026-12-10T04:30:00Z"), Source: page.SrcModified}, ClassUnknown, 0},
		{"modified before start", Published{At: at("2026-12-09T04:30:00Z"), Source: page.SrcModified}, ClassResurfaced, 0},
	}
	for _, c := range cases {
		class, delay := Classify(c.p, found, start)
		if class != c.class || delay != c.delay {
			t.Errorf("%s: got %s %v, want %s %v", c.name, class, delay, c.class, c.delay)
		}
	}
}

// Pages modelled on the sites in sites.yaml (recorded 2026-12-10).
func TestResolvePublished(t *testing.T) {
	cn := sites.Site{Domain: "sina.com.cn"}                        // zone from the TLD
	em := sites.Site{Domain: "eastmoney.com", TZ: "Asia/Shanghai"} // zone from tz
	com := sites.Site{Domain: "example.com"}                       // no zone anywhere
	fetched := time.Date(2026, 12, 10, 8, 40, 0, 0, time.UTC)
	cases := []struct {
		name, url, html string
		site            sites.Site
		want            string // RFC 3339 in UTC, "" = fallback
		src             string
	}{
		{"youm7: JSON-LD zone beats a meta labelled Z", "https://www.youm7.com/story/2026/12/10/x/1",
			`<head><meta property="article:published_time" content="2026-12-10T08:00:00Z"><script type="application/ld+json">{"@type":"NewsArticle","datePublished":"2026-12-10T08:00:00+02:00"}</script></head>`,
			com, "2026-12-10T06:00:00Z", page.SrcJSONLD},
		{"youm7 meta only: wrong Z is in the future, falls to URL day? no: today, so fallback", "https://www.youm7.com/story/2026/12/10/x/1",
			`<head><meta property="article:published_time" content="2026-12-10T10:30:00Z"></head>`,
			com, "", SrcFetched},
		{"mediapart: site-specific meta name", "https://www.mediapart.fr/journal/france/091226/x",
			`<head><meta property="ownpage:published_date" content="2026-12-09T16:37:41+01:00"></head>`,
			com, "2026-12-09T15:37:41Z", page.SrcMeta},
		{"bbc: cXense meta", "https://www.bbc.com/news/articles/cq0l32d8d664o",
			`<head><meta name="cXenseParse:publishtime" content="2026-12-09T19:58:40.635Z"><meta property="article:modified_time" content="2026-12-09T20:21:51.910Z"></head>`,
			com, "2026-12-09T19:58:40.635Z", page.SrcMeta},
		{"newindianexpress: JSON-LD in body", "https://www.newindianexpress.com/india/2026/Dec/10/x",
			`<head></head><body><script type="application/ld+json">{"@graph":[{"datePublished":"2026-12-10T03:37:04Z"}]}</script></body>`,
			com, "2026-12-10T03:37:04Z", page.SrcJSONLD},
		{"sina: zoneless meta in site zone", "https://k.sina.com.cn/article_1.html",
			`<head><meta property="og:published_time" content="2026-12-10 16:10:15"></head>`,
			cn, "2026-12-10T08:10:15Z", page.SrcMeta},
		{"ce.cn: publishdate meta, ignore publishedtype", "http://www.ce.cn/xwzx/gnsz/gdxw/202612/t20261210_3326473.shtml",
			`<head><meta name="publishedtype" content="1"><meta name="publishdate" content="2026-12-10 16:21:16"></head>`,
			sites.Site{Domain: "ce.cn"}, "2026-12-10T08:21:16Z", page.SrcMeta},
		{"eastmoney caifuhao: timestamp in URL", "https://caifuhao.eastmoney.com/news/20261210105145298687910",
			`<head></head><body><div>2026年12月10日 10:51</div></body>`,
			em, "2026-12-10T02:51:45Z", SrcURL},
		{"eastmoney finance: date in page text", "https://finance.eastmoney.com/a/202612103952333950.html",
			`<head></head><body><!--published at 2026/12/10 16:34:23--><script>var t="2020-01-01 00:00"</script><div class="item">2026年12月10日 16:30</div></body>`,
			em, "2026-12-10T08:30:00Z", page.SrcText},
		{"zone from another zoned time on the page", "https://example.com/story-a-b-c",
			`<head><meta name="pubdate" content="2026-12-10 08:00:00"><meta property="article:modified_time" content="2026-12-10T09:00:00+05:30"></head>`,
			com, "2026-12-10T02:30:00Z", page.SrcMeta},
		{"zone from og:locale region", "https://k.sina.com/article_1.html",
			`<head><meta property="og:locale" content="zh_CN"><meta property="og:published_time" content="2026-12-10 16:10:15"></head>`,
			com, "2026-12-10T08:10:15Z", page.SrcMeta},
		{"zone from html lang region", "https://example.com/story-a-b-c",
			`<html lang="pt-BR"><head><meta name="pubdate" content="2026-12-10 05:00:00"></head>`,
			com, "2026-12-10T08:00:00Z", page.SrcMeta},
		{"tz overrides the locale", "https://finance.eastmoney.com/a/1.html",
			`<html lang="en"><head><meta name="pubdate" content="2026-12-10 16:00:00"></head>`,
			em, "2026-12-10T08:00:00Z", page.SrcMeta},
		{"indiatimes text: Dec 10, 2026, 12:01 IST", "https://www.indiatimes.com/trending/a-b-c-d/articleshow/1.html",
			`<html lang="en"><body><span>Published:</span><span>Dec 10, 2026, 12:01 IST</span></body></html>`,
			sites.Site{Domain: "indiatimes.com", TZ: "Asia/Kolkata"}, "2026-12-10T06:31:00Z", page.SrcText},
		{"IST without a site zone: India by default", "https://example.com/a-b-c-d",
			`<body>Updated: 10 Dec 2026 12:01 IST</body>`, com, "2026-12-10T06:31:00Z", page.SrcText},
		{"IST on an Irish site is Irish time", "https://example.ie/a-b-c-d",
			`<body>June 10, 2026 at 9:05 AM IST</body>`, sites.Site{Domain: "example.ie"}, "2026-06-10T08:05:00Z", page.SrcText},
		{"CST on a Chinese site is China time", "https://example.cn/a-b-c-d",
			`<body>Dec 10, 2026 4:05 PM CST</body>`, sites.Site{Domain: "example.cn"}, "2026-12-10T08:05:00Z", page.SrcText},
		{"GMT+8 offset", "https://example.com/a-b-c-d",
			`<body>December 10, 2026, 16:05 GMT+8</body>`, com, "2026-12-10T08:05:00Z", page.SrcText},
		{"English date, no zone: read in the page zone", "https://example.com/a-b-c-d",
			`<html lang="pt-BR"><body>Dec 10, 2026 05:00 by Ana</body></html>`, com, "2026-12-10T08:00:00Z", page.SrcText},
		{"ce.cn: day-only meta, time in the byline: the time wins", "http://finance.ce.cn/fe/gdxw/202612/01/t20261201_1.shtml",
			`<head><meta name="publishdate" content="2026-12-01"></head><body><span>2026-12-01 18:22</span></body>`,
			sites.Site{Domain: "ce.cn"}, "2026-12-01T10:22:00Z", page.SrcText},
		{"day-only meta, a time on another day: the day stays", "http://finance.ce.cn/fe/gdxw/a.shtml",
			`<head><meta name="publishdate" content="2026-12-01"></head><body><span>2026-12-03 09:00</span></body>`,
			sites.Site{Domain: "ce.cn"}, "2026-11-30T16:00:00Z", page.SrcMeta},
		{"day-only meta, modified the same day: not a publish time", "http://finance.ce.cn/fe/gdxw/b.shtml",
			`<head><meta name="publishdate" content="2026-12-01"><meta property="article:modified_time" content="2026-12-01T18:00:00+08:00"></head>`,
			sites.Site{Domain: "ce.cn"}, "2026-11-30T16:00:00Z", page.SrcMeta},
		{"old article: day in URL", "https://example.com/2026/12/01/story",
			`<head></head><body>nothing</body>`, com, "2026-12-01T00:00:00Z", SrcURLDay},
		{"zoneless without site zone: fallback", "https://example.com/story-a-b-c",
			`<head><meta name="pubdate" content="2026-12-10 08:00:00"></head>`, com, "", SrcFetched},
		{"nothing at all: fallback", "https://example.com/story-a-b-c", `<html><body>hi</body></html>`, com, "", SrcFetched},
	}
	for _, c := range cases {
		a, _ := page.ParseArticleTimed([]byte(c.html), "text/html; charset=utf-8")
		p, why := ResolvePublished(a.Dates, a.Locale, c.url, fetched, c.site)
		got := ""
		if p.Real() {
			got = p.At.UTC().Format(time.RFC3339Nano)
		} else if !p.At.Equal(fetched) || why == "" {
			t.Errorf("%s: fallback must be the fetch time with a reason, got %v %q", c.name, p.At, why)
		}
		if got != c.want || p.Source != c.src {
			t.Errorf("%s: got %s (%s), want %s (%s); dates %+v", c.name, got, p.Source, c.want, c.src, a.Dates)
		}
	}
}

func TestResolveRejectsZonelessWithReason(t *testing.T) {
	a, _ := page.ParseArticleTimed([]byte(`<meta name="pubdate" content="2026-12-10 08:00:00">`), "")
	_, why := ResolvePublished(a.Dates, a.Locale, "https://example.com/x", time.Now(), sites.Site{Domain: "example.com"})
	if !strings.Contains(why, "no zone") {
		t.Errorf("why = %q", why)
	}
}
