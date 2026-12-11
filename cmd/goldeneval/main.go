// Command goldeneval scores the crawler's article detection and extraction
// against golden reference data made by others (eval/golden/<site>/).
//
// Each site directory holds manifest.jsonl, one record per line:
//
//	{"url": "...", "label": "article"|"not_article"|null, "html": "pages/0001.html",
//	 "title": "...", "published": "2024-05-01T10:00:00+08:00", "text": "...", "source": "..."}
//
// Every field but url is optional; a metric is computed only over the records
// that carry what it needs. The crawler's own code is run unchanged:
// page.LooksLikeArticle (URL guess), page.ParseArticle + the Learner's
// Classify (page verdict), measure.ResolvePublished (publish time) and
// page.MainText (main text).
//
//	go run ./cmd/goldeneval                     # all sites, summary table
//	go run ./cmd/goldeneval -site bbc.com -v    # one site, every miss listed
//	go run ./cmd/goldeneval -json out.json      # also write the numbers as JSON
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"exa-crawler/internal/crawl"
	"exa-crawler/internal/measure"
	"exa-crawler/internal/page"
	"exa-crawler/internal/sites"
)

type record struct {
	URL       string  `json:"url"`
	Label     *string `json:"label"`
	HTML      string  `json:"html"`
	Title     string  `json:"title"`
	Published string  `json:"published"`
	Text      string  `json:"text"`
	Source    string  `json:"source"`
}

// confusion counts verdicts against labels, "article" being positive.
type confusion struct{ TP, FP, FN, TN int }

func (c *confusion) add(pred, truth bool) {
	switch {
	case pred && truth:
		c.TP++
	case pred && !truth:
		c.FP++
	case !pred && truth:
		c.FN++
	default:
		c.TN++
	}
}
func (c confusion) N() int { return c.TP + c.FP + c.FN + c.TN }
func (c confusion) Accuracy() float64 {
	return ratio(c.TP+c.TN, c.N())
}
func (c confusion) Precision() float64 { return ratio(c.TP, c.TP+c.FP) }
func (c confusion) Recall() float64    { return ratio(c.TP, c.TP+c.FN) }
func (c confusion) F1() float64 {
	p, r := c.Precision(), c.Recall()
	if math.IsNaN(p) || math.IsNaN(r) || p+r == 0 {
		// Only one class present: F1 is undefined, accuracy says it all.
		return c.Accuracy()
	}
	return 2 * p * r / (p + r)
}

func ratio(a, b int) float64 {
	if b == 0 {
		return math.NaN()
	}
	return float64(a) / float64(b)
}

// mean accumulates a mean of [0,1] scores.
type mean struct {
	sum float64
	n   int
}

func (m *mean) add(v float64) { m.sum += v; m.n++ }
func (m mean) Value() float64 {
	if m.n == 0 {
		return math.NaN()
	}
	return m.sum / float64(m.n)
}

type result struct {
	Site      string           `json:"site"`
	Sources   []string         `json:"sources"`
	Records   int              `json:"records"`
	URLGuess  confusion        `json:"url_guess"` // page.LooksLikeArticle vs label
	PageKind  confusion        `json:"page_kind"` // page Classify vs label
	TitleOK   mean             `json:"-"`         // normalized title equal (or one contains the other)
	TitleF1   mean             `json:"-"`         // token F1 of titles
	DateDay   mean             `json:"-"`         // same calendar day
	DateExact mean             `json:"-"`         // within 2 minutes (reference with a time and zone)
	TextF1    mean             `json:"-"`         // token F1 of main text
	Scores    map[string]Score `json:"scores"`
	Misses    []string         `json:"misses,omitempty"`
	Skipped   map[string]int   `json:"skipped,omitempty"`
	site      sites.Site
}

// Score is one metric as a percentage over n records.
type Score struct {
	Pct float64 `json:"pct"`
	N   int     `json:"n"`
}

