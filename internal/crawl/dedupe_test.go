package crawl

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"exa-crawler/internal/fetch"
	"exa-crawler/internal/measure"
	"exa-crawler/internal/sites"
)

// pageSite serves articles: redirects maps a URL to its target, pages maps
// a final URL to (canonical, title). Every Get is logged.
type pageSite struct {
	redirects map[string]string
	pages     map[string][2]string
	gets      []string
}

func (s *pageSite) Get(_ context.Context, u string) (*fetch.Response, error) {
	s.gets = append(s.gets, u)
	final := u
	if t, ok := s.redirects[u]; ok {
		final = t
	}
	p, ok := s.pages[final]
	if !ok {
		p = [2]string{"", "Untitled " + final}
	}
	canon := ""
	if p[0] != "" {
		canon = fmt.Sprintf(`<link rel="canonical" href="%s">`, p[0])
	}
	body := fmt.Sprintf(`<html><head><title>%s</title>%s
<meta property="article:published_time" content="%s"></head><body><h1>%s</h1></body></html>`,
		p[1], canon, time.Now().Add(-time.Minute).UTC().Format(time.RFC3339), p[1])
	return &fetch.Response{URL: u, FinalURL: final, Status: 200, FetchedAt: time.Now(),
		Header: http.Header{"Content-Type": {"text/html"}}, Body: []byte(body)}, nil
}

func dedupeWorker(s *pageSite) (*Worker, *[]Record) {
	var out []Record
	w := New(sites.Site{Domain: "example.com", RPM: 60}, Config{Transport: s, NoDiscovery: true,
		RunStart: time.Now().Add(-time.Hour), Emit: func(r Record) { out = append(out, r) }})
	return w, &out
}

func fetchAll(w *Worker, urls ...string) {
	for _, u := range urls {
		w.fetchArticle(context.Background(), pending{url: u, discoveredAt: time.Now()})
	}
}

func classes(rs []Record) []string {
	var c []string
	for _, r := range rs {
		c = append(c, r.Class)
	}
	return c
}

func TestDuplicateQueryVariantThenCanonicalNeedsNoRequest(t *testing.T) {
	const canon = "https://example.com/news/story/7238/9208123"
	s := &pageSite{pages: map[string][2]string{
		canon + "?from=udn-ch1": {canon, "A story"},
		canon:                   {canon, "A story"},
	}}
	w, out := dedupeWorker(s)
	fetchAll(w, canon+"?from=udn-ch1", canon)
	if len(s.gets) != 1 {
		t.Fatalf("the canonical copy should need no request, got %v", s.gets)
	}
	if got := classes(*out); len(got) != 1 || got[0] != measure.ClassNew {
		t.Fatalf("classes = %v, want [new]", got)
	}
}

func TestDuplicateRedirectAlias(t *testing.T) {
	s := &pageSite{
		redirects: map[string]string{"https://example.com/berita/1/x": "https://example.com/video/1/x"},
		pages:     map[string][2]string{"https://example.com/video/1/x": {"", "Video one"}},
	}
	w, out := dedupeWorker(s)
	fetchAll(w, "https://example.com/berita/1/x", "https://example.com/video/1/x", "https://example.com/berita/1/x")
	if len(s.gets) != 1 {
		t.Fatalf("aliases of a fetched article need no request, got %v", s.gets)
	}
	if got := classes(*out); len(got) != 1 || got[0] != measure.ClassNew {
		t.Fatalf("classes = %v", got)
	}
}

func TestDuplicateEditedSlug(t *testing.T) {
	const canon = "https://example.com/journal/cannes-retire-son-soutien"
	s := &pageSite{pages: map[string][2]string{
		"https://example.com/journal/cannes-retire":  {canon, "Cannes retire son soutien"},
		"https://example.com/journal/cannes-retire2": {canon, "Cannes  retire son soutien "},
	}}
	w, out := dedupeWorker(s)
	fetchAll(w, "https://example.com/journal/cannes-retire", "https://example.com/journal/cannes-retire2")
	got := classes(*out)
	if len(got) != 2 || got[0] != measure.ClassNew || got[1] != measure.ClassDuplicate {
		t.Fatalf("classes = %v, want [new duplicate]", got)
	}
	if (*out)[1].DuplicateOf != "https://example.com/journal/cannes-retire" || (*out)[1].DelayS != nil || (*out)[1].Late {
		t.Fatalf("duplicate record = %+v", (*out)[1])
	}
}

func TestDuplicateSelfCanonicalVariantWithNewHeadline(t *testing.T) {
	const a = "https://example.com/internacional/2026/12/10/6b1ad0ca.html"
	s := &pageSite{pages: map[string][2]string{
		a:                            {a, "Eisenkot promete"},
		a + "?activate-overlay=true": {a, "Eisenkot se convierte en primer ministro"},
	}}
	w, out := dedupeWorker(s)
	fetchAll(w, a, a+"?activate-overlay=true")
	if got := classes(*out); len(got) != 2 || got[1] != measure.ClassDuplicate {
		t.Fatalf("classes = %v, want [new duplicate]", got)
	}
}

