package page

import (
	"net/url"
	"strings"
)

// maxTemplateSegs bounds the path segments a template keeps.
const maxTemplateSegs = 4

// Template is the shape of a URL: host and path, with every token that
// carries a digit replaced by "#" and a long slug by "{slug}"; query and
// fragment dropped; the last segment below a section is "{slug}" when it
// is made of words. Pages of one kind share it (quote.eastmoney.com/unify/r/#.#,
// www.eldiario.es/autores/{slug}), so a verdict on a few of them predicts
// the rest.
func Template(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(segs) == 1 && segs[0] == "" {
		segs = nil
	}
	var b strings.Builder
	b.WriteString(strings.ToLower(u.Host))
	for i, s := range segs {
		if i == maxTemplateSegs {
			b.WriteString("/…")
			break
		}
		b.WriteByte('/')
		b.WriteString(segTemplate(s, i > 0 && i == len(segs)-1))
	}
	return b.String()
}

// segTemplate: a last segment below a section that is words (an author,
// tag or headline slug: "ignacio_escolar", "dogu-buz-kesti-43408494") is
// "{slug}", keeping its extension.
func segTemplate(s string, last bool) string {
	if last {
		name, ext := s, ""
		if i := strings.LastIndexByte(s, '.'); i > 0 && len(s)-i <= 6 {
			name, ext = s[:i], s[i:]
		}
		if !hasDigit(name) || strings.Count(name, "-") >= 2 {
			return "{slug}" + ext
		}
	}
	if !hasDigit(s) {
		return s
	}
	// Replace each run of letters and digits that holds a digit with "#",
	// keep the punctuation between runs: "t20261210_3326151.shtml" ->
	// "#_#.shtml", "0.300386" -> "#.#", "story20261210-10133571" -> "#-#".
	var b strings.Builder
	tok := []rune{}
	emit := func() {
		if len(tok) == 0 {
			return
		}
		if hasDigit(string(tok)) {
			b.WriteByte('#')
		} else {
			b.WriteString(string(tok))
		}
		tok = tok[:0]
	}
	for _, r := range s {
		if r == '-' || r == '_' || r == '.' || r == ',' || r == '~' || r == '+' || r == '=' {
			emit()
			b.WriteRune(r)
			continue
		}
		tok = append(tok, r)
	}
	emit()
	return b.String()
}

func hasDigit(s string) bool {
	return strings.ContainsAny(s, "0123456789")
}