func main() {
	golden := flag.String("golden", "eval/golden", "directory with one sub-directory per site")
	sitesPath := flag.String("sites", "sites.yaml", "site list (for time zones)")
	only := flag.String("site", "", "evaluate only this site")
	verbose := flag.Bool("v", false, "list every miss")
	jsonOut := flag.String("json", "", "also write the results as JSON to this file")
	flag.Parse()

	known := map[string]sites.Site{}
	if cfg, err := sites.Load(*sitesPath); err == nil {
		for _, s := range cfg.Sites {
			known[s.Domain] = s
		}
	} else {
		fmt.Fprintln(os.Stderr, "warning: sites config:", err)
	}

	dirs, err := os.ReadDir(*golden)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var results []*result
	for _, d := range dirs {
		if !d.IsDir() || (*only != "" && d.Name() != *only) {
			continue
		}
		manifest := filepath.Join(*golden, d.Name(), "manifest.jsonl")
		if _, err := os.Stat(manifest); err != nil {
			continue
		}
		site, ok := known[d.Name()]
		if !ok {
			site = sites.Site{Domain: d.Name()}
		}
		r, err := evalSite(filepath.Join(*golden, d.Name()), site, *verbose)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", d.Name(), err)
			continue
		}
		results = append(results, r)
	}
	if len(results) == 0 {
		fmt.Fprintln(os.Stderr, "no manifest.jsonl found under", *golden)
		os.Exit(1)
	}
	sort.Slice(results, func(i, j int) bool { return results[i].Site < results[j].Site })
	report(results, *verbose)
	if *jsonOut != "" {
		b, _ := json.MarshalIndent(results, "", "  ")
		if err := os.WriteFile(*jsonOut, b, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}

func evalSite(dir string, site sites.Site, verbose bool) (*result, error) {
	f, err := os.Open(filepath.Join(dir, "manifest.jsonl"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := &result{Site: site.Domain, site: site, Skipped: map[string]int{}}
	learner := crawl.NewLearner()
	srcs := map[string]bool{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	line := 0
	for sc.Scan() {
		line++
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var rec record
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			r.Skipped["bad json"]++
			continue
		}
		r.Records++
		if rec.Source != "" {
			srcs[rec.Source] = true
		}
		r.evalRecord(dir, rec, learner, verbose)
	}
	for s := range srcs {
		r.Sources = append(r.Sources, s)
	}
	sort.Strings(r.Sources)
	r.finish()
	return r, sc.Err()
}

func (r *result) miss(verbose bool, format string, args ...any) {
	if verbose {
		r.Misses = append(r.Misses, fmt.Sprintf(format, args...))
	}
}

func (r *result) evalRecord(dir string, rec record, learner *crawl.Learner, verbose bool) {
	label := ""
	if rec.Label != nil {
		label = *rec.Label
	}
	isArticle := label == string(page.KindArticle)
	labeled := label == string(page.KindArticle) || label == string(page.KindNotArticle)

	if labeled && rec.URL != "" {
		if u, err := url.Parse(rec.URL); err == nil {
			guess := page.LooksLikeArticle(u)
			r.URLGuess.add(guess, isArticle)
			if guess != isArticle {
				r.miss(verbose, "url-guess  %-11s guessed=%v  %s", label, guess, rec.URL)
			}
		}
	}

	if rec.HTML == "" {
		r.Skipped["no html"]++
		return
	}
	body, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rec.HTML)))
	if err != nil {
		r.Skipped["html missing"]++
		return
	}
	// Datasets often re-save pages as UTF-8 but keep the original
	// <meta charset=gb2312>; the bytes on disk are what counts here (the
	// crawler gets them with their real charset over HTTP).
	ct := "text/html"
	if utf8.Valid(body) {
		ct = "text/html; charset=utf-8"
	}
	a := page.ParseArticle(body, ct)
	// No anchor text: the golden pages were not reached from a homepage.
	kind, props := learner.Classify(rec.URL, a, page.Evidence{URLDated: measure.URLDated(rec.URL)})
	if labeled {
		r.PageKind.add(kind == page.KindArticle, isArticle)
		if (kind == page.KindArticle) != isArticle {
			r.miss(verbose, "page-kind  %-11s got=%-11s props=%v  %s", label, kind, props, rec.URL)
		}
	}
	// Extraction is only scored on articles (labeled, or unlabeled records
	// that come with ground-truth fields: article datasets).
	if labeled && !isArticle {
		return
	}

	if rec.Title != "" {
		ok := titleMatch(a.Title, rec.Title) || titleMatch(a.Social["og:title"], rec.Title)
		r.TitleOK.add(b2f(ok))
		r.TitleF1.add(max(tokenF1(a.Title, rec.Title), tokenF1(a.Social["og:title"], rec.Title)))
		if !ok {
			r.miss(verbose, "title      want=%q got=%q  %s", rec.Title, a.Title, rec.URL)
		}
	}

	if rec.Published != "" {
		p, _ := measure.ResolvePublished(a.Dates, a.Locale, rec.URL, time.Time{}, r.site)
		day, exact, hasTime := dateMatch(p, rec.Published, r.site, a.Locale)
		if p.Real() {
			r.DateDay.add(b2f(day))
			if hasTime {
				r.DateExact.add(b2f(exact))
			}
		} else {
			r.DateDay.add(0)
			if hasTime {
				r.DateExact.add(0)
			}
		}
		if !day || (hasTime && !exact) {
			r.miss(verbose, "published  want=%s got=%s (%s %q)  %s", rec.Published, p.At.Format(time.RFC3339), p.Source, p.Raw, rec.URL)
		}
	}

	if rec.Text != "" {
		f1 := tokenF1(a.Text, rec.Text)
		r.TextF1.add(f1)
		if f1 < 0.5 {
			r.miss(verbose, "text       f1=%.2f got %d runes, want %d  %s", f1, len([]rune(a.Text)), len([]rune(rec.Text)), rec.URL)
		}
	}
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// dateMatch compares the resolved publish time with the reference. A
// reference without a zone is read in the zone the crawler would use for the
// site (tz, else locale, else TLD, else UTC).
func dateMatch(p measure.Published, want string, site sites.Site, locale string) (day, exact, hasTime bool) {
	want = normDate(want)
	loc := site.ConfiguredLocation()
	if loc == nil {
		loc = site.TLDLocation()
	}
	if loc == nil {
		loc = time.UTC
	}
	if t, ok := measure.ParseTime(want); ok {
		got := p.At.In(t.Location())
		d := p.At.Sub(t)
		if d < 0 {
			d = -d
		}
		return sameDay(got, t), d <= 2*time.Minute && !p.Day, true
	}
	for _, l := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02 15:04", "2006/01/02 15:04:05", "2006/01/02 15:04"} {
		// A zoneless reference time is ambiguous: datasets write either the
		// site's wall-clock time or UTC (cnn_news_ptbr: UTC). Read it in the
		// zone of the page's own (zoned) time, else the site's zone; then in
		// UTC. A match in either counts.
		zl := loc
		if p.Zoned {
			zl = p.At.Location()
		}
		if _, err := time.Parse(l, want); err != nil {
			continue
		}
		for _, z := range []*time.Location{zl, time.UTC} {
			t, _ := time.ParseInLocation(l, want, z)
			d := p.At.Sub(t)
			if d < 0 {
				d = -d
			}
			day = day || sameDay(p.At.In(z), t)
			exact = exact || d <= 2*time.Minute && !p.Day
		}
		return day, exact, true
	}
	for _, l := range []string{"2006-01-02", "2006/01/02", "2006.01.02", "20060102"} {
		if t, err := time.ParseInLocation(l, want[:min(len(want), len(l))], loc); err == nil {
			// A bare day is the day as the site writes it: compare with our
			// time in the zone it was written in (zoned values keep their
			// offset), not converted to the guessed site zone.
			got := p.At
			if !p.Zoned {
				got = p.At.In(loc)
			}
			return sameDay(got, t), false, false
		}
	}
	return false, false, false
}