func TestNoMergeOnSharedCanonicalWithDifferentTitles(t *testing.T) {
	// A site that gives every page the same (section) canonical.
	const canon = "https://example.com/news/"
	s := &pageSite{pages: map[string][2]string{
		"https://example.com/news/a-1": {canon, "First story"},
		"https://example.com/news/b-2": {canon, "Second story"},
	}}
	w, out := dedupeWorker(s)
	fetchAll(w, "https://example.com/news/a-1", "https://example.com/news/b-2")
	if got := classes(*out); len(got) != 2 || got[1] != measure.ClassNew {
		t.Fatalf("classes = %v, want two new", got)
	}
}

func TestNoMergeOnQueryIdentifiedArticles(t *testing.T) {
	s := &pageSite{}
	w, out := dedupeWorker(s)
	fetchAll(w, "https://example.com/article.php?id=1", "https://example.com/article.php?id=2", "https://example.com/article.php?id=3")
	if got := classes(*out); len(got) != 3 {
		t.Fatalf("classes = %v, want three records", got)
	}
	for _, c := range classes(*out) {
		if c != measure.ClassNew {
			t.Fatalf("classes = %v, want all new", classes(*out))
		}
	}
}

func TestQueryNoiseIsLearnedPerTemplate(t *testing.T) {
	page := func(id int) string { return fmt.Sprintf("https://example.com/news/story/7238/%d", id) }
	s := &pageSite{pages: map[string][2]string{}}
	for id := 1; id <= 3; id++ {
		s.pages[page(id)] = [2]string{page(id), fmt.Sprintf("Story %d", id)}
		s.pages[page(id)+"?from=home"] = [2]string{page(id), fmt.Sprintf("Story %d", id)}
	}
	w, _ := dedupeWorker(s)
	// Two merges prove the query is noise on this template...
	fetchAll(w, page(1), page(1)+"?from=home", page(2), page(2)+"?from=home", page(3))
	n := len(s.gets)
	// ...so the third variant needs no request.
	fetchAll(w, page(3)+"?from=home")
	if len(s.gets) != n {
		t.Fatalf("a variant on a learned template should need no request: %v", s.gets[n:])
	}
}

func TestDedupeSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	s := &pageSite{redirects: map[string]string{"https://example.com/berita/1/x": "https://example.com/video/1/x"}}
	cfg := Config{Transport: s, NoDiscovery: true, StateDir: dir, RunStart: time.Now().Add(-time.Hour), Emit: func(Record) {}}
	site := sites.Site{Domain: "example.com", RPM: 60}
	w := New(site, cfg)
	fetchAll(w, "https://example.com/berita/1/x")
	w.saveState(time.Now())
	w2 := New(site, cfg)
	fetchAll(w2, "https://example.com/video/1/x")
	if len(s.gets) != 1 {
		t.Fatalf("restored worker refetched a known article: %v", s.gets)
	}
}

// Every parsed record carries a canonical URL: the page's own when it has
// one, else its address after redirects (eastmoney.com, ce.cn have none).
func TestRecordCanonicalAndFinalURL(t *testing.T) {
	s := &pageSite{
		redirects: map[string]string{"https://example.com/berita/1": "https://example.com/video/1"},
		pages: map[string][2]string{
			"https://example.com/video/1":  {"", "Video one about the news"},
			"https://example.com/story/2":  {"https://example.com/story/2", "Story two about the news"},
			"https://example.com/story/3x": {"/story/3", "Story three about the news"},
		},
	}
	w, out := dedupeWorker(s)
	fetchAll(w, "https://example.com/berita/1", "https://example.com/story/2", "https://example.com/story/3x")
	want := []struct{ final, canonical, source string }{
		{"https://example.com/video/1", "https://example.com/video/1", "final"},
		{"https://example.com/story/2", "https://example.com/story/2", "link"},
		{"https://example.com/story/3x", "https://example.com/story/3", "link"}, // relative, resolved
	}
	if len(*out) != len(want) {
		t.Fatalf("got %d records, want %d", len(*out), len(want))
	}
	for i, r := range *out {
		if r.FinalURL != want[i].final || r.Canonical != want[i].canonical || r.CanonicalSource != want[i].source {
			t.Errorf("%s: final %q canonical %q (%s), want %q %q (%s)", r.URL,
				r.FinalURL, r.Canonical, r.CanonicalSource, want[i].final, want[i].canonical, want[i].source)
		}
	}
}

// A page without a canonical tag gets its final URL as canonical; that
// fallback must not make dedupe merge anything new.
func TestFinalURLCanonicalDoesNotMerge(t *testing.T) {
	s := &pageSite{pages: map[string][2]string{
		"https://example.com/a/1": {"", "Same title on both pages"},
		"https://example.com/a/2": {"", "Same title on both pages"},
	}}
	w, out := dedupeWorker(s)
	fetchAll(w, "https://example.com/a/1", "https://example.com/a/2")
	if got := classes(*out); len(got) != 2 || got[0] != measure.ClassNew || got[1] != measure.ClassNew {
		t.Errorf("classes = %v, want two new articles", got)
	}
}
