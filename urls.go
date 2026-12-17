package main

import (
	"net/url"
	"path"
	"strings"

	"github.com/PuerkitoBio/purell"
)

// URLs: what is on a site, what looks like an article, and the key that
// identifies an article across sources and URL variants.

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

// key identifies an article across sources and URL variants: the URL
// without tracking parameters, normalised by purell (lowercase host, no
// default port, dot segments, fragment, "www." or trailing slash; sorted
// query), and without its scheme.
func key(raw string) string {
	k, err := purell.NormalizeURLString(clean(raw), purell.FlagsUsuallySafeGreedy|purell.FlagRemoveWWW|
		purell.FlagRemoveFragment|purell.FlagRemoveDuplicateSlashes|purell.FlagSortQuery)
	if err != nil {
		return raw
	}
	_, k, _ = strings.Cut(k, "://")
	return k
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

// hostOf is u's host (and port), lower case; "" if u does not parse.
func hostOf(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return strings.ToLower(p.Host)
}
