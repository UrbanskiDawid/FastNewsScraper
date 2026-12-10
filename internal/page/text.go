package page

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// MainText returns the article's main text: its paragraphs, separated by a
// blank line, with page chrome (navigation, header, footer, related links,
// share buttons, comments) left out. It returns "" when nothing reads as
// body text. No rule is specific to a site:
//
//  1. Chrome is removed: script/style/nav/header/footer/aside/form/…, and
//     elements whose class or id names chrome (comment, related, share,
//     footer, sidebar, recommend, …).
//  2. The container is the element marked itemprop="articleBody" if there
//     is one; else the <article> with the most text; else the element that
//     collects the most paragraph text (readability scoring: each paragraph
//     scores its parent fully and its grandparent half, a class or id that
//     names content (article, content, story, body, text, …) adds to it).
//  3. From the container, each block of text becomes a paragraph; blocks
//     that are mostly link text are dropped.
//  4. A page rendered in the browser has no body text in its HTML, only
//     in a JSON blob in a <script> (JSON-LD articleBody, or the app's
//     state: chosun's Arc XP Fusion.globalContent). When step 3 finds too
//     little, the long prose strings stored under articleBody / content /
//     text / body keys in the page's scripts are used, in page order.
func MainText(body []byte, contentType string) string {
	doc, err := html.Parse(decode(body, contentType))
	if err != nil {
		return ""
	}
	scripts := scriptTexts(doc)
	prune(doc)
	var paras []string
	if root := container(doc); root != nil {
		collectBlocks(root, &paras)
	}
	out := strings.Join(paras, "\n\n")
	if utf8.RuneCountInString(out) < minMainText {
		out = strings.Join(jsonParas(scripts), "\n\n")
	}
	if utf8.RuneCountInString(out) < minMainText {
		return ""
	}
	if len(out) > maxMainText {
		out = out[:maxMainText]
		for !utf8.ValidString(out) {
			out = out[:len(out)-1]
		}
	}
	return out
}

const (
	// minMainText: less than this is a teaser or a listing, not body text.
	minMainText = 80
	// maxMainText caps the stored text (bytes).
	maxMainText = 200 << 10
	// minPara: a paragraph shorter than this scores nothing (captions, labels).
	minPara = 25
)

// dropTags never hold article text.
var dropTags = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true,
	atom.Nav: true, atom.Header: true, atom.Footer: true, atom.Aside: true,
	atom.Form: true, atom.Button: true, atom.Select: true, atom.Iframe: true,
	atom.Svg: true, atom.Object: true, atom.Embed: true, atom.Menu: true,
	atom.Figure: true, atom.Dialog: true,
}

var (
	// chrome names a class or id of page chrome. Matched against "class id".
	chrome = regexp.MustCompile(`(?i)\b(?:[\w-]*[-_])?(?:comment|comments|related|share|sharing|social|footer|sidebar|side-bar|recommend|recommended|promo|advert|ads?|banner|breadcrumbs?|newsletter|subscribe|popup|modal|cookie|tags|tag-list|byline-share|more-stories|read-more|outbrain|taboola|disqus|navbar|menu|masthead)(?:[-_][\w-]*)?\b`)
	// content names a class or id of an article body.
	content = regexp.MustCompile(`(?i)(?:article|content|story|body|text|post|entry|main|detail|news[-_]?txt|zw|artibody|cont)`)
)

// prune removes chrome from the tree, in place.
func prune(n *html.Node) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == html.CommentNode || (c.Type == html.ElementNode && isChrome(c)) {
			n.RemoveChild(c)
		} else {
			prune(c)
		}
		c = next
	}
}

func isChrome(n *html.Node) bool {
	if dropTags[n.DataAtom] {
		return true
	}
	if attr(n, "hidden") != "" || strings.EqualFold(attr(n, "aria-hidden"), "true") {
		return true
	}
	if strings.EqualFold(attr(n, "itemprop"), "articleBody") {
		return false
	}
	ci := attr(n, "class") + " " + attr(n, "id")
	if strings.TrimSpace(ci) == "" || n.DataAtom == atom.Body || n.DataAtom == atom.Html || n.DataAtom == atom.Article {
		return false
	}
	return chrome.MatchString(ci) && !content.MatchString(ci)
}

// container picks the element that holds the article text.
func container(doc *html.Node) *html.Node {
	var body, marked, bestArticle *html.Node
	bestArticleLen := 0
	walk(doc, func(n *html.Node) {
		switch {
		case n.DataAtom == atom.Body && body == nil:
			body = n
		case marked == nil && strings.EqualFold(attr(n, "itemprop"), "articleBody"):
			marked = n
		case n.DataAtom == atom.Article:
			if l := textLen(n); l > bestArticleLen {
				bestArticle, bestArticleLen = n, l
			}
		}
	})
	if marked != nil && textLen(marked) >= minMainText {
		return marked
	}
	// An <article> wins only when it holds paragraphs of its own: listing
	// pages wrap every teaser in one.
	if bestArticle != nil && paraTextLen(bestArticle) >= minMainText {
		return bestArticle
	}
	if body == nil {
		body = doc
	}
	scores := map[*html.Node]float64{}
	walk(body, func(n *html.Node) {
		if n.Type != html.ElementNode || !paragraphLike(n) {
			return
		}
		l := ownTextLen(n)
		if l < minPara {
			return
		}
		s := 1 + float64(min(l, 1000))/100
		if p := n.Parent; p != nil {
			scores[p] += s
			if g := p.Parent; g != nil {
				scores[g] += s / 2
			}
		}
	})
	var best *html.Node
	bestScore := 0.0
	for n, s := range scores {
		if content.MatchString(attr(n, "class") + " " + attr(n, "id")) {
			s *= 1.25
		}
		s *= 1 - linkDensity(n)
		if s > bestScore {
			best, bestScore = n, s
		}
	}
	if best == nil {
		return body
	}
	return best
}

