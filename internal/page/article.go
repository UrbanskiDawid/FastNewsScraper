package page

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// Article is the metadata and main text read from an article page.
type Article struct {
	Canonical   string            `json:"canonical,omitempty"`
	Title       string            `json:"title,omitempty"`
	Description string            `json:"description,omitempty"`
	Published   string            `json:"published,omitempty"` // the publish time chosen from Dates, as written on the page (set by the caller)
	Modified    string            `json:"modified,omitempty"`
	Social      map[string]string `json:"social,omitempty"` // og:* and twitter:*
	// Text is the main article text, paragraphs separated by a blank line
	// (MainText); "" when the page shows none.
	Text string `json:"text,omitempty"`
	// Locale is og:locale, else <html lang> (zh_CN, pt-BR): its region
	// tells the zone of times written without one.
	Locale string `json:"locale,omitempty"`
	// Dates holds every date the page offers, in page order. Which one is
	// the publish time is decided by measure.ResolvePublished.
	Dates []Date `json:"-"`
	// Page shape, read for Classify (kind.go).
	LDTypes     []string `json:"-"` // JSON-LD @type values, in page order, distinct
	H1          string   `json:"-"` // text of the first <h1>
	DatedNearH1 bool     `json:"-"` // a date is written just after the <h1> (a byline)
	LongestText int      `json:"-"` // runes in the longest block of body text outside links
}

// Date is one date found on a page.
type Date struct {
	Source string // one of the Src* constants
	Key    string // meta name, JSON-LD key, tag: where it was found
	Value  string // as written
}

// Date sources, from the most to the least trustworthy for a publish time
// (the order is applied by measure.ResolvePublished).
const (
	SrcJSONLD   = "jsonld"   // schema.org datePublished / uploadDate / dateCreated
	SrcMeta     = "meta"     // <meta> publish time (article:published_time, pubdate, publishdate, …)
	SrcTimePub  = "time_pub" // <time itemprop=datePublished> or <time pubdate>
	SrcTime     = "time"     // any other <time datetime>
	SrcText     = "text"     // a date and time written in the page text
	SrcModified = "modified" // last-modified time (meta or JSON-LD): an upper bound
)

// maxTextDates bounds how many dates are taken from the page text: the
// publish time sits near the headline, the rest are related links.
const maxTextDates = 5

var (
	ldPublished = regexp.MustCompile(`"(datePublished|uploadDate|dateCreated)"\s*:\s*"([^"]{8,40})"`)
	ldModified  = regexp.MustCompile(`"(dateModified)"\s*:\s*"([^"]{8,40})"`)
	// TextDate matches a date with a time of day as pages print it:
	// 2026-12-10 16:21, 2026/12/10 16:34:23, 2026年12月10日 16:30.
	TextDate = regexp.MustCompile(`(20\d\d)\s*[-/.年]\s*(\d{1,2})\s*[-/.月]\s*(\d{1,2})\s*日?\s*(?:T|\s)?\s*(\d{1,2}):(\d{2})(?::(\d{2}))?`)
	// TextDateEN matches English dates with a month name, a time and an
	// optional zone: "Dec 10, 2026, 12:01 IST", "December 10, 2026 at 4:05 PM EST",
	// "10 Dec 2026 12:01 GMT+8". Groups: month, day, year (month first) or
	// day, month, year (day first); hour, minute, am/pm, zone.
	// dayDate matches a bare day as bylines print it: 2026-12-10,
	// 2026年12月10日, 10.12.2026, 10/12/2026, Dec 10, 2026, 10 December 2026.
	dayDate    = regexp.MustCompile(`(?i)(20\d\d)\s*[-/.年]\s*\d{1,2}\s*[-/.月]\s*\d{1,2}|\b\d{1,2}[./]\d{1,2}[./]20\d\d\b|\b(?:` + monthRE + `)\.?\s+\d{1,2},?\s+20\d\d|\b\d{1,2}\s+(?:` + monthRE + `)\.?,?\s+20\d\d`)
	ldType     = regexp.MustCompile(`"@type"\s*:\s*(\[[^\]]*\]|"[^"]+")`)
	ldTypeName = regexp.MustCompile(`"([^"]+)"`)
	TextDateEN = regexp.MustCompile(`(?i)\b(?:(` + monthRE + `)\.?\s+(\d{1,2}),?\s+(20\d\d)|(\d{1,2})\s+(` + monthRE + `)\.?,?\s+(20\d\d))(?:,|\s+at|\s*[-|])?\s+(\d{1,2}):(\d{2})(?::\d{2})?\s*([ap]\.?m\.?)?(?:\s*\(?\s*((?-i:[A-Z]{2,5})(?:[+-]\d{1,2}(?::?\d{2})?)?)\b\)?)?`)
)

