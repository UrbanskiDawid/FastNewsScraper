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
// title cut at its first and at its last separator. Pages append the site
// name ("Headline - BBC News", "標題 | 聯合新聞網") and sina appends tags too
// ("标题|标签|标签_新浪新闻"); Google News cuts its own suffix. Our side is
// indexed and the Google News side looked up under all their keys. Keys
// shorter than minTitleKey are left out.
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
	first, last := -1, -1
	for _, sep := range titleSeps {
		if i := strings.Index(title, sep); i > 0 && (first < 0 || i < first) {
			first = i
		}
		if i := strings.LastIndex(title, sep); i > last {
			last = i
		}
	}
	if first > 0 {
		add(title[:first])
	}
	if last > 0 {
		add(title[:last])
	}
	return keys
}