// paragraphLike: elements that hold a paragraph of text.
func paragraphLike(n *html.Node) bool {
	switch n.DataAtom {
	case atom.P, atom.Pre, atom.Blockquote, atom.Li, atom.H2, atom.H3, atom.Td:
		return true
	case atom.Div, atom.Section:
		// a <div> used as a paragraph: text of its own, no block children
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode && blockTags[c.Data] && c.DataAtom != atom.Br {
				return false
			}
		}
		return true
	}
	return false
}

// collectBlocks appends each block of text under n as one paragraph.
func collectBlocks(n *html.Node, out *[]string) {
	var cur, links strings.Builder
	flush := func() {
		t := strings.Join(strings.Fields(cur.String()), " ")
		lt := utf8.RuneCountInString(strings.Join(strings.Fields(links.String()), " "))
		cur.Reset()
		links.Reset()
		n := utf8.RuneCountInString(t)
		if n == 0 || (lt > 0 && float64(lt)/float64(n) > 0.5) {
			return
		}
		*out = append(*out, t)
	}
	var rec func(*html.Node, bool)
	rec = func(n *html.Node, inLink bool) {
		switch n.Type {
		case html.TextNode:
			cur.WriteString(n.Data)
			if inLink {
				links.WriteString(n.Data)
			}
			return
		case html.ElementNode:
			if n.DataAtom == atom.Br {
				flush()
				return
			}
		}
		block := n.Type == html.ElementNode && blockTags[n.Data]
		if block {
			flush()
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			rec(c, inLink || n.DataAtom == atom.A)
		}
		if block {
			flush()
		}
	}
	rec(n, false)
	flush()
}

func walk(n *html.Node, f func(*html.Node)) {
	f(n)
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walk(c, f)
	}
}

// textLen counts the runes of text under n, whitespace collapsed.
func textLen(n *html.Node) int {
	l := 0
	walk(n, func(c *html.Node) {
		if c.Type == html.TextNode {
			l += utf8.RuneCountInString(strings.Join(strings.Fields(c.Data), " "))
		}
	})
	return l
}

// ownTextLen counts the text of n outside links, its descendants included.
func ownTextLen(n *html.Node) int {
	l := 0
	var rec func(*html.Node)
	rec = func(c *html.Node) {
		if c.DataAtom == atom.A {
			return
		}
		if c.Type == html.TextNode {
			l += utf8.RuneCountInString(strings.Join(strings.Fields(c.Data), " "))
		}
		for d := c.FirstChild; d != nil; d = d.NextSibling {
			rec(d)
		}
	}
	rec(n)
	return l
}

// paraTextLen counts the text in paragraphs (≥ minPara) under n.
func paraTextLen(n *html.Node) int {
	l := 0
	walk(n, func(c *html.Node) {
		if c.DataAtom == atom.P {
			if t := ownTextLen(c); t >= minPara {
				l += t
			}
		}
	})
	return l
}

// linkDensity is the share of n's text that is link text.
func linkDensity(n *html.Node) float64 {
	all := textLen(n)
	if all == 0 {
		return 1
	}
	return 1 - float64(ownTextLen(n))/float64(all)
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// scriptTexts returns the text of every inline <script>, in page order.
func scriptTexts(doc *html.Node) []string {
	var out []string
	walk(doc, func(n *html.Node) {
		if n.DataAtom == atom.Script && attr(n, "src") == "" && n.FirstChild != nil {
			out = append(out, n.FirstChild.Data)
		}
	})
	return out
}

// jsonText matches a JSON string stored under a key that holds article text.
var jsonText = regexp.MustCompile(`"(?:articleBody|content|text|body)"\s*:\s*("(?:[^"\\]|\\.)*")`)

// tagRE strips markup left in a JSON text value.
var tagRE = regexp.MustCompile(`<[^>]*>`)

// jsonParas returns the prose strings (≥ minPara runes, mostly letters, no
// markup or URL) stored under text keys in scripts, de-duplicated.
func jsonParas(scripts []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range scripts {
		for _, m := range jsonText.FindAllStringSubmatch(s, -1) {
			var v string
			if json.Unmarshal([]byte(m[1]), &v) != nil {
				continue
			}
			v = strings.Join(strings.Fields(html.UnescapeString(tagRE.ReplaceAllString(v, " "))), " ")
			if utf8.RuneCountInString(v) < minPara || seen[v] || !prose(v) {
				continue
			}
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// prose: mostly letters (any script), not a URL, code or an ID list.
func prose(s string) bool {
	if strings.HasPrefix(s, "http") || strings.ContainsAny(s, "{};") && strings.Count(s, ";") > 3 {
		return false
	}
	letters, all := 0, 0
	for _, r := range s {
		all++
		if unicode.IsLetter(r) || unicode.IsSpace(r) {
			letters++
		}
	}
	return float64(letters)/float64(all) > 0.75
}
