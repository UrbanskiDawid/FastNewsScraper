package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/xml"
	"io"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

// decode reads body as UTF-8, whatever charset the Content-Type or a
// <meta charset> names (several sites are GBK or Big5).
func decode(body []byte, contentType string) io.Reader {
	r, err := charset.NewReader(bytes.NewReader(body), contentType)
	if err != nil {
		return bytes.NewReader(body)
	}
	return r
}

// link is a link on a page with the longest text it is shown with.
type link struct{ url, text string }

// links returns every distinct http(s) link in an HTML page, absolute and
// without its #fragment, in page order.
func links(base string, body []byte, contentType string) []link {
	b, err := url.Parse(base)
	if err != nil {
		return nil
	}
	var out []link
	idx := map[string]int{}
	cur := -1 // the <a> being read
	var text strings.Builder
	closeA := func() {
		if t := strings.Join(strings.Fields(text.String()), " "); cur >= 0 && len(t) > len(out[cur].text) {
			out[cur].text = t
		}
		cur = -1
		text.Reset()
	}
	z := html.NewTokenizer(decode(body, contentType))
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			closeA()
			return out
		case html.TextToken:
			if cur >= 0 && text.Len() < 1000 {
				text.Write(z.Text())
				text.WriteByte(' ')
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); string(name) == "a" {
				closeA()
			}
		case html.StartTagToken:
			if name, _ := z.TagName(); string(name) == "a" {
				closeA()
				u := resolve(b, attrs(z)["href"])
				if u == "" {
					continue
				}
				i, ok := idx[u]
				if !ok {
					i, idx[u] = len(out), len(out)
					out = append(out, link{url: u})
				}
				cur = i
			}
		}
	}
}

func attrs(z *html.Tokenizer) map[string]string {
	m := map[string]string{}
	for {
		k, v, more := z.TagAttr()
		if len(k) > 0 {
			m[strings.ToLower(string(k))] = string(v)
		}
		if !more {
			return m
		}
	}
}

// resolve makes href absolute against base; "" unless it is http(s).
func resolve(base *url.URL, href string) string {
	href = strings.TrimSpace(href)
	if href == "" || strings.HasPrefix(href, "#") {
		return ""
	}
	u, err := base.Parse(href)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	u.Fragment, u.RawFragment = "", ""
	u.Host = strings.ToLower(u.Host)
	return u.String()
}

// onSite reports whether raw is on domain or one of its subdomains.
func onSite(raw, domain string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := strings.TrimSuffix(u.Hostname(), ".")
	return h == domain || strings.HasSuffix(h, "."+domain)
}

var skipExt = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true, ".svg": true,
	".css": true, ".js": true, ".pdf": true, ".xml": true, ".mp4": true, ".mp3": true, ".zip": true}

// looksLikeArticle is a deliberately simple guess, for homepage links, that
// a URL is an article and not a section, tag or utility page: its path
// carries an id or a date (6+ digits), ends in a long slug (3+ hyphens), or
// ends in an opaque id below a section (bbc /news/articles/c39m1gwwdlgo).
func looksLikeArticle(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Path == "" || u.Path == "/" || skipExt[strings.ToLower(path.Ext(u.Path))] {
		return false
	}
	digits := 0
	for _, c := range u.Path {
		if c >= '0' && c <= '9' {
			digits++
		}
	}
	trimmed := strings.Trim(u.Path, "/")
	last := path.Base(trimmed)
	return digits >= 6 || strings.Count(last, "-") >= 3 ||
		(strings.Contains(trimmed, "/") && opaqueID(strings.TrimSuffix(last, path.Ext(last))))
}

// opaqueID: 10-24 lowercase letters and digits, at least 2 digits and 3
// letters: a generated id, not a word.
func opaqueID(s string) bool {
	if len(s) < 10 || len(s) > 24 {
		return false
	}
	digits, letters := 0, 0
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
			digits++
		case c >= 'a' && c <= 'z':
			letters++
		default:
			return false
		}
	}
	return digits >= 2 && letters >= 3
}

