// report summarises a run directory (requests.jsonl + articles.jsonl) while
// the run is still going: budget compliance and true discoveries per site.
//
// Every emitted article is classified by its publish time against the run
// start (first request of the run), with the rules in internal/measure
// (see METRICS.md):
//
//	new         published at or after the run start: counts
//	resurfaced  published before the run start: an old article that rotated
//	            onto the page after our baseline; does not count
//	future      published more than 10 min after we discovered it: the
//	            page's time is wrong (time zone bug, scheduled post); kept out
//	unknown     no publish time, or one without a time zone
//
// Delay (discovered − published) is reported for "new" only.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"exa-crawler/internal/crawl"
	"exa-crawler/internal/fetch"
	"exa-crawler/internal/measure"
	"exa-crawler/internal/sites"
)

const setupDuration = 10 * time.Minute

type siteStats struct {
	rpm           int
	reqs, ok      int
	setupTooClose int // setup: two requests < 1s apart
	steadyMaxMin  int // steady: most requests in any 60s window
	new, resurf   int
	future, unk   int
	delays        []time.Duration
	reqTimes      []time.Time
	newest        string
	late          int // new, found more than measure.LateAfter after publication
	fetched, text int // article pages fetched (200), with main text
	cov           *crawl.SiteStats
}

func main() {
	dir := flag.String("run", "", "run directory (default: newest under runs/)")
	sitesPath := flag.String("sites", "sites.yaml", "site list, for the rpm limits")
	list := flag.Bool("list", false, "also list every new article with its delay")
	flag.Parse()

	if *dir == "" {
		runs, _ := filepath.Glob("runs/*")
		if len(runs) == 0 {
			fail("no run directory; pass -run")
		}
		sort.Strings(runs)
		*dir = runs[len(runs)-1]
	}

	stats := map[string]*siteStats{}
	get := func(s string) *siteStats {
		if stats[s] == nil {
			stats[s] = &siteStats{}
		}
		return stats[s]
	}
	if cfg, err := sites.Load(*sitesPath); err == nil {
		for _, s := range cfg.Sites {
			get(s.Domain).rpm = s.RPM
		}
	}

	var start, last time.Time
	readJSONL(filepath.Join(*dir, "requests.jsonl"), func(r fetch.RequestLog) {
		if start.IsZero() {
			start = r.Time
		}
		last = r.Time
		s := get(r.Site)
		s.reqs++
		if r.Status == 200 || r.Status == 304 {
			s.ok++
		}
		s.reqTimes = append(s.reqTimes, r.Time)
	})
	if start.IsZero() {
		fail("no requests yet in " + *dir)
	}
	setupEnd := start.Add(setupDuration)

	type newArt struct {
		site, title, url, kind string
		delay                  time.Duration
	}
	var news []newArt
	// One article can be reached through several URLs (tracking params,
	// a changed slug): count it once, at its earliest discovery.
	var recs []crawl.Record
	readJSONL(filepath.Join(*dir, "articles.jsonl"), func(a crawl.Record) { recs = append(recs, a) })
	slices.SortStableFunc(recs, func(a, b crawl.Record) int { return a.DiscoveredAt.Compare(b.DiscoveredAt) })
	seen := map[string]bool{}
	dups := 0
	for _, a := range recs {
		k := articleKey(a)
		if seen[k] {
			dups++
			continue
		}
		seen[k] = true
		s := get(a.Site)
		if a.Status == 200 {
			s.fetched++
			if a.HasText {
				s.text++
			}
		}
		if a.Baseline {
			continue // already on the homepage at the start: reported, never counted
		}
		pub := measure.Published{At: a.PublishedAt, Source: a.PublishedSource, Day: a.PublishedDay}
		if a.PublishedSource == "" {
			pub = measure.LegacyPublished(a.Published) // written before published_source existed
		}
		class, d := measure.Classify(pub, a.DiscoveredAt, start)
		switch class {
		case measure.ClassUnknown:
			s.unk++
		case measure.ClassFuture:
			s.future++
		case measure.ClassResurfaced:
			s.resurf++
		default:
			s.new++
			if d > measure.LateAfter {
				s.late++
			}
			s.delays = append(s.delays, d)
			s.newest = a.Title
			news = append(news, newArt{a.Site, a.Title, a.URL, a.SourceKind, d})
		}
	}

	// Coverage: the newest site snapshot (the worker estimates it, see
	// measure.EstimateCoverage).
	readJSONL(filepath.Join(*dir, "stats.jsonl"), func(st crawl.SiteStats) {
		s := get(st.Site)
		s.cov = &st
	})

	for _, s := range stats {
		slices.SortFunc(s.reqTimes, func(a, b time.Time) int { return a.Compare(b) })
		j := 0
		for i, t := range s.reqTimes {
			if i > 0 && t.Before(setupEnd) && t.Sub(s.reqTimes[i-1]) < 999*time.Millisecond {
				s.setupTooClose++
			}
			for t.Sub(s.reqTimes[j]) >= time.Minute {
				j++
			}
			if !t.Before(setupEnd) && i-j+1 > s.steadyMaxMin {
				s.steadyMaxMin = i - j + 1
			}
		}
	}

	phase := "setup"
	if last.After(setupEnd) {
		phase = "steady"
	}
	fmt.Printf("run %s: started %s, running %s (%s)\n\n", *dir, start.Format("2006-01-02 15:04:05"),
		last.Sub(start).Round(time.Second), phase)

	names := make([]string, 0, len(stats))
	for n := range stats {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := stats[names[i]], stats[names[j]]
		if a.new != b.new {
			return a.new > b.new
		}
		return names[i] < names[j]
	})

	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "site\trpm\treqs\tok%\tbudget\tnew\tresurfaced\tunknown\tfuture\tdelay p50\tdelay p90\tlate%\tcoverage\tsingle%\ttext%\t")
	var tot siteStats
	var all []time.Duration
	for _, n := range names {
		s := stats[n]
		budget := "ok"
		if s.setupTooClose > 0 {
			budget = fmt.Sprintf("SETUP×%d", s.setupTooClose)
		}
		if s.rpm > 0 && s.steadyMaxMin > s.rpm {
			budget = fmt.Sprintf("OVER %d/%d", s.steadyMaxMin, s.rpm)
		}
		okPct := 0
		if s.reqs > 0 {
			okPct = 100 * s.ok / s.reqs
		}
		cov, single := "-", "-"
		if s.cov != nil {
			single = fmt.Sprintf("%.0f", s.cov.SingleSourcePct)
			if s.cov.CoveragePct != nil {
				cov = fmt.Sprintf("%.0f%% (%d/%.0f)", *s.cov.CoveragePct, s.cov.CoverageSeen, s.cov.CoverageTotal)
			}
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%s\t%d\t%d\t%d\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t\n", n, s.rpm, s.reqs, okPct, budget,
			s.new, s.resurf, s.unk, s.future, pct(s.delays, 50), pct(s.delays, 90),
			share(s.late, s.new), cov, single, share(s.text, s.fetched))
		tot.late += s.late
		tot.fetched += s.fetched
		tot.text += s.text
		tot.reqs += s.reqs
		tot.new += s.new
		tot.resurf += s.resurf
		tot.unk += s.unk
		tot.future += s.future
		all = append(all, s.delays...)
	}
	fmt.Fprintf(tw, "TOTAL\t\t%d\t\t\t%d\t%d\t%d\t%d\t%s\t%s\t%s\t\t\t%s\t\n", tot.reqs, tot.new, tot.resurf, tot.unk, tot.future,
		pct(all, 50), pct(all, 90), share(tot.late, tot.new), share(tot.text, tot.fetched))
	tw.Flush()
	fmt.Printf("\nlate%%: new articles found > %s after publication. coverage: seen ÷ capture–recapture estimate of articles published\n"+
		"(upper bound: the two sources are not independent). single%%: new articles only one source showed. text%%: fetched pages with main text.\n",
		measure.LateAfter)
	fmt.Printf("\n(%d duplicate records of the same article under another URL were counted once)\n", dups)

	printSources(*dir, names, func(site, kind string) []time.Duration {
		var ds []time.Duration
		for _, a := range news {
			if a.site == site && a.kind == kind {
				ds = append(ds, a.delay)
			}
		}
		return ds
	})

	if *list && len(news) > 0 {
		fmt.Println("\nnew articles:")
		for _, a := range news {
			fmt.Printf("  %8s  %-18s %s\n            %s\n", a.delay.Round(time.Second), a.site, trunc(a.title, 80), a.url)
		}
	}
}

