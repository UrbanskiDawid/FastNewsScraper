package main

import (
	"net/url"
	"path"
	"strings"

	"github.com/PuerkitoBio/purell"
)

// URLs: what is on a site, what looks like an article, and the key that
// identifies a link across sources and URL variants.

// resolve makes href absolute against base; "" unless it is http(s).
func resolve(base *url.URL, href string) string {
	u, err := base.Parse(strings.TrimSpace(href))
	if err != nil || href == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	u.Fragment, u.Host = "", strings.ToLower(u.Host)
	return u.String()
}

// onSite reports whether raw is on domain or one of its subdomains.
func onSite(raw, domain string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	return h == domain || strings.HasSuffix(h, "."+domain)
}

// hostOf is raw's host (and port), lower case; "" if it does not parse.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

var fileExt = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true, ".svg": true,
	".css": true, ".js": true, ".pdf": true, ".xml": true, ".mp4": true, ".mp3": true, ".zip": true}

// looksLikeArticle is a deliberately simple guess, for a page's links, that
// a URL is an article and not a section or utility page: its path carries
// an id or a date (6+ digits) or ends in a long slug (3+ hyphens), and it
// is not a file such as an image.
func looksLikeArticle(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || fileExt[strings.ToLower(path.Ext(u.Path))] {
		return false
	}
	digits := 0
	for _, c := range u.Path {
		if c >= '0' && c <= '9' {
			digits++
		}
	}
	return digits >= 6 || strings.Count(path.Base(u.Path), "-") >= 3
}

// key identifies a link across URL variants: the URL normalised by purell
// (lowercase host, no "www.", fragment or trailing slash; sorted query),
// without its scheme.
func key(raw string) string {
	k, err := purell.NormalizeURLString(raw, purell.FlagsUsuallySafeGreedy|purell.FlagRemoveWWW|
		purell.FlagRemoveFragment|purell.FlagSortQuery)
	if err != nil {
		return raw
	}
	_, k, _ = strings.Cut(k, "://")
	return k
}