// tracking reports query parameters that only track the click.
func tracking(k string) bool {
	k = strings.ToLower(k)
	for _, p := range []string{"utm_", "at_", "ns_", "mc_", "pk_"} {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	switch k {
	case "ocid", "cmpid", "fbclid", "gclid", "xtor", "ito", "rss", "ref", "ref_src", "spm", "share", "fromrss", "feed", "from":
		return true
	}
	return false
}

// clean drops tracking parameters from a URL.
func clean(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.RawQuery == "" {
		return raw
	}
	q := u.Query()
	for k := range q {
		if tracking(k) {
			q.Del(k)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// key identifies an article across sources: clean, without the scheme and
// a leading "www.".
func key(raw string) string {
	u, err := url.Parse(clean(raw))
	if err != nil {
		return raw
	}
	k := strings.TrimPrefix(strings.ToLower(u.Host), "www.") + u.EscapedPath()
	if u.RawQuery != "" {
		k += "?" + u.RawQuery
	}
	return k
}

// Kinds of XML document.
const (
	docFeed    = "feed"         // RSS or Atom
	docSitemap = "sitemap"      // <urlset>, news sitemaps included
	docIndex   = "sitemapindex" // items are child sitemaps
)

// item is one entry of a feed or sitemap.
type item struct {
	url, title          string
	published, modified time.Time // zoned; zero when absent
}

// parseXML reads a feed, sitemap or sitemap index (gzip and any declared
// charset included). kind is "" when the body is none of them.
func parseXML(base string, body []byte) (kind string, items []item) {
	if len(body) > 2 && body[0] == 0x1f && body[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return "", nil
		}
		body, _ = io.ReadAll(io.LimitReader(zr, 32<<20))
	}
	b, err := url.Parse(base)
	if err != nil {
		return "", nil
	}
	d := xml.NewDecoder(bytes.NewReader(body))
	d.Strict, d.Entity, d.CharsetReader = false, xml.HTMLEntity, charset.NewReaderLabel
	var entry string // the element of one item: item, entry, url or sitemap
	var cur map[string]string
	var text strings.Builder
	for depth := 0; ; {
		tok, err := d.Token()
		if err != nil {
			return kind, items
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			depth++
			text.Reset()
			if kind == "" {
				switch {
				case depth > 2 || name == "html":
					return "", nil
				case name == "rss" || name == "rdf" || name == "feed":
					kind = docFeed
				case name == "urlset":
					kind, entry = docSitemap, "url"
				case name == "sitemapindex":
					kind, entry = docIndex, "sitemap"
				}
				continue
			}
			if kind == docFeed && entry == "" && (name == "item" || name == "entry") {
				entry = name
			}
			switch {
			case name == entry && cur == nil:
				cur = map[string]string{}
			case cur != nil && name == "link": // Atom: <link rel="alternate" href="…"/>
				var rel, href string
				for _, a := range t.Attr {
					switch strings.ToLower(a.Name.Local) {
					case "rel":
						rel = a.Value
					case "href":
						href = a.Value
					}
				}
				if href != "" && (rel == "" || rel == "alternate") && cur["link"] == "" {
					cur["link"] = href
				}
			}
		case xml.CharData:
			if cur != nil {
				text.Write(t)
			}
		case xml.EndElement:
			name := strings.ToLower(t.Name.Local)
			depth--
			if cur == nil {
				continue
			}
			if name == entry {
				if it, ok := makeItem(b, cur); ok {
					items = append(items, it)
				}
				cur = nil
				continue
			}
			if v := strings.TrimSpace(text.String()); v != "" && cur[name] == "" {
				cur[name] = v
			}
			text.Reset()
		}
	}
}

func makeItem(base *url.URL, f map[string]string) (item, bool) {
	link := f["loc"]
	for _, k := range []string{"origlink", "link", "guid"} {
		// A link may be relative (Atom href); a guid is a URL only when it says so.
		if link == "" && f[k] != "" && (k != "guid" || strings.HasPrefix(f[k], "http")) {
			link = f[k]
		}
	}
	u := resolve(base, link)
	if u == "" {
		return item{}, false
	}
	it := item{url: u, title: f["title"]}
	for _, k := range []string{"publication_date", "pubdate", "published", "issued", "date", "created"} {
		if t, ok := parseTime(f[k]); ok {
			it.published = t
			break
		}
	}
	for _, k := range []string{"lastmod", "updated", "modified"} {
		if t, ok := parseTime(f[k]); ok {
			it.modified = t
			break
		}
	}
	return it, true
}

var timeLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05Z0700", "2006-01-02T15:04Z07:00",
	"2006-01-02T15:04:05.999999999Z0700", "2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05 -0700",
	time.RFC1123Z, "Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04 -0700", "2 Jan 2006 15:04:05 -0700",
	"Mon, 2 Jan 2006 15:04:05 Z0700", time.RFC1123, "Mon, 2 Jan 2006 15:04:05 MST", "2 Jan 2006 15:04:05 MST"}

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
		if strings.HasSuffix(l, "MST") {
			if name, _ := t.Zone(); name != "GMT" && name != "UTC" && name != "UT" {
				return time.Time{}, false
			}
		}
		return t, true
	}
	return time.Time{}, false
}