const monthRE = `jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|june?|july?|aug(?:ust)?|sep(?:t(?:ember)?)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?`

// Timing is how long each part of parsing an article page took, in
// milliseconds (the processing stages of the article latency, LATENCY.md).
type Timing struct {
	// ParseMS: the one HTML pass that reads title, description, canonical,
	// the social tags (Open Graph, Twitter cards), JSON-LD and every date
	// candidate. They come out of the same tokenizer pass, so they are timed
	// together.
	ParseMS float64
	// TextMS: extracting the main article text (MainText), a second pass.
	TextMS float64
}

// ParseArticleTimed is ParseArticle that also reports how long each pass took.
func ParseArticleTimed(body []byte, contentType string) (Article, Timing) {
	var t Timing
	start := time.Now()
	a := parseHead(body, contentType)
	mid := time.Now()
	a.Text = MainText(body, contentType)
	t.ParseMS = Millis(mid.Sub(start))
	t.TextMS = Millis(time.Since(mid))
	return a, t
}

// Millis is d in milliseconds, with sub-millisecond precision.
func Millis(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// ParseArticle reads the metadata, every date and the main text from an
// article page.
func ParseArticle(body []byte, contentType string) Article {
	a, _ := ParseArticleTimed(body, contentType)
	return a
}

// parseHead reads the metadata and every date from an article page.
func parseHead(body []byte, contentType string) Article {
	var a Article
	z := html.NewTokenizer(decode(body, contentType))
	var inTitle, inBody bool
	skip := "" // inside <script>/<style>: its text is not page text
	isLD := false
	texts := 0
	htmlLang := ""
	h1 := 0 // 1 inside the first <h1>, 2 after it
	var h1Text strings.Builder
	var afterH1 []rune // body text right after the first <h1>, for a byline date
	aDepth := 0        // inside <a>: link text is not body text
	var block strings.Builder
	flush := func() {
		if n := utf8.RuneCountInString(strings.Join(strings.Fields(block.String()), " ")); n > a.LongestText {
			a.LongestText = n
		}
		block.Reset()
	}
	done := func() Article {
		flush()
		a.H1 = strings.Join(strings.Fields(h1Text.String()), " ")
		a.DatedNearH1 = dayDate.MatchString(string(afterH1))
		if a.Title == "" {
			a.Title = a.Social["og:title"]
		}
		if a.Locale = a.Social["og:locale"]; a.Locale == "" {
			a.Locale = htmlLang
		}
		return a
	}
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			return done()
		case html.TextToken:
			txt := z.Text()
			if skip == "" && inBody {
				if h1 == 1 {
					h1Text.Write(txt)
				} else if h1 == 2 && len(afterH1) < afterH1Runes {
					afterH1 = append(afterH1, []rune(string(txt)+" ")...)
				}
				if aDepth == 0 && block.Len() < 1<<16 {
					block.Write(txt)
				}
			}
			switch {
			case skip == "script" && isLD:
				a.jsonLD(string(txt))
			case skip != "":
			case inTitle && a.Title == "":
				a.Title = strings.TrimSpace(string(txt))
			case inBody && texts < maxTextDates:
				for _, re := range []*regexp.Regexp{TextDate, TextDateEN} {
					for _, m := range re.FindAllString(string(txt), maxTextDates-texts) {
						a.Dates = append(a.Dates, Date{SrcText, "text", strings.TrimSpace(m)})
						texts++
					}
				}
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			if blockTags[string(name)] {
				flush()
			}
			switch string(name) {
			case "a":
				aDepth = max(0, aDepth-1)
			case "h1":
				if h1 == 1 {
					h1 = 2
				}
			case "title":
				inTitle = false
			case "script", "style", "noscript", "template":
				skip, isLD = "", false
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			var at map[string]string
			if hasAttr {
				at = attrs(z)
			}
			if blockTags[string(name)] {
				flush()
			}
			switch n := string(name); n {
			case "a":
				if tt == html.StartTagToken {
					aDepth++
				}
			case "h1":
				if h1 == 0 && tt == html.StartTagToken {
					h1 = 1
				}
			case "title":
				inTitle = tt == html.StartTagToken
			case "html":
				htmlLang = strings.TrimSpace(at["lang"])
			case "body":
				inBody = true
			case "script", "style", "noscript", "template":
				if tt == html.StartTagToken {
					skip = n
					isLD = n == "script" && strings.Contains(strings.ToLower(at["type"]), "ld+json")
				}
			case "link":
				if strings.EqualFold(at["rel"], "canonical") && a.Canonical == "" {
					a.Canonical = at["href"]
				}
			case "meta":
				a.meta(at)
			case "time":
				a.timeTag(at)
			}
		}
	}
}

// afterH1Runes is how much text after the <h1> is searched for a byline date.
const afterH1Runes = 600

// blockTags end a block of body text (for LongestText).
var blockTags = map[string]bool{
	"p": true, "div": true, "li": true, "ul": true, "ol": true, "td": true, "tr": true, "table": true,
	"section": true, "article": true, "header": true, "footer": true, "nav": true, "aside": true, "main": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "br": true, "blockquote": true,
	"figure": true, "figcaption": true, "dd": true, "dt": true, "form": true, "button": true, "select": true,
}

func (a *Article) jsonLD(s string) {
	for _, m := range ldType.FindAllStringSubmatch(s, -1) {
		for _, t := range ldTypeName.FindAllStringSubmatch(m[1], -1) {
			if !slices.Contains(a.LDTypes, t[1]) {
				a.LDTypes = append(a.LDTypes, t[1])
			}
		}
	}
	for _, m := range ldPublished.FindAllStringSubmatch(s, -1) {
		a.Dates = append(a.Dates, Date{SrcJSONLD, m[1], m[2]})
	}
	for _, m := range ldModified.FindAllStringSubmatch(s, -1) {
		a.Dates = append(a.Dates, Date{SrcModified, "jsonld:" + m[1], m[2]})
	}
}

func (a *Article) timeTag(at map[string]string) {
	v := strings.TrimSpace(at["datetime"])
	if v == "" {
		return
	}
	_, pubdate := at["pubdate"]
	if pubdate || strings.EqualFold(at["itemprop"], "datePublished") {
		a.Dates = append(a.Dates, Date{SrcTimePub, "time", v})
		return
	}
	if strings.EqualFold(at["itemprop"], "dateModified") {
		a.Dates = append(a.Dates, Date{SrcModified, "time", v})
		return
	}
	a.Dates = append(a.Dates, Date{SrcTime, "time", v})
}

// publishedKey reports whether a <meta> name is a publish time. Matching is
// loose on purpose (sites invent their own names: ownpage:published_date,
// cXenseParse:publishtime, og:published_time, publishdate): a value that
// does not parse as a time is dropped later.
func publishedKey(k string) bool {
	switch k {
	case "date", "dc.date", "dc.date.issued", "dcterms.issued", "dcterms.created",
		"sailthru.date", "og:time", "created":
		return true
	}
	return strings.Contains(k, "publish") || strings.Contains(k, "pubdate") || strings.Contains(k, "pub_date") ||
		strings.Contains(k, "datepublished")
}

func modifiedKey(k string) bool {
	return strings.Contains(k, "modified") || strings.Contains(k, "updated") || strings.Contains(k, "update_at") ||
		strings.Contains(k, "lastmod")
}

func (a *Article) meta(at map[string]string) {
	key := at["property"]
	if key == "" {
		key = at["name"]
	}
	if key == "" {
		key = at["itemprop"]
	}
	key = strings.ToLower(strings.TrimSpace(key))
	val := strings.TrimSpace(at["content"])
	if key == "" || val == "" {
		return
	}
	switch {
	case publishedKey(key):
		a.Dates = append(a.Dates, Date{SrcMeta, key, val})
	case modifiedKey(key):
		a.Dates = append(a.Dates, Date{SrcModified, key, val})
		if a.Modified == "" {
			a.Modified = val
		}
	}
	switch {
	case strings.HasPrefix(key, "og:") || strings.HasPrefix(key, "twitter:"):
		if a.Social == nil {
			a.Social = map[string]string{}
		}
		if _, dup := a.Social[key]; !dup {
			a.Social[key] = val
		}
	case key == "description" && a.Description == "":
		a.Description = val
	}
	if a.Description == "" && key == "og:description" {
		a.Description = val
	}
}

func attrs(z *html.Tokenizer) map[string]string {
	m := map[string]string{}
	for {
		k, v, more := z.TagAttr()
		m[strings.ToLower(string(k))] = string(v)
		if !more {
			return m
		}
	}
}
