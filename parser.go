package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/xml"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/markusmobius/go-htmldate"
	"github.com/markusmobius/go-trafilatura"
	"github.com/mmcdole/gofeed"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

// Parsers read each raw response once: robots.txt, a feed, a sitemap (or
// index), a page, or an article. What it held goes back to the scheduler
// (PARSED); an article's record goes to the sink (ARTICLES).

// Item is one link a source lists.
type Item struct {
	URL       string    `json:"url"`
	Title     string    `json:"title,omitempty"`
	Published time.Time `json:"published,omitzero"` // zoned; zero when absent
	Modified  time.Time `json:"modified,omitzero"`
}

// Parsed is what one response held, for the scheduler.
type Parsed struct {
	Task
	Status      int       `json:"status,omitempty"`
	Error       string    `json:"error,omitempty"`
	Location    string    `json:"location,omitempty"` // a redirect's next hop, absolute
	RetryAfterS float64   `json:"retry_after_s,omitempty"`
	Fetched     time.Time `json:"fetched,omitzero"`
	Doc         string    `json:"doc,omitempty"`    // robots, feed, sitemap, index or html
	Items       []Item    `json:"items,omitempty"`  // same-site articles; for an index, its child sitemaps
	Feeds       []string  `json:"feeds,omitempty"`  // feeds a page names, sitemaps a robots.txt names
	Robots      []byte    `json:"robots,omitempty"` // a robots.txt as it came
}

// Record is one fetched article: the crawler's product, a row of the
// ClickHouse table articles.
type Record struct {
	Site          string            `json:"site"`
	URL           string            `json:"url"`
	Canonical     string            `json:"canonical,omitempty"`
	Title         string            `json:"title,omitempty"`
	Description   string            `json:"description,omitempty"`
	Language      string            `json:"language,omitempty"`
	Social        map[string]string `json:"social,omitempty"` // og:*, twitter:*, article:*
	Text          string            `json:"text,omitempty"`
	PublishedAt   time.Time         `json:"published_at,omitzero"`
	PublishedFrom string            `json:"published_from,omitempty"` // meta, page or feed
	ModifiedAt    time.Time         `json:"modified_at,omitzero"`
	Class         string            `json:"class"` // new, old, unknown or failed
	Status        int               `json:"status,omitempty"`
	Error         string            `json:"error,omitempty"`
	Source        string            `json:"source"`
	SourceKind    string            `json:"source_kind"`
	SourceTitle   string            `json:"source_title,omitempty"`
	SourcePrevAt  time.Time         `json:"source_prev_at,omitzero"`
	DiscoveredAt  time.Time         `json:"discovered_at"`
	GrantedAt     time.Time         `json:"granted_at"`
	FetchedAt     time.Time         `json:"fetched_at,omitzero"`
	ReportedAt    time.Time         `json:"reported_at"`
	TraceID       string            `json:"trace_id,omitempty"`
}

// runParsers parses results, n at once at most.
func runParsers(ctx context.Context, b *bus, n int) error {
	return consume(ctx, b, streamResults, "parse", n, func(ctx context.Context, site string, r Result) error {
		p, rec := parse(ctx, r)
		if rec != nil {
			if err := b.publish(ctx, "article", site, rec); err != nil {
				slog.ErrorContext(ctx, "publish article", "site", site, "url", rec.URL, "err", err)
				return err
			}
		}
		err := b.publish(ctx, "parsed", site, p)
		if err != nil {
			slog.ErrorContext(ctx, "publish parsed", "site", site, "url", r.URL, "err", err)
		}
		return err
	})
}

func parse(ctx context.Context, r Result) (Parsed, *Record) {
	_, st := startStage(ctx, stParse, attrSite(r.Site), attrKind(r.Kind))
	p := Parsed{Task: r.Task, Status: r.Status, Error: r.Error, Fetched: r.Fetched,
		RetryAfterS: retryAfter(r.Header.Get("Retry-After")).Seconds()}
	if loc := r.Header.Get("Location"); r.Status/100 == 3 && loc != "" {
		if base, err := url.Parse(r.URL); err == nil {
			p.Location = resolve(base, loc)
		}
	}
	var rec *Record
	switch {
	case r.Kind == kindArticle:
		if attemptDone(p) {
			rec = article(r)
			rec.TraceID = trace.SpanContextFromContext(ctx).TraceID().String()
		}
	case r.Status != 200:
	case r.Kind == kindRobots:
		p.Doc, p.Robots = kindRobots, r.Body
	default:
		p.Doc, p.Items, p.Feeds = list(r)
	}
	outcome := okOutcome
	if p.Status != 200 {
		outcome = skipped // the fetch failed or moved: nothing to parse
	}
	st.span.SetAttributes(attribute.String("doc", p.Doc), attribute.Int("items", len(p.Items)), attribute.Int("feeds", len(p.Feeds)))
	st.end(outcome)
	return p, rec
}

