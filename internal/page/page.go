// Package page parses HTML: links on listing pages, metadata on articles.
package page

import (
	"bytes"
	"io"
	"net/url"
	"path"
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

// Links returns every distinct http(s) link in body, made absolute against
// base, with the #fragment removed, in page order.
func Links(base string, body []byte, contentType string) []string {
	b, err := url.Parse(base)
	if err != nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	z := html.NewTokenizer(decode(body, contentType))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return out
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			if string(name) != "a" || !hasAttr {
				continue
			}
			for {
				k, v, more := z.TagAttr()
				if string(k) == "href" {
					if u := resolve(b, string(v)); u != "" && !seen[u] {
						seen[u] = true
						out = append(out, u)
					}
				}
				if !more {
					break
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
// articles.
func ArticleLinks(base, domain string, body []byte, contentType string) []string {
	var out []string
	for _, l := range Links(base, body, contentType) {
		u, err := url.Parse(l)
		if err == nil && SameSite(u, domain) && LooksLikeArticle(u) {
			out = append(out, l)
		}
	}
	return out
}