// cjkDate matches 2023年09月26日 10:03 (and 2023年9月26日).
var cjkDate = regexp.MustCompile(`(\d{4})\s*年\s*(\d{1,2})\s*月\s*(\d{1,2})\s*日\s*(\d{1,2}:\d{2}(?::\d{2})?)?`)

// normDate trims a reference date and rewrites a CJK date as ISO
// (zoneless); labels like "发布时间：" around it are dropped.
func normDate(s string) string {
	s = strings.TrimSpace(s)
	if m := cjkDate.FindStringSubmatch(s); m != nil {
		d := fmt.Sprintf("%s-%02s-%02s", m[1], m[2], m[3])
		d = strings.ReplaceAll(d, " ", "0")
		if m[4] != "" {
			t := m[4]
			if len(t) == 4 {
				t = "0" + t
			}
			return d + " " + t
		}
		return d
	}
	return s
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

func normTitle(s string) string { return strings.Join(tokens(s), " ") }

// titleMatch: equal after normalization, or the reference is contained in
// ours (our <title> often carries " - Site name").
func titleMatch(got, want string) bool {
	g, w := normTitle(got), normTitle(want)
	if g == "" || w == "" {
		return false
	}
	return g == w || strings.Contains(g, w)
}

// tokens lower-cases s and splits it into words; each Han, Hiragana or
// Katakana character is a token of its own (those scripts have no spaces).
func tokens(s string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, string(cur))
			cur = cur[:0]
		}
	}
	for _, c := range strings.ToLower(s) {
		switch {
		case unicode.In(c, unicode.Han, unicode.Hiragana, unicode.Katakana):
			flush()
			out = append(out, string(c))
		case unicode.IsLetter(c) || unicode.IsDigit(c) || unicode.Is(unicode.Mn, c):
			cur = append(cur, c)
		default:
			flush()
		}
	}
	flush()
	return out
}