// attemptDone reports whether an article's fetch is over: it neither moved
// (the next hop follows) nor gets another try (an expired grant, or the
// first 429/503).
func attemptDone(p Parsed) bool {
	moved := p.Location != "" && p.Hop+1 < maxHops
	retry := p.Error == errExpired || (p.Status == 429 || p.Status == 503) && !p.Article.Retried
	return !moved && !retry
}

// list reads a source or a candidate: a sitemap or index, a feed, or a page.
func list(r Result) (doc string, items []Item, feeds []string) {
	body := gunzip(r.Body)
	head := strings.ToLower(string(body[:min(len(body), 1024)]))
	switch {
	case strings.Contains(head, "<sitemapindex"):
		return "index", sitemap(body, r.Site), nil
	case strings.Contains(head, "<urlset"):
		return kindSitemap, sitemap(body, r.Site), nil
	case strings.Contains(head, "<rss") || strings.Contains(head, "<feed") || strings.Contains(head, "<rdf:rdf") || strings.Contains(head, "jsonfeed.org"):
		return kindFeed, feed(body, r.Site), nil
	}
	return page(r)
}

func gunzip(b []byte) []byte {
	if len(b) < 2 || b[0] != 0x1f || b[1] != 0x8b {
		return b
	}
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return b
	}
	out, _ := io.ReadAll(io.LimitReader(zr, 64<<20))
	return out
}

// sitemap reads a sitemap's or index's same-site entries, with the
// news:publication_date of a news sitemap.
func sitemap(body []byte, site string) []Item {
	type entry struct {
		Loc     string `xml:"loc"`
		LastMod string `xml:"lastmod"`
		News    struct {
			Published string `xml:"publication_date"`
			Title     string `xml:"title"`
		} `xml:"news"`
	}
	var doc struct {
		URLs []entry `xml:"url"`
		Maps []entry `xml:"sitemap"`
	}
	d := xml.NewDecoder(bytes.NewReader(body))
	d.Strict, d.CharsetReader = false, charset.NewReaderLabel
	if err := d.Decode(&doc); err != nil && len(doc.URLs)+len(doc.Maps) == 0 {
		return nil
	}
	var out []Item
	for _, e := range append(doc.URLs, doc.Maps...) {
		if u := strings.TrimSpace(e.Loc); onSite(u, site) {
			pub, _ := parseTime(e.News.Published)
			mod, _ := parseTime(e.LastMod)
			out = append(out, Item{URL: u, Title: strings.TrimSpace(e.News.Title), Published: pub, Modified: mod})
		}
	}
	return out
}

// feed reads an RSS, Atom or JSON feed's same-site items.
func feed(body []byte, site string) []Item {
	f, err := gofeed.NewParser().Parse(bytes.NewReader(body))
	if err != nil {
		return nil
	}
	var out []Item
	for _, it := range f.Items {
		if !onSite(it.Link, site) {
			continue
		}
		i := Item{URL: it.Link, Title: strings.TrimSpace(it.Title)}
		if it.PublishedParsed != nil {
			i.Published = *it.PublishedParsed
		}
		if it.UpdatedParsed != nil {
			i.Modified = *it.UpdatedParsed
		}
		out = append(out, i)
	}
	return out
}

// page reads an HTML page: its same-site links that look like articles,
// and the feeds it names (<link rel=alternate>, then <a> links to feeds).
func page(r Result) (doc string, items []Item, feeds []string) {
	base, err := url.Parse(r.URL)
	if err != nil {
		return "html", nil, nil
	}
	g, err := goquery.NewDocumentFromReader(htmlReader(r.Body, r.Header))
	if err != nil {
		return "html", nil, nil
	}
	seen := map[string]bool{}
	g.Find(`link[rel~="alternate"]`).Each(func(_ int, s *goquery.Selection) {
		typ := strings.ToLower(s.AttrOr("type", ""))
		if u := resolve(base, s.AttrOr("href", "")); u != "" && !seen[u] && (strings.Contains(typ, "rss") || strings.Contains(typ, "atom")) {
			seen[u] = true
			feeds = append(feeds, u)
		}
	})
	g.Find("a[href]").Each(func(_ int, s *goquery.Selection) {
		u := resolve(base, s.AttrOr("href", ""))
		switch {
		case u == "" || seen[u] || !onSite(u, r.Site):
		case feedPath(u):
			seen[u] = true
			feeds = append(feeds, u)
		case looksLikeArticle(u):
			seen[u] = true
			items = append(items, Item{URL: u, Title: strings.Join(strings.Fields(s.Text()), " ")})
		}
	})
	return "html", items, feeds
}

func htmlReader(body []byte, h http.Header) io.Reader {
	r, err := charset.NewReader(bytes.NewReader(body), h.Get("Content-Type"))
	if err != nil {
		return bytes.NewReader(body)
	}
	return r
}

