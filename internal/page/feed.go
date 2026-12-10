package page

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/xml"
	"io"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

// Item is one entry of a feed or sitemap (or, in a sitemap index, one
// child sitemap).
type Item struct {
	URL          string
	Title        string
	Published    time.Time // zoned publish time; zero when absent or unusable
	PublishedRaw string    // as written
	Modified     time.Time // zoned last-modified time (Atom updated, sitemap lastmod)
}

// Kinds of XML document (Doc.Kind).
const (
	DocFeed    = "feed"         // RSS 2.0, RSS 1.0 (RDF) or Atom
	DocSitemap = "sitemap"      // <urlset>, news sitemaps included
	DocIndex   = "sitemapindex" // <sitemapindex>: Items are child sitemaps
)

// Doc is a parsed feed or sitemap. Kind is "" when the body is neither.
type Doc struct {
	Kind  string
	Items []Item
}

// maxXMLBody bounds an unpacked gzip sitemap.
const maxXMLBody = 32 << 20

// ParseXML reads a feed, sitemap or sitemap index. Item URLs are made
// absolute against base. Gzip bodies are unpacked; any charset the
// document declares is decoded.
func ParseXML(base string, body []byte) Doc {
	if len(body) > 2 && body[0] == 0x1f && body[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return Doc{}
		}
		body, _ = io.ReadAll(io.LimitReader(zr, maxXMLBody))
	}
	b, err := url.Parse(base)
	if err != nil {
		return Doc{}
	}
	d := xml.NewDecoder(bytes.NewReader(body))
	d.Strict = false
	d.Entity = xml.HTMLEntity
	d.CharsetReader = charset.NewReaderLabel

	var doc Doc
	var entry string // the element that delimits one item: item, entry, url, sitemap
	var cur map[string]string
	var text strings.Builder
	depth := 0
	for {
		tok, err := d.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			depth++
			text.Reset()
			if doc.Kind == "" {
				if depth > 2 {
					return Doc{} // the root was not a feed or sitemap
				}
				switch name {
				case "rss", "rdf", "feed":
					doc.Kind = DocFeed
				case "urlset":
					doc.Kind, entry = DocSitemap, "url"
				case "sitemapindex":
					doc.Kind, entry = DocIndex, "sitemap"
				case "html":
					return Doc{}
				}
				continue
			}
			if doc.Kind == DocFeed && entry == "" && (name == "item" || name == "entry") {
				entry = name
			}
			if name == entry && cur == nil {
				cur = map[string]string{}
				continue
			}
			if cur != nil && name == "link" {
				// Atom: <link rel="alternate" href="…"/>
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
			if cur != nil && name == "guid" {
				for _, a := range t.Attr {
					if strings.EqualFold(a.Name.Local, "isPermaLink") && a.Value == "false" {
						cur["guid-not-link"] = "1"
					}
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
					doc.Items = append(doc.Items, it)
				}
				cur = nil
				continue
			}
			if v := strings.TrimSpace(text.String()); v != "" {
				if _, dup := cur[name]; !dup {
					cur[name] = v
				}
			}
			text.Reset()
		}
	}
	return doc
}

// makeItem turns the fields of one entry into an Item.
func makeItem(base *url.URL, f map[string]string) (Item, bool) {
	link := f["origlink"] // feedburner keeps the publisher's URL here
	if link == "" {
		link = f["loc"]
	}
	if link == "" {
		link = f["link"]
	}
	if link == "" && f["guid-not-link"] == "" && strings.HasPrefix(f["guid"], "http") {
		link = f["guid"]
	}
	u := resolve(base, link)
	if u == "" {
		return Item{}, false
	}
	it := Item{URL: u, Title: f["title"]}
	for _, k := range []string{"publication_date", "pubdate", "published", "issued", "date", "created"} {
		if v := f[k]; v != "" {
			it.PublishedRaw = v
			it.Published, _ = ParseFeedTime(v)
			break
		}
	}
	for _, k := range []string{"lastmod", "updated", "modified"} {
		if v := f[k]; v != "" {
			it.Modified, _ = ParseFeedTime(v)
			break
		}
	}
	return it, true
}

var feedLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05Z0700", "2006-01-02T15:04Z07:00",
	"2006-01-02T15:04:05.999999999Z0700", "2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05 -0700",
	time.RFC1123Z, "Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04 -0700", "2 Jan 2006 15:04:05 -0700",
	"Mon,2 Jan 2006 15:04:05 -0700", time.RFC1123, "Mon, 2 Jan 2006 15:04:05 MST", "Mon, 2 Jan 2006 15:04 MST",
	"2 Jan 2006 15:04:05 MST"}