// tokenF1 is the bag-of-tokens F1 between got and want (the usual
// main-text extraction score).
func tokenF1(got, want string) float64 {
	g, w := tokens(got), tokens(want)
	if len(g) == 0 || len(w) == 0 {
		if len(g) == len(w) {
			return 1
		}
		return 0
	}
	bag := map[string]int{}
	for _, t := range w {
		bag[t]++
	}
	common := 0
	for _, t := range g {
		if bag[t] > 0 {
			bag[t]--
			common++
		}
	}
	if common == 0 {
		return 0
	}
	p, r := float64(common)/float64(len(g)), float64(common)/float64(len(w))
	return 2 * p * r / (p + r)
}

// metric order for the table and the overall score.
var metrics = []string{"url_guess_acc", "page_kind_acc", "page_kind_f1", "title", "date_day", "date_exact", "text_f1"}

func (r *result) finish() {
	r.Scores = map[string]Score{}
	set := func(k string, v float64, n int) {
		if n > 0 && !math.IsNaN(v) {
			r.Scores[k] = Score{Pct: 100 * v, N: n}
		}
	}
	set("url_guess_acc", r.URLGuess.Accuracy(), r.URLGuess.N())
	set("page_kind_acc", r.PageKind.Accuracy(), r.PageKind.N())
	set("page_kind_f1", r.PageKind.F1(), r.PageKind.N())
	set("title", r.TitleOK.Value(), r.TitleOK.n)
	set("title_f1", r.TitleF1.Value(), r.TitleF1.n)
	set("date_day", r.DateDay.Value(), r.DateDay.n)
	set("date_exact", r.DateExact.Value(), r.DateExact.n)
	set("text_f1", r.TextF1.Value(), r.TextF1.n)
	// Overall: the mean of the metrics this site's reference allows.
	var sum float64
	n := 0
	for _, k := range []string{"url_guess_acc", "page_kind_f1", "title", "date_day", "text_f1"} {
		if s, ok := r.Scores[k]; ok {
			sum += s.Pct
			n++
		}
	}
	if n > 0 {
		r.Scores["overall"] = Score{Pct: sum / float64(n), N: n}
	}
}

func report(results []*result, verbose bool) {
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "site\trecords\tURL guess\tpage kind acc\tpage kind F1\ttitle\tdate (day)\tdate (±2m)\tmain text F1\tOVERALL\t")
	cell := func(r *result, k string) string {
		s, ok := r.Scores[k]
		if !ok {
			return "—"
		}
		return fmt.Sprintf("%.1f%% (%d)", s.Pct, s.N)
	}
	// Micro-averaged totals across sites.
	tot := &result{Site: "ALL"}
	for _, r := range results {
		row := []string{r.Site, fmt.Sprint(r.Records)}
		for _, k := range metrics {
			row = append(row, cell(r, k))
		}
		ov := "—"
		if s, ok := r.Scores["overall"]; ok {
			ov = fmt.Sprintf("%.1f%%", s.Pct)
		}
		row = append(row, ov)
		fmt.Fprintln(tw, strings.Join(row, "\t")+"\t")

		tot.Records += r.Records
		addConf(&tot.URLGuess, r.URLGuess)
		addConf(&tot.PageKind, r.PageKind)
		addMean(&tot.TitleOK, r.TitleOK)
		addMean(&tot.TitleF1, r.TitleF1)
		addMean(&tot.DateDay, r.DateDay)
		addMean(&tot.DateExact, r.DateExact)
		addMean(&tot.TextF1, r.TextF1)
	}
	tot.finish()
	row := []string{"ALL (pooled)", fmt.Sprint(tot.Records)}
	for _, k := range metrics {
		row = append(row, cell(tot, k))
	}
	ov := "—"
	if s, ok := tot.Scores["overall"]; ok {
		ov = fmt.Sprintf("%.1f%%", s.Pct)
	}
	fmt.Fprintln(tw, strings.Join(append(row, ov), "\t")+"\t")
	tw.Flush()

	fmt.Println("\n(n) = records the metric was computed on. OVERALL = mean of URL guess, page kind F1, title, date (day), main text F1 where available.")
	for _, r := range results {
		fmt.Printf("%s: sources %s", r.Site, strings.Join(r.Sources, ", "))
		if r.PageKind.N() > 0 {
			c := r.PageKind
			fmt.Printf("; page kind TP=%d FP=%d FN=%d TN=%d", c.TP, c.FP, c.FN, c.TN)
		}
		fmt.Println()
		if verbose {
			for _, m := range r.Misses {
				fmt.Println("   ", m)
			}
		}
	}
}

func addConf(a *confusion, b confusion) { a.TP += b.TP; a.FP += b.FP; a.FN += b.FN; a.TN += b.TN }
func addMean(a *mean, b mean)           { a.sum += b.sum; a.n += b.n }
