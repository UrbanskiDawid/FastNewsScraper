// Package page parses HTML: links on listing pages, metadata on articles.
package page

import (
	"bytes"
	"io"
	"net/url"
	"path"
	"regexp"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

// decode returns a UTF-8 reader for body, using the Content-Type header and
// <meta charset> (several sites in the list are GBK/Big5).
func decode(body []byte, contentType string) io.Reader {
	r, err := charset.NewReader(bytes.NewReader(body), contentType)
	if err != nil {
		return bytes.NewReader(body)
	}
	return r
}

// Link is a link on a page and the longest text it is shown with (anchor
// text, image alt text included), whitespace collapsed.
type Link struct {
	URL  string
	Text string
}

// maxAnchorText bounds the text kept per link.
const maxAnchorText = 300

// Links returns every distinct http(s) link in body, made absolute against
// base, with the #fragment removed, in page order.
func Links(base string, body []byte, contentType string) []string {
	ls := LinksText(base, body, contentType)
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = l.URL
	}
	return out
}

// LinksText is Links with each link's text: of all the anchors pointing to
// a URL, the longest text wins (a teaser image and its headline often link
// to the same article).
func LinksText(base string, body []byte, contentType string) []Link {
	b, err := url.Parse(base)
	if err != nil {
		return nil
	}
	var out []Link
	idx := map[string]int{}
	cur, open := -1, false // the <a> being read
	var text strings.Builder
	closeA := func() {
		if open && cur >= 0 {
			t := strings.Join(strings.Fields(text.String()), " ")
			if r := []rune(t); len(r) > maxAnchorText {
				t = string(r[:maxAnchorText])
			}
			if len(t) > len(out[cur].Text) {
				out[cur].Text = t
			}
		}
		open, cur = false, -1
		text.Reset()
	}
	skip := 0
	z := html.NewTokenizer(decode(body, contentType))
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			closeA()
			return out
		case html.TextToken:
			if open && skip == 0 && text.Len() < 4*maxAnchorText {
				text.Write(z.Text())
				text.WriteByte(' ')
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			switch string(name) {
			case "a":
				closeA()
			case "script", "style":
				skip = max(0, skip-1)
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			switch string(name) {
			case "script", "style":
				if tt == html.StartTagToken {
					skip++
				}
			case "a":
				closeA() // <a> cannot nest: a new one ends the last
				if !hasAttr {
					continue
				}
				at := attrs(z)
				u := resolve(b, at["href"])
				if u == "" {
					continue
				}
				i, ok := idx[u]
				if !ok {
					i = len(out)
					idx[u] = i
					out = append(out, Link{URL: u})
				}
				cur, open = i, tt == html.StartTagToken
			case "img":
				if open && hasAttr {
					if alt := attrs(z)["alt"]; alt != "" {
						text.WriteString(alt)
						text.WriteByte(' ')
					}
				}
			}
		}
	}
}

func resolve(base *url.URL, href string) string {
	href = strings.TrimSpace(href)
	if href == "" || strings.HasPrefix(href, "#") {
		return ""
	}
	u, err := base.Parse(href)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	u.Fragment = ""
	u.RawFragment = ""
	u.Host = strings.ToLower(u.Host)
	return u.String()
}

// SameSite reports whether u is on domain or one of its subdomains.
func SameSite(u *url.URL, domain string) bool {
	h := strings.TrimSuffix(u.Hostname(), ".")
	return h == domain || strings.HasSuffix(h, "."+domain)
}

var skipExt = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true, ".svg": true,
	".ico": true, ".css": true, ".js": true, ".pdf": true, ".xml": true, ".mp4": true,
	".mp3": true, ".zip": true, ".apk": true,
}

// LooksLikeArticle is a first, deliberately simple guess at whether a URL is
// an article and not a section, tag or utility page: the path carries an
// id or date (6+ digits in total), ends in a long slug (3+ hyphens), or
// ends in an opaque id below a section (see opaqueID).
func LooksLikeArticle(u *url.URL) bool {
	p := u.Path
	if p == "" || p == "/" || skipExt[strings.ToLower(path.Ext(p))] {
		return false
	}
	if queryID(u.Query()) {
		return true
	}
	digits := 0
	for _, c := range p {
		if c >= '0' && c <= '9' {
			digits++
		}
	}
	if digits >= 6 {
		return true
	}
	trimmed := strings.Trim(p, "/")
	last := path.Base(trimmed)
	if strings.Count(last, "-") >= 3 {
		return true
	}
	return strings.Contains(trimmed, "/") && opaqueID(strings.TrimSuffix(last, path.Ext(last)))
}

// articleIDKey matches query keys that name an article's id: NewsID (old
// youm7 /News.asp?NewsID=121354), article_id, storyId, postid, contentid,
// docid. A bare "id" stays out: listings and widgets use it as well.
var articleIDKey = regexp.MustCompile(`^(news|article|story|post|content|doc)_?id$`)

// queryID reports whether the query carries an article id: a key
// articleIDKey matches, with a value of 5+ digits and nothing else.
func queryID(q url.Values) bool {
	for k, vs := range q {
		if !articleIDKey.MatchString(strings.ToLower(k)) {
			continue
		}
		for _, v := range vs {
			if len(v) >= 5 && strings.Trim(v, "0123456789") == "" {
				return true
			}
		}
	}
	return false
}

// opaqueID reports whether s looks like a generated id rather than a word:
// 10-24 lowercase letters and digits, at least 2 of each kind (3 letters).
// BBC: /news/articles/c39m1gwwdlgo. Short codes (BBC /audio/play/p0prl521)
// and CamelCase routes (ProcessLogout) stay out.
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

// ArticleLinks returns the links in body that are on domain and look like
// articles, with their text.
func ArticleLinks(base, domain string, body []byte, contentType string) []Link {
	var out []Link
	for _, l := range LinksText(base, body, contentType) {
		u, err := url.Parse(l.URL)
		if err == nil && SameSite(u, domain) && LooksLikeArticle(u) {
			out = append(out, l)
		}
	}
	return out
}