// feedLinks returns the feeds a page names: head from <link rel=alternate
// type=rss|atom> (the publisher's declaration), anchors from <a> links whose
// path names a feed (which may be a page listing feeds).
func feedLinks(base string, body []byte, contentType string) (head, anchors []string) {
	b, err := url.Parse(base)
	if err != nil {
		return nil, nil
	}
	seen := map[string]bool{}
	z := html.NewTokenizer(decode(body, contentType))
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return head, anchors
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		name, _ := z.TagName()
		switch string(name) {
		case "link":
			at := attrs(z)
			typ := strings.ToLower(at["type"])
			if u := resolve(b, at["href"]); u != "" && !seen[u] && strings.Contains(strings.ToLower(at["rel"]), "alternate") &&
				(strings.Contains(typ, "rss") || strings.Contains(typ, "atom")) {
				seen[u] = true
				head = append(head, u)
			}
		case "a":
			if u := resolve(b, attrs(z)["href"]); u != "" && !seen[u] && feedPath(u) {
				seen[u] = true
				anchors = append(anchors, u)
			}
		}
	}
}

// feedPath reports whether a URL names a feed: a path segment such as rss,
// feeds, rss.xml or top-stories-rss.xml, or ?format=rss. A word inside an
// article slug (/rss-chief-bhagwat-…) does not count.
func feedPath(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	for _, seg := range strings.Split(strings.ToLower(u.Path), "/") {
		if strings.Contains(seg, "feedback") || !(strings.Contains(seg, "rss") || strings.Contains(seg, "atom") || strings.Contains(seg, "feed")) {
			continue
		}
		if ext := path.Ext(seg); ext == ".xml" || ext == ".rss" || ext == ".atom" || !strings.Contains(seg, "-") {
			return true
		}
	}
	for _, vs := range u.Query() {
		for _, v := range vs {
			switch strings.ToLower(v) {
			case "rss", "rss2", "atom", "feed":
				return true
			}
		}
	}
	return false
}

// parseRobots reads the Sitemap lines of a robots.txt and the Crawl-delay
// (seconds) of the group for all agents; 0 when there is none.
func parseRobots(body []byte) (sitemaps []string, crawlDelay float64) {
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	star, inAgents := false, false
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#")
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		if k == "user-agent" {
			if !inAgents {
				star = false // a new group starts
			}
			inAgents, star = true, star || v == "*"
			continue
		}
		inAgents = false
		switch k {
		case "sitemap":
			if strings.HasPrefix(v, "http") {
				sitemaps = append(sitemaps, v)
			}
		case "crawl-delay":
			if f, err := strconv.ParseFloat(v, 64); err == nil && star {
				crawlDelay = f
			}
		}
	}
	return sitemaps, crawlDelay
}
