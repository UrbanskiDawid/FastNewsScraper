package main

import (
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Article is what is read from an article page.
type Article struct {
	Canonical     string            `json:"canonical,omitempty"`
	Title         string            `json:"title,omitempty"`
	Description   string            `json:"description,omitempty"`
	H1            string            `json:"h1,omitempty"`
	PublishedAt   time.Time         `json:"published_at,omitzero"`
	PublishedFrom string            `json:"published_from,omitempty"` // jsonld, meta, feed or time
	ModifiedAt    time.Time         `json:"modified_at,omitzero"`
	Social        map[string]string `json:"social,omitempty"` // Open Graph (og:*, article:*) and Twitter card tags
	Text          string            `json:"text,omitempty"`   // main text, paragraphs separated by a blank line
}

var (
	ldPublished = regexp.MustCompile(`"(?:datePublished|uploadDate|dateCreated)"\s*:\s*"([^"]{8,40})"`)
	ldModified  = regexp.MustCompile(`"dateModified"\s*:\s*"([^"]{8,40})"`)
	ldBody      = regexp.MustCompile(`"articleBody"\s*:\s*("(?:[^"\\]|\\.)*")`)
	jsonText    = regexp.MustCompile(`"(?:articleBody|content|text|body)"\s*:\s*("(?:[^"\\]|\\.)*")`)
	tags        = regexp.MustCompile(`<[^>]*>`)
)

// parseArticle reads an article page in one HTML parse. The feed's publish
// and modified times (zero if none) are candidates too. Only zoned times
// count, and none later than fetched + 10 min (a zone bug on the page).
func parseArticle(body []byte, contentType, finalURL string, feedPub, feedMod, fetched time.Time) Article {
	a := Article{Canonical: clean(finalURL)}
	doc, err := html.Parse(decode(body, contentType))
	if err != nil {
		return a
	}
	var docTitle, canonical, ld, scripts string
	var metaPub, metaMod, timePub []string
	walk(doc, func(n *html.Node) {
		switch n.DataAtom {
		case atom.Title:
			if docTitle == "" {
				docTitle = textOf(n)
			}
		case atom.H1:
			if a.H1 == "" {
				a.H1 = textOf(n)
			}
		case atom.Link:
			if canonical == "" && slices.Contains(strings.Fields(strings.ToLower(attr(n, "rel"))), "canonical") {
				canonical = attr(n, "href")
			}
		case atom.Script:
			if n.FirstChild != nil && attr(n, "src") == "" {
				scripts += n.FirstChild.Data + "\n"
				if strings.Contains(strings.ToLower(attr(n, "type")), "ld+json") {
					ld += n.FirstChild.Data + "\n"
				}
			}
		case atom.Time:
			if v := attr(n, "datetime"); v != "" {
				if strings.EqualFold(attr(n, "itemprop"), "datePublished") || hasAttr(n, "pubdate") {
					timePub = slices.Insert(timePub, 0, v)
				} else {
					timePub = append(timePub, v)
				}
			}
		case atom.Meta:
			k := strings.ToLower(strings.TrimSpace(firstOf(attr(n, "property"), attr(n, "name"), attr(n, "itemprop"))))
			v := strings.TrimSpace(attr(n, "content"))
			if k == "" || v == "" {
				return
			}
			switch {
			case publishedKey(k):
				metaPub = append(metaPub, v)
			case modifiedKey(k):
				metaMod = append(metaMod, v)
			}
			switch {
			case strings.HasPrefix(k, "og:") || strings.HasPrefix(k, "article:") || strings.HasPrefix(k, "twitter:"):
				if a.Social == nil {
					a.Social = map[string]string{}
				}
				if _, ok := a.Social[k]; !ok {
					a.Social[k] = v
				}
			case k == "description" && a.Description == "":
				a.Description = v
			}
		}
	})
	a.Title = firstOf(a.Social["og:title"], docTitle, a.H1)
	a.Description = firstOf(a.Description, a.Social["og:description"])
	base, _ := url.Parse(finalURL)
	for _, c := range []string{canonical, a.Social["og:url"]} {
		if u := resolveCanonical(base, c); u != "" {
			a.Canonical = u
			break
		}
	}

	ok := func(t time.Time) bool { return t.Year() >= 2000 && !t.After(fetched.Add(10*time.Minute)) }
	for _, c := range []struct {
		from string
		t    time.Time
	}{{"jsonld", firstTime(submatches(ldPublished, ld), ok)}, {"meta", firstTime(metaPub, ok)}, {"feed", feedPub}, {"time", firstTime(timePub, ok)}} {
		if !c.t.IsZero() && ok(c.t) {
			a.PublishedAt, a.PublishedFrom = c.t, c.from
			break
		}
	}
	if a.ModifiedAt = firstTime(append(submatches(ldModified, ld), metaMod...), ok); a.ModifiedAt.IsZero() && !feedMod.IsZero() && ok(feedMod) {
		a.ModifiedAt = feedMod
	}
	a.Text = mainText(doc, ld, scripts)
	return a
}

// firstTime is the first of values that parses as a zoned time and passes
// ok; zero if none does.
func firstTime(values []string, ok func(time.Time) bool) time.Time {
	for _, v := range values {
		if t, parsed := parseTime(v); parsed && ok(t) {
			return t
		}
	}
	return time.Time{}
}

// publishedKey and modifiedKey match <meta> names loosely: sites invent
// their own (article:published_time, pubdate, publishdate, og:updated_time).
func publishedKey(k string) bool {
	switch k {
	case "date", "dc.date", "dc.date.issued", "dcterms.issued", "dcterms.created", "sailthru.date":
		return true
	}
	return strings.Contains(k, "publish") || strings.Contains(k, "pubdate") || strings.Contains(k, "pub_date")
}

func modifiedKey(k string) bool {
	return strings.Contains(k, "modified") || strings.Contains(k, "updated") || strings.Contains(k, "lastmod")
}

// resolveCanonical is href made absolute against base, or "" when it is
// not usable: empty, not http(s), or a bare site root (a site bug).
func resolveCanonical(base *url.URL, href string) string {
	if base == nil || strings.TrimSpace(href) == "" {
		return ""
	}
	u := resolve(base, href)
	if p, err := url.Parse(u); u == "" || err != nil || (strings.Trim(p.Path, "/") == "" && p.RawQuery == "") {
		return ""
	}
	return u
}

// dropTags never hold article text.
var dropTags = map[atom.Atom]bool{atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true,
	atom.Nav: true, atom.Header: true, atom.Footer: true, atom.Aside: true, atom.Form: true, atom.Button: true,
	atom.Iframe: true, atom.Svg: true, atom.Figure: true, atom.Select: true}

// mainText is the article body: JSON-LD articleBody when the page has one,
// else the paragraphs of the element that holds the most paragraph text
// (each <p> scores its parent fully and its grandparent half), page chrome
// left out. "" when nothing reads as body text.
func mainText(doc *html.Node, ld, scripts string) string {
	if m := ldBody.FindStringSubmatch(ld); m != nil {
		var s string
		if json.Unmarshal([]byte(m[1]), &s) == nil {
			if s = strings.TrimSpace(html.UnescapeString(tags.ReplaceAllString(s, " "))); utf8.RuneCountInString(s) >= 80 {
				return s
			}
		}
	}
	prune(doc)
	scores := map[*html.Node]float64{}
	walk(doc, func(n *html.Node) {
		if n.DataAtom != atom.P {
			return
		}
		if l := utf8.RuneCountInString(textOf(n)); l >= 25 && n.Parent != nil {
			s := 1 + float64(min(l, 1000))/100
			scores[n.Parent] += s
			if g := n.Parent.Parent; g != nil {
				scores[g] += s / 2
			}
		}
	})
	var best *html.Node
	walk(doc, func(n *html.Node) { // in page order: the first of equals wins
		if scores[n] > scores[best] {
			best = n
		}
	})
	var paras []string
	if best != nil {
		walk(best, func(n *html.Node) {
			if n.DataAtom == atom.P || n.DataAtom == atom.H2 {
				if t := textOf(n); t != "" {
					paras = append(paras, t)
				}
			}
		})
	}
	if utf8.RuneCountInString(strings.Join(paras, "")) < 80 {
		paras = scriptParas(scripts)
	}
	text := strings.Join(paras, "\n\n")
	if utf8.RuneCountInString(text) < 80 {
		return ""
	}
	if len(text) > maxText {
		text = strings.ToValidUTF8(text[:maxText], "")
	}
	return text
}

const maxText = 200 << 10 // bytes of main text kept

// scriptParas is the text of a page rendered in the browser, which is only
// in its scripts' JSON (chosun's Arc state): the prose strings stored under
// text keys, in page order.
func scriptParas(scripts string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range jsonText.FindAllStringSubmatch(scripts, -1) {
		var v string
		if json.Unmarshal([]byte(m[1]), &v) != nil {
			continue
		}
		v = strings.Join(strings.Fields(html.UnescapeString(tags.ReplaceAllString(v, " "))), " ")
		if utf8.RuneCountInString(v) >= 25 && !seen[v] && prose(v) {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// prose: mostly letters, in any script; not a URL or code.
func prose(s string) bool {
	if strings.HasPrefix(s, "http") || strings.Count(s, ";") > 3 {
		return false
	}
	letters := 0
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsSpace(r) {
			letters++
		}
	}
	return float64(letters) > 0.75*float64(utf8.RuneCountInString(s))
}

// prune removes page chrome and comments from the tree.
func prune(n *html.Node) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == html.CommentNode || dropTags[c.DataAtom] {
			n.RemoveChild(c)
		} else {
			prune(c)
		}
		c = next
	}
}

func walk(n *html.Node, f func(*html.Node)) {
	if n.Type == html.ElementNode {
		f(n)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walk(c, f)
	}
}

// textOf is the text under n, whitespace collapsed.
func textOf(n *html.Node) string {
	var b strings.Builder
	var rec func(*html.Node)
	rec = func(c *html.Node) {
		if c.Type == html.TextNode {
			b.WriteString(c.Data)
			b.WriteByte(' ')
		}
		if c.DataAtom == atom.Script || c.DataAtom == atom.Style {
			return
		}
		for d := c.FirstChild; d != nil; d = d.NextSibling {
			rec(d)
		}
	}
	rec(n)
	return strings.Join(strings.Fields(b.String()), " ")
}

func attr(n *html.Node, k string) string {
	for _, a := range n.Attr {
		if a.Key == k {
			return a.Val
		}
	}
	return ""
}

func hasAttr(n *html.Node, k string) bool {
	return slices.ContainsFunc(n.Attr, func(a html.Attribute) bool { return a.Key == k })
}

// firstOf is the first non-empty string.
func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

func submatches(re *regexp.Regexp, s string) []string {
	var out []string
	for _, m := range re.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}
