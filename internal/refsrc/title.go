package refsrc

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// minTitleKey is the shortest normalised title used for matching: shorter
// ones ("bbcnews", "首页") are page names, not headlines.
const minTitleKey = 8

// NormTitle reduces a title to the letters and digits it is made of: NFKC
// (full-width forms become ASCII), lower case, everything else (spaces,
// punctuation, quotes of any style) dropped. The same headline written
// "Nvidia’s chief: sales" and "Nvidia's Chief – Sales" gives one key, and
// CJK titles need no word splitting.
func NormTitle(s string) string {
	s = norm.NFKC.String(s)
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// titleSeps separate a headline from the site name that pages and
// aggregators append to it ("Headline - BBC News", "標題 | 聯合新聞網",
// "标题_新浪网").
var titleSeps = []string{" - ", " | ", " – ", " — ", "｜", " :: ", "_", "|"}

// TitleKeys are the keys a title is matched under: the whole title, and the
// title without its last " - Site name" style segment. Both sides are
// indexed and looked up under all their keys, so "Headline - BBC News" (the
// page) matches "Headline" (Google News, which cuts its own suffix).
// Keys shorter than minTitleKey are left out.
func TitleKeys(title string) []string {
	var keys []string
	add := func(s string) {
		k := NormTitle(s)
		if utf8.RuneCountInString(k) < minTitleKey {
			return
		}
		for _, have := range keys {
			if have == k {
				return
			}
		}
		keys = append(keys, k)
	}
	title = strings.TrimSpace(title)
	add(title)
	best := -1
	for _, sep := range titleSeps {
		if i := strings.LastIndex(title, sep); i > best {
			best = i
		}
	}
	if best > 0 {
		add(title[:best])
	}
	return keys
}