// article builds an article's record: social tags and the canonical URL
// from the page's head, main text, title, description and language from
// trafilatura, and the publish time from (in order) the article:published_time
// tag, trafilatura's date search (JSON-LD, meta, page) or the feed.
func article(r Result) *Record {
	f := r.Article
	rec := &Record{Site: r.Site, URL: r.URL, Status: r.Status, Error: r.Error, Source: f.Source, SourceKind: f.SourceKind,
		SourceTitle: f.SourceTitle, SourcePrevAt: f.PrevOK, DiscoveredAt: f.Discovered, GrantedAt: r.Granted, FetchedAt: r.Fetched}
	defer func() { rec.ReportedAt = time.Now(); rec.classify(f.RunStart) }()
	if r.Status != 200 {
		return rec
	}
	base, _ := url.Parse(r.URL)
	doc, err := html.Parse(htmlReader(r.Body, r.Header))
	if err != nil {
		rec.Error = err.Error()
		return rec
	}
	g := goquery.NewDocumentFromNode(doc)
	rec.Social = map[string]string{}
	g.Find("meta").Each(func(_ int, s *goquery.Selection) {
		k := strings.ToLower(s.AttrOr("property", s.AttrOr("name", "")))
		if v := strings.TrimSpace(s.AttrOr("content", "")); v != "" && rec.Social[k] == "" &&
			(strings.HasPrefix(k, "og:") || strings.HasPrefix(k, "twitter:") || strings.HasPrefix(k, "article:")) {
			rec.Social[k] = v
		}
	})
	rec.Canonical = resolve(base, g.Find(`link[rel="canonical"]`).AttrOr("href", rec.Social["og:url"]))
	rec.ModifiedAt, _ = parseTime(firstNonEmpty(rec.Social["article:modified_time"], rec.Social["og:updated_time"]))
	if t, ok := parseTime(rec.Social["article:published_time"]); ok {
		rec.PublishedAt, rec.PublishedFrom = t, "meta"
	}

	res, err := trafilatura.ExtractDocument(doc, trafilatura.Options{OriginalURL: base, EnableFallback: true,
		HtmlDateOptions: &htmldate.Options{ExtractTime: true, UseOriginalDate: true, SkipExtensiveSearch: true}})
	if err == nil {
		m := res.Metadata
		rec.Text, rec.Language = res.ContentText, m.Language
		rec.Title = firstNonEmpty(m.Title, rec.Social["og:title"])
		rec.Description = firstNonEmpty(m.Description, rec.Social["og:description"])
		if rec.PublishedAt.IsZero() && !m.Date.IsZero() {
			rec.PublishedAt, rec.PublishedFrom = m.Date, "page"
		}
	}
	if rec.PublishedAt.IsZero() && !f.FeedPub.IsZero() {
		rec.PublishedAt, rec.PublishedFrom = f.FeedPub, "feed"
	}
	if rec.ModifiedAt.IsZero() {
		rec.ModifiedAt = f.FeedMod
	}
	return rec
}

// classify sets the record's class:
//   - failed: the fetch did not answer 200;
//   - unknown: no publish time;
//   - old: published before the run started (it resurfaced);
//   - new: published during the run. Only these count.
func (r *Record) classify(runStart time.Time) {
	switch {
	case r.Status != 200:
		r.Class = "failed"
	case r.PublishedAt.IsZero():
		r.Class = "unknown"
	case r.PublishedAt.Before(runStart):
		r.Class = "old"
	default:
		r.Class = "new"
	}
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

var timeLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04Z07:00", "2006-01-02T15:04:05.999999999Z0700",
	"2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05 -0700", time.RFC1123Z, "Mon, 2 Jan 2006 15:04:05 -0700",
	"Mon, 2 Jan 2006 15:04 -0700", "2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 Z0700", time.RFC1123,
	"Mon, 2 Jan 2006 15:04:05 MST", "2 Jan 2006 15:04:05 MST"}

// parseTime reads a time that carries its zone: a numeric offset, Z, or
// GMT/UTC by name (other names are ambiguous: CST is China or US Central).
// Times without a zone are not guessed.
func parseTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, l := range timeLayouts {
		t, err := time.Parse(l, s)
		if err != nil {
			continue
		}
		if strings.HasSuffix(l, "MST") && !slices.Contains([]string{"GMT", "UTC", "UT"}, zoneName(t)) {
			return time.Time{}, false
		}
		return t, true
	}
	return time.Time{}, false
}

func zoneName(t time.Time) string { n, _ := t.Zone(); return n }

// retryAfter reads a Retry-After value (seconds or an HTTP date); 0 if none.
func retryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if s, err := strconv.Atoi(v); err == nil && s > 0 {
		return time.Duration(s) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(time.Until(t), 0)
	}
	return 0
}
