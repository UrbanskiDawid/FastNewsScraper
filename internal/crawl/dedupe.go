package crawl

import (
	"log/slog"
	"net/url"
	"strings"

	"exa-crawler/internal/page"
)

// One article, one record. Links are matched by page.Key before they are
// fetched, but a site can show one article under several URLs that no key
// rule can see as the same:
//   - a redirect alias (antaranews: /berita/<id> answers 301 to /video/<id>);
//   - a query the site adds for its own tracking (udn: ?from=…,
//     ?list_ch2_index=…; elmundo: ?activate-overlay=true);
//   - a slug edited after publication (mediapart, cnnbrasil, hurriyet).
//
// After each fetch the worker records the article's identities: the URL
// asked for, the redirect target and its same-site canonical. A later fetch
// that lands on one of them is a duplicate: reported with class duplicate,
// never counted. A canonical only merges when the titles agree too, so a
// site that gives every page one canonical (its homepage, a section)
// cannot fold different articles together.
//
// Some duplicates need no request at all: a link whose key is already an
// identity, and, on a URL template where queries have been shown to be
// noise (dupQueryProof merges), a link whose query-less form is one.

// articleRef is the article first fetched under an identity.
type articleRef struct {
	URL   string `json:"u"`
	Title string `json:"t,omitempty"`
}

// dupQueryProof: merges of a query variant into its query-less article on
// one URL template before queries on that template are treated as noise.
const dupQueryProof = 2

// knownArticle reports the article already fetched that the link u is a
// copy of, without fetching it.
func (w *Worker) knownArticle(u string) (articleRef, bool) {
	if ref, ok := w.articles[page.Key(u)]; ok {
		return ref, true
	}
	if bare, ok := withoutQuery(u); ok && w.noiseQuery[page.Template(u)] >= dupQueryProof {
		if ref, ok := w.articles[page.Key(bare)]; ok {
			return ref, true
		}
	}
	return articleRef{}, false
}

// duplicateOf records the identities of a fetched article (r, status 200,
// asked for as asked) and reports the earlier article it duplicates, if any.
func (w *Worker) duplicateOf(asked string, r *Record, finalURL string) (articleRef, bool) {
	title := normTitle(r.Title)
	ids := []string{page.Key(asked), page.Key(finalURL)}
	var dup articleRef
	found := false
	for _, k := range ids {
		if ref, ok := w.articles[k]; ok && !found {
			dup, found = ref, true
		}
	}
	// Only the page's own <link rel="canonical"> counts here: the og:url and
	// final-URL fallbacks of PickCanonical say nothing new about identity
	// (the final URL is already one of ids).
	canon := ""
	if r.CanonicalSource == "link" {
		canon = w.canonicalKey(r.Canonical)
	}
	if canon != "" && !found {
		// Titles must agree, unless the canonical is the asked URL without
		// its query: then the page itself says the query changes nothing
		// (elmundo ?activate-overlay=true, fetched after the headline was
		// rewritten).
		bare, hadQuery := withoutQuery(asked)
		selfCanon := hadQuery && page.Key(bare) == canon
		if ref, ok := w.articles[canon]; ok && (selfCanon || title != "" && normTitle(ref.Title) == title) {
			dup, found = ref, true
		}
	}
	if found {
		// A query variant of an article fetched without it: evidence that
		// queries on this template do not change the article.
		if bare, ok := withoutQuery(asked); ok && w.articles[page.Key(bare)] == dup {
			w.noiseQuery[page.Template(asked)]++
		}
		for _, k := range ids {
			if _, ok := w.articles[k]; !ok {
				w.articles[k] = dup // the next link to this URL needs no request
			}
		}
		return dup, true
	}
	ref := articleRef{URL: asked, Title: r.Title}
	for _, k := range ids {
		w.articles[k] = ref
	}
	if canon != "" {
		if _, taken := w.articles[canon]; !taken {
			w.articles[canon] = ref
		}
	}
	return articleRef{}, false
}

// canonicalKey is the key of a same-site canonical URL that names an
// article, "" otherwise (none, another site, or the homepage).
func (w *Worker) canonicalKey(canonical string) string {
	if canonical == "" {
		return ""
	}
	u, err := url.Parse(canonical)
	if err != nil || !u.IsAbs() || !page.SameSite(u, w.site.Domain) || strings.Trim(u.Path, "/") == "" {
		return ""
	}
	return page.Key(canonical)
}

// markDuplicate takes the link u (first sighting key k) out of the counts
// and credits the article it duplicates: its sources showed that article.
func (w *Worker) markDuplicate(u string, of articleRef) {
	k, ok := page.Key(u), page.Key(of.URL)
	sg, orig := w.seen[k], w.seen[ok]
	if sg != nil {
		sg.counted = false
	}
	if orig != nil && sg != nil && sg != orig {
		orig.sources++
	}
	if k != ok {
		for _, s := range w.srcs {
			if s.known[k] {
				s.known[ok] = true
			}
		}
	}
	slog.Debug("duplicate article", "site", w.site.Domain, "url", u, "of", of.URL)
}

// withoutQuery returns u without its query string, and whether it had one.
func withoutQuery(u string) (string, bool) {
	p, err := url.Parse(u)
	if err != nil || p.RawQuery == "" {
		return u, false
	}
	p.RawQuery = ""
	return p.String(), true
}

func normTitle(t string) string {
	return strings.ToLower(strings.Join(strings.Fields(t), " "))
}
