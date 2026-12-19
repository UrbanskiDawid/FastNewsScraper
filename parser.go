package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/url"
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

// Parsers read each raw response once: robots.txt, a sitemap (or index), a
// feed, a page, or an article. What it held goes back to the scheduler
// (PARSED); an article's record goes to the sink (ARTICLES).

// Item is one link a source lists.
type Item struct {
	URL       string    `json:"url"`
	Published time.Time `json:"published,omitzero"`
}

// Parsed is what one response held, for the scheduler.
type Parsed struct {
	Task
	Status   int      `json:"status,omitempty"`
	Location string   `json:"location,omitempty"` // a redirect's next hop, absolute
	Doc      string   `json:"doc,omitempty"`      // robots, sitemap, index, feed or html
	Items    []Item   `json:"items,omitempty"`    // same-site links; for an index, its child sitemaps
	Feeds    []string `json:"feeds,omitempty"`    // feeds a page names
	Robots   []byte   `json:"robots,omitempty"`   // a robots.txt as it came
}

// Record is one fetched article: the crawler's product, a row of the
// ClickHouse table articles.
type Record struct {
	Site         string    `json:"site"`
	URL          string    `json:"url"`
	Canonical    string    `json:"canonical,omitempty"`
	Title        string    `json:"title,omitempty"`
	Description  string    `json:"description,omitempty"`
	Language     string    `json:"language,omitempty"`
	Text         string    `json:"text,omitempty"`
	PublishedAt  time.Time `json:"published_at,omitzero"` // the page's, else the source's
	Source       string    `json:"source"`
	SourceKind   string    `json:"source_kind"`
	DiscoveredAt time.Time `json:"discovered_at"`
	FetchedAt    time.Time `json:"fetched_at"`
	TraceID      string    `json:"trace_id,omitempty"`
}

// runParsers parses results, n at once at most.
func runParsers(ctx context.Context, b *bus, n int) error {
	return consume(ctx, b, streamResults, "parse", n, func(ctx context.Context, site string, r Result) error {
		p, rec := parse(ctx, r)
		if rec != nil {
			if err := b.publish(ctx, "article", site, rec); err != nil {
				return err
			}
		}
		return b.publish(ctx, "parsed", site, p)
	})
}

func parse(ctx context.Context, r Result) (Parsed, *Record) {
	_, st := startStage(ctx, stParse, attrSite(r.Site), attrKind(r.Kind))
	p := Parsed{Task: r.Task, Status: r.Status}
	if loc := r.Header.Get("Location"); r.Status/100 == 3 && loc != "" {
		if base, err := url.Parse(r.URL); err == nil {
			p.Location = resolve(base, loc)
		}
	}
	var rec *Record
	switch {
	case r.Kind == kindRobots:
		p.Doc, p.Robots = kindRobots, r.Body
	case r.Status != 200:
	case r.Kind == kindArticle:
		rec = article(r)
		rec.TraceID = trace.SpanContextFromContext(ctx).TraceID().String()
	default:
		p.Doc, p.Items, p.Feeds = list(r)
	}
	outcome := okOutcome
	if r.Status != 200 {
		outcome = skipped // the fetch failed or moved: nothing to parse
	}
	st.span.SetAttributes(attribute.String("doc", p.Doc), attribute.Int("items", len(p.Items)), attribute.Int("feeds", len(p.Feeds)))
	st.end(outcome)
	return p, rec
}

// list reads a source: a sitemap or index, a feed, or a page.
func list(r Result) (doc string, items []Item, feeds []string) {
	body := gunzip(r.Body)
	head := strings.ToLower(string(body[:min(len(body), 1024)]))
	switch {
	case strings.Contains(head, "<sitemapindex"):
		return "index", sitemap(body, r.Site), nil
	case strings.Contains(head, "<urlset"):
		return kindSitemap, sitemap(body, r.Site), nil
	case strings.Contains(head, "<rss") || strings.Contains(head, "<feed") || strings.Contains(head, "<rdf:rdf"):
		return kindFeed, feed(body, r.Site), nil
	}
	return page(r)
}

// gunzip unpacks a gzipped body (a .xml.gz sitemap); others stay as they are.
func gunzip(b []byte) []byte {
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
		Loc       string `xml:"loc"`
		Published string `xml:"news>publication_date"`
	}
	var doc struct {
		URLs []entry `xml:"url"`
		Maps []entry `xml:"sitemap"`
	}
	d := xml.NewDecoder(bytes.NewReader(body))
	d.Strict, d.CharsetReader = false, charset.NewReaderLabel
	d.Decode(&doc) // what decoded before an error is kept
	var out []Item
	for _, e := range append(doc.URLs, doc.Maps...) {
		if u := strings.TrimSpace(e.Loc); onSite(u, site) {
			pub, _ := time.Parse(time.RFC3339, strings.TrimSpace(e.Published))
			out = append(out, Item{URL: u, Published: pub})
		}
	}
	return out
}

// feed reads an RSS or Atom feed's same-site items.
func feed(body []byte, site string) []Item {
	f, err := gofeed.NewParser().Parse(bytes.NewReader(body))
	if err != nil {
		return nil
	}
	var out []Item
	for _, it := range f.Items {
		if onSite(it.Link, site) {
			i := Item{URL: it.Link}
			if it.PublishedParsed != nil {
				i.Published = *it.PublishedParsed
			}
			out = append(out, i)
		}
	}
	return out
}

// page reads an HTML page: its same-site links that look like articles,
// and the feeds its head names.
func page(r Result) (doc string, items []Item, feeds []string) {
	base, err := url.Parse(r.URL)
	if err != nil {
		return "html", nil, nil
	}
	g, err := goquery.NewDocumentFromReader(htmlReader(r.Body, r.Header))
	if err != nil {
		return "html", nil, nil
	}
	g.Find(`link[rel~="alternate"]`).Each(func(_ int, s *goquery.Selection) {
		typ := strings.ToLower(s.AttrOr("type", ""))
		if u := resolve(base, s.AttrOr("href", "")); u != "" && (strings.Contains(typ, "rss") || strings.Contains(typ, "atom")) {
			feeds = append(feeds, u)
		}
	})
	g.Find("a[href]").Each(func(_ int, s *goquery.Selection) {
		if u := resolve(base, s.AttrOr("href", "")); onSite(u, r.Site) && looksLikeArticle(u) {
			items = append(items, Item{URL: u})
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

// article builds an article's record with trafilatura: main text, title,
// description, language and publish time (else the source's), and the
// canonical URL from the page's head.
func article(r Result) *Record {
	f := r.Article
	rec := &Record{Site: r.Site, URL: r.URL, PublishedAt: f.Published, Source: f.Source, SourceKind: f.SourceKind,
		DiscoveredAt: f.Discovered, FetchedAt: r.Fetched}
	doc, err := html.Parse(htmlReader(r.Body, r.Header))
	if err != nil {
		return rec
	}
	base, _ := url.Parse(r.URL)
	rec.Canonical = resolve(base, goquery.NewDocumentFromNode(doc).Find(`link[rel="canonical"]`).AttrOr("href", ""))
	res, err := trafilatura.ExtractDocument(doc, trafilatura.Options{OriginalURL: base, EnableFallback: true,
		HtmlDateOptions: &htmldate.Options{ExtractTime: true, UseOriginalDate: true, SkipExtensiveSearch: true}})
	if err != nil {
		return rec
	}
	m := res.Metadata
	rec.Text, rec.Title, rec.Description, rec.Language = res.ContentText, m.Title, m.Description, m.Language
	if !m.Date.IsZero() {
		rec.PublishedAt = m.Date
	}
	return rec
}