// share is n of total as a whole percentage, "-" with no total.
func share(n, total int) string {
	if total == 0 {
		return "-"
	}
	return fmt.Sprintf("%d", 100*n/total)
}

func pct(d []time.Duration, p int) string {
	if len(d) == 0 {
		return "-"
	}
	s := slices.Clone(d)
	slices.Sort(s)
	v := s[(len(s)-1)*p/100]
	if v < 0 {
		return "-" + (-v).Round(time.Second).String()
	}
	return v.Round(time.Second).String()
}

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func readJSONL[T any](path string, fn func(T)) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		fail(err.Error())
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var v T
		if json.Unmarshal(sc.Bytes(), &v) == nil {
			fn(v)
		}
	}
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "report:", msg)
	os.Exit(1)
}

// articleKey identifies an article across URLs: its canonical URL, else its
// URL without utm_* tracking parameters.
func articleKey(a crawl.Record) string {
	raw := a.Canonical
	if raw == "" {
		raw = a.URL
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	for k := range q {
		if strings.HasPrefix(strings.ToLower(k), "utm_") {
			q.Del(k)
		}
	}
	u.RawQuery = q.Encode()
	u.Fragment = ""
	u.Host = strings.TrimPrefix(strings.ToLower(u.Host), "www.")
	u.Scheme = "https"
	return u.String()
}

// printSources shows, per site, every source from the newest snapshot in
// sources.jsonl: how often it shows articles first, by how much, and the
// share of the budget the scheduler gives it. delays returns the delays of
// the new articles a kind of source found first.
func printSources(dir string, names []string, delays func(site, kind string) []time.Duration) {
	latest := map[string]crawl.SourceStats{} // by site + url
	readJSONL(filepath.Join(dir, "sources.jsonl"), func(s crawl.SourceStats) { latest[s.Site+" "+s.URL] = s })
	if len(latest) == 0 {
		return
	}
	bySite := map[string][]crawl.SourceStats{}
	for _, s := range latest {
		bySite[s.Site] = append(bySite[s.Site], s)
	}
	fmt.Println("\nsources (newest snapshot; first share 0.5 = no data yet; delay = new articles this kind found first):")
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "site\t\tkind\tstate\tfirst share\tlead s\tlag s\tfirst\tlater\tnew/h\tbudget %\tpolls\tdelay p50\turl")
	for _, n := range names {
		ss := bySite[n]
		slices.SortFunc(ss, func(a, b crawl.SourceStats) int { return int(b.BudgetSharePct - a.BudgetSharePct) })
		for _, s := range ss {
			best := ""
			if s.Best {
				best = "BEST"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%.2f\t%.0f\t%.0f\t%d\t%d\t%.1f\t%.0f\t%d\t%s\t%s\n", n, best, s.Kind, s.State,
				s.FirstShare, s.LeadS, s.LagS, s.NewTotal, s.Seconds, s.RatePerH, s.BudgetSharePct, s.Polls,
				pct(delays(n, s.Kind), 50), trunc(s.URL, 70))
		}
	}
	tw.Flush()
}