// ParseFeedTime reads a feed or sitemap time. Only times with a real zone
// are accepted: a numeric offset, Z, or GMT/UTC by name (other zone names
// are ambiguous: CST is China or US Central).
func ParseFeedTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, l := range feedLayouts {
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

// FeedLinks returns the feeds a page links to: head lists those in
// <link rel="alternate" type="application/rss+xml|atom+xml">, the
// publisher's own declaration; anchors lists <a> links whose path names a
// feed (rss, feed, atom), which may also be a page listing feeds.
func FeedLinks(base string, body []byte, contentType string) (head, anchors []string) {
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
			if strings.Contains(strings.ToLower(at["rel"]), "alternate") &&
				(strings.Contains(typ, "rss") || strings.Contains(typ, "atom")) {
				if u := resolve(b, at["href"]); u != "" && !seen[u] {
					seen[u] = true
					head = append(head, u)
				}
			}
		case "a":
			at := attrs(z)
			u := resolve(b, at["href"])
			if u == "" || seen[u] {
				continue
			}
			pu, err := url.Parse(u)
			if err != nil {
				continue
			}
			p := strings.ToLower(pu.Path + "?" + pu.RawQuery)
			if strings.Contains(p, "feedback") {
				continue
			}
			if strings.Contains(p, "rss") || strings.Contains(p, "atom") || strings.Contains(p, "/feed") {
				seen[u] = true
				anchors = append(anchors, u)
			}
		}
	}
}

// utilityWords mark section-looking links that list no news.
var utilityWords = []string{"login", "logout", "signin", "signup", "register", "account", "subscribe", "about",
	"contact", "privacy", "terms", "cookie", "help", "faq", "search", "advert", "careers", "jobs", "newsletter",
	"app", "apps", "download", "shop", "store", "games", "weather", "horoscope", "podcast", "radio", "tv", "live",
	"video", "videos", "photo", "photos", "gallery", "rss", "feed", "feedback", "sitemap", "author", "authors", "tag", "tags"}

// SectionLinks returns same-site links that look like section pages (a
// short path that is not an article and no utility page), in page order.
// Navigation comes first in most pages, so the first ones are the main
// sections.
func SectionLinks(base, domain string, body []byte, contentType string) []string {
	var out []string
	seen := map[string]bool{}
	for _, l := range Links(base, body, contentType) {
		u, err := url.Parse(l)
		if err != nil || !SameSite(u, domain) || u.RawQuery != "" || LooksLikeArticle(u) {
			continue
		}
		p := strings.Trim(strings.ToLower(u.Path), "/")
		if p == "" || strings.Count(p, "/") > 1 || skipExt[path.Ext(p)] {
			continue
		}
		if slices.ContainsFunc(strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '-' || r == '_' || r == '.' }),
			func(w string) bool { return slices.Contains(utilityWords, w) }) {
			continue
		}
		k := Key(l)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, l)
	}
	return out
}

// ParseRobots reads the Sitemap lines of a robots.txt and the Crawl-delay
// (seconds) of the group for all agents ("*"); 0 when there is none.
func ParseRobots(body []byte) (sitemaps []string, crawlDelay float64) {
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	star, inAgents := false, false
	for sc.Scan() {
		line := sc.Text()
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		switch k {
		case "user-agent":
			if !inAgents {
				star = false // a new group starts
			}
			inAgents = true
			if v == "*" {
				star = true
			}
			continue
		case "sitemap":
			if strings.HasPrefix(v, "http") {
				sitemaps = append(sitemaps, v)
			}
		case "crawl-delay":
			if f, err := strconv.ParseFloat(v, 64); err == nil && star {
				crawlDelay = f
			}
		}
		inAgents = false
	}
	return sitemaps, crawlDelay
}

// trackingParam reports query parameters that only track the click (the
// same article is linked with and without them).
func trackingParam(k string) bool {
	k = strings.ToLower(k)
	for _, p := range []string{"utm_", "at_", "ns_", "mc_", "pk_"} {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	switch k {
	case "ocid", "cmpid", "fbclid", "gclid", "xtor", "ito", "rss", "ref", "ref_src", "spm", "share", "fromrss", "feed":
		return true
	}
	return false
}

// Clean drops tracking parameters from a URL (BBC's feed adds
// ?at_medium=RSS&at_campaign=rss to every link).
func Clean(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.RawQuery == "" {
		return raw
	}
	q := u.Query()
	for k := range q {
		if trackingParam(k) {
			q.Del(k)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// Key identifies an article across sources: Clean, without the scheme and
// a leading "www.", so http/https and www/bare copies of a link are the
// same article.
func Key(raw string) string {
	u, err := url.Parse(Clean(raw))
	if err != nil {
		return raw
	}
	h := strings.TrimPrefix(strings.ToLower(u.Host), "www.")
	k := h + u.EscapedPath()
	if u.RawQuery != "" {
		k += "?" + u.RawQuery
	}
	return k
}
