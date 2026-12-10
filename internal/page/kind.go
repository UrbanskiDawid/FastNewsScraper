package page

import (
	"encoding/json"
	"strings"
	"unicode"
)

// Kind is the verdict on a fetched page: is it an article?
type Kind string

const (
	KindArticle    Kind = "article"
	KindNotArticle Kind = "not_article"
)

// Article properties. A page is judged by which of them it has (Classify),
// never by site-specific rules.
const (
	PropDeclared = "declared" // P1: says it is an article (JSON-LD type, og:type, publish date metadata)
	PropTitle    = "title"    // P2: its <title> carries a headline
	PropH1       = "h1"       // P3: its <h1> is a headline
	PropDated    = "dated"    // P4: a date in the byline under the <h1>, or in the URL
	PropLinked   = "linked"   // P5: the link to it was a headline
	PropText     = "text"     // P6: it has a block of body text (recorded, not counted: nearly every page has one)
	PropListing  = "listing"  // N1: says it is a listing, profile or product (against)
)

// Evidence is what is known about a page besides its own HTML.
type Evidence struct {
	// Anchor is the text the page was linked with on the homepage.
	Anchor string
	// URLDated: the URL carries a publish date (measure.URLDated).
	URLDated bool
	// Shared reports whether a title part is shared by several pages of the
	// site (site name, slogan, section name): such a part is no headline.
	// Nil: nothing is shared.
	Shared func(part string) bool
}

// Thresholds, tuned on the recorded runs (cmd/classeval).
var (
	// MinProps is how many of P2-P5 make a page without P1 an article.
	MinProps = 2
	// MinText is the runes a body text block needs for P6.
	MinText = 60
)

// articleLD are schema.org types of an article. Video and audio news count.
var articleLD = map[string]bool{
	"Article": true, "NewsArticle": true, "ReportageNewsArticle": true, "AnalysisNewsArticle": true,
	"OpinionNewsArticle": true, "BackgroundNewsArticle": true, "ReviewNewsArticle": true,
	"AskPublicNewsArticle": true, "SatiricalArticle": true, "ScholarlyArticle": true, "TechArticle": true,
	"BlogPosting": true, "LiveBlogPosting": true, "SocialMediaPosting": true, "Report": true,
	"VideoObject": true, "AudioObject": true, "PodcastEpisode": true, "Clip": true,
}

// listingLD are schema.org types of pages that list or describe other things.
var listingLD = map[string]bool{
	"CollectionPage": true, "ProfilePage": true, "SearchResultsPage": true, "ItemList": true,
	"Person": true, "Product": true, "Book": true,
}

// Classify judges a fetched page by the properties an article has. A page
// that declares itself an article (P1) is one. Otherwise it is an article
// when it has at least MinProps of P2-P5, and not one when it declares
// itself a listing (N1) or has fewer. P6 (body text) is recorded but does
// not count: on the recorded runs quote, tag and app pages have text as
// often as articles do. props lists what was found, for the
// record.
func Classify(a Article, ev Evidence) (Kind, []string) {
	var props []string
	if declared(a) {
		props = append(props, PropDeclared)
	}
	n := 0
	add := func(ok bool, p string) {
		if ok {
			props = append(props, p)
			n++
		}
	}
	add(Headline(TitleHeadline(a.Title, ev.Shared)), PropTitle)
	add(Headline(a.H1) && (ev.Shared == nil || !ev.Shared(a.H1)), PropH1)
	add(a.DatedNearH1 || ev.URLDated, PropDated)
	add(Headline(ev.Anchor), PropLinked)
	if a.LongestText >= MinText {
		props = append(props, PropText)
	}
	if len(props) > 0 && props[0] == PropDeclared {
		return KindArticle, props
	}
	if listing(a) {
		return KindNotArticle, append(props, PropListing)
	}
	if n >= MinProps {
		return KindArticle, props
	}
	return KindNotArticle, props
}

