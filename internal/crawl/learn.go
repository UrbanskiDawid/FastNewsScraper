package crawl

import "exa-crawler/internal/page"

// Learner decides, before a fetch, whether a link is worth a request. It
// learns from verdicts on fetched pages (page.Classify), per URL template
// (page.Template): a template whose fetched pages were all non-articles is
// blocked, except for links shown with a headline. It never blocks on its
// own judgement of a URL, only on what fetching pages like it showed.
type Learner struct {
	templates map[string]*templateStats
	titles    page.SharedParts
}

type templateStats struct {
	articles, notArticles int
	skipped               int // links skipped since the last probe
}

// Learner thresholds, tuned on the recorded runs (cmd/classeval).
var (
	// BlockAfter is how many fetched pages, none of them an article, block a template.
	BlockAfter = 5
	// ProbeEvery: one in this many links of a blocked template is fetched
	// anyway, so a template that starts carrying articles is unblocked.
	ProbeEvery = 20
)

func NewLearner() *Learner {
	return &Learner{templates: map[string]*templateStats{}}
}

// Blocked reports whether a template's fetched pages say "not articles".
func (l *Learner) Blocked(tmpl string) bool {
	t := l.templates[tmpl]
	return t != nil && t.articles == 0 && t.notArticles >= BlockAfter
}

// Skip reports whether the link u, shown with text anchor, should not be
// fetched. Each call that skips counts towards the next probe.
func (l *Learner) Skip(u, anchor string) bool {
	tmpl := page.Template(u)
	if !l.Blocked(tmpl) || page.Headline(anchor) {
		return false
	}
	t := l.templates[tmpl]
	if t.skipped++; t.skipped >= ProbeEvery {
		t.skipped = 0
		return false // probe
	}
	return true
}

// Classify judges a fetched page and learns from the verdict.
func (l *Learner) Classify(u string, a page.Article, ev page.Evidence) (page.Kind, []string) {
	l.titles.Add(a.Title, a.H1)
	ev.Shared = l.SharedTitle
	kind, props := page.Classify(a, ev)
	tmpl := page.Template(u)
	t := l.templates[tmpl]
	if t == nil {
		t = &templateStats{}
		l.templates[tmpl] = t
	}
	if kind == page.KindArticle {
		t.articles++
	} else {
		t.notArticles++
	}
	return kind, props
}

// SharedTitle reports whether a title part is shared by several pages
// seen so far (page.SharedParts).
func (l *Learner) SharedTitle(part string) bool { return l.titles.Shared(part) }

// BlockedTemplates is how many templates are blocked now.
func (l *Learner) BlockedTemplates() int {
	n := 0
	for k := range l.templates {
		if l.Blocked(k) {
			n++
		}
	}
	return n
}