func declared(a Article) bool {
	for _, t := range a.LDTypes {
		if articleLD[t] {
			return true
		}
	}
	ot := strings.ToLower(a.Social["og:type"])
	if strings.HasPrefix(ot, "article") && ot != "article:section" && ot != "article:tag" || strings.HasPrefix(ot, "video") || ot == "news" {
		return true
	}
	for _, d := range a.Dates {
		switch d.Source {
		case SrcJSONLD, SrcMeta, SrcTimePub:
			return true
		}
	}
	return false
}

func listing(a Article) bool {
	for _, t := range a.LDTypes {
		if listingLD[t] {
			return true
		}
	}
	switch strings.ToLower(a.Social["og:type"]) {
	case "profile", "person", "product", "book", "article:section", "article:tag":
		return true
	}
	return false
}

// Headline reports whether s reads like a headline rather than a label: at
// least 8 characters of a script written without spaces (Chinese,
// Japanese, Thai) plus 2 per word of other scripts. So 4 words, or 8 CJK
// characters, or a mix.
func Headline(s string) bool {
	return headlineScore(s) >= 8
}

func headlineScore(s string) int {
	score := 0
	inWord, letters := false, 0
	end := func() {
		if inWord && letters > 0 {
			score += 2
		}
		inWord, letters = false, 0
	}
	for _, r := range s {
		switch {
		case unbroken(r):
			end()
			score++
		case unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || r == '\'' || r == '’':
			inWord = true
			if unicode.IsLetter(r) {
				letters++
			}
		default:
			end()
		}
	}
	end()
	return score
}

// unbroken: scripts written without spaces between words.
func unbroken(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Thai, r) || unicode.Is(unicode.Lao, r) || unicode.Is(unicode.Khmer, r) || unicode.Is(unicode.Myanmar, r)
}

// TitleParts splits a <title> on the separators sites put between the
// headline, section and site name: "Headline _ Section _ Site",
// "Headline | Site", "Headline - Site", "Headline—Site".
func TitleParts(title string) []string {
	f := func(r rune) bool {
		switch r {
		case '_', '|', '—', '–', '·', '•', '«', '»', '｜', '／':
			return true
		}
		return false
	}
	var out []string
	for _, p := range strings.FieldsFunc(title, f) {
		for _, q := range strings.Split(p, " - ") {
			if q = strings.Join(strings.Fields(q), " "); q != "" {
				out = append(out, q)
			}
		}
	}
	return out
}

// TitleHeadline returns the part of title most likely to be the headline:
// the longest part (by Headline's measure) not shared with other pages.
func TitleHeadline(title string, shared func(string) bool) string {
	best, score := "", -1
	for _, p := range TitleParts(title) {
		if shared != nil && shared(p) {
			continue
		}
		if s := headlineScore(p); s > score {
			best, score = p, s
		}
	}
	return best
}

// SharedParts counts in how many pages of a site each title part (and
// <h1>) appears: one in several pages is a site name, slogan or section
// name, not a headline.
type SharedParts struct {
	count map[string]int
}

// MarshalJSON and UnmarshalJSON keep the counts across a restart (crawl
// state).
func (s SharedParts) MarshalJSON() ([]byte, error) { return json.Marshal(s.count) }

func (s *SharedParts) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, &s.count) }

// sharedMin is how many pages a part must appear in to count as shared.
const sharedMin = 3

// Add counts the parts of one page's title and its h1.
func (s *SharedParts) Add(title, h1 string) {
	if s.count == nil {
		s.count = map[string]int{}
	}
	seen := map[string]bool{}
	for _, p := range append(TitleParts(title), strings.Join(strings.Fields(h1), " ")) {
		if p != "" && !seen[p] {
			seen[p] = true
			s.count[p]++
		}
	}
}

// Shared reports whether part appears in sharedMin pages or more.
func (s *SharedParts) Shared(part string) bool {
	return s.count[strings.Join(strings.Fields(part), " ")] >= sharedMin
}
