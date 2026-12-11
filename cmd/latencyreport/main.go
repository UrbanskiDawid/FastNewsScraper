// latencyreport answers, per site: what is the report latency of new
// articles, where does it go, and what would lower it. It reads the
// crawler's articles.jsonl and splits every new article's latency into the
// parts of LATENCY.md (internal/measure.Parts), then prints a Markdown
// report: one table for all sites, and one per site with every part.
//
//	go run ./cmd/latencyreport -data data/            # all sites
//	go run ./cmd/latencyreport -data data/ -site udn.com
//	go run ./cmd/latencyreport -data data/ -since 2h   # only articles reported in the last 2 h
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"exa-crawler/internal/measure"
)

// row is the part of an article record the report needs.
type row struct {
	Site         string    `json:"site"`
	Class        string    `json:"class"`
	ReportedAt   time.Time `json:"reported_at"`
	ReportDelayS *float64  `json:"report_delay_s"`
	DelayS       *float64  `json:"delay_s"`
	SiteLagS     *float64  `json:"site_lag_s"`
	PollGapS     *float64  `json:"poll_gap_s"`
	QueueS       *float64  `json:"queue_s"`
	BudgetWaitS  *float64  `json:"budget_wait_s"`
	FetchS       *float64  `json:"fetch_s"`
	ProcessS     *float64  `json:"process_s"`
	ParseMS      *float64  `json:"parse_ms"`
	TextMS       *float64  `json:"text_ms"`
	ClassifyMS   *float64  `json:"classify_ms"`
	PublishedMS  *float64  `json:"published_ms"`
	DedupeMS     *float64  `json:"dedupe_ms"`
}

// site collects one site's split articles.
type site struct {
	name   string
	totals []float64   // report_delay_s
	parts  [][]float64 // per part, per article (seconds)
	stages [][]float64 // processing stages (ms): parse, text, classify, timestamp, dedupe
	old    int         // new articles not split: from before the stage fields, or found on a source's first read
}

var stageNames = []string{"parse (tags + dates)", "main text", "classify", "timestamp", "dedupe"}

func main() {
	dir := flag.String("data", "data", "the crawler's data directory (articles.jsonl)")
	only := flag.String("site", "", "report one site in detail")
	sinceF := flag.Duration("since", 0, "only articles reported in this window (0 = all)")
	flag.Parse()

	f, err := os.Open(filepath.Join(*dir, "articles.jsonl"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer f.Close()
	var cut time.Time
	if *sinceF > 0 {
		cut = time.Now().Add(-*sinceF)
	}
	sites, err := read(f, *only, cut)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	report(os.Stdout, sites, *only != "")
}

func read(r io.Reader, only string, cut time.Time) ([]*site, error) {
	by := map[string]*site{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var a row
		if json.Unmarshal(sc.Bytes(), &a) != nil || a.Class != measure.ClassNew || a.ReportDelayS == nil {
			continue
		}
		if (only != "" && a.Site != only) || (!cut.IsZero() && a.ReportedAt.Before(cut)) {
			continue
		}
		s := by[a.Site]
		if s == nil {
			s = &site{name: a.Site, parts: make([][]float64, len(measure.PartNames)), stages: make([][]float64, len(stageNames))}
			by[a.Site] = s
		}
		parts, ok := measure.Parts(measure.Latency{DelayS: a.DelayS, SiteLagS: a.SiteLagS, PollGapS: a.PollGapS,
			QueueS: a.QueueS, BudgetWaitS: a.BudgetWaitS, FetchS: a.FetchS, ProcessS: a.ProcessS})
		if !ok {
			s.old++
			continue
		}
		s.totals = append(s.totals, *a.ReportDelayS)
		for i, v := range parts {
			s.parts[i] = append(s.parts[i], v)
		}
		for i, v := range []*float64{a.ParseMS, a.TextMS, a.ClassifyMS, a.PublishedMS, a.DedupeMS} {
			if v != nil {
				s.stages[i] = append(s.stages[i], *v)
			}
		}
	}
	out := make([]*site, 0, len(by))
	for _, s := range by {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return mean(out[i].totals) > mean(out[j].totals) })
	return out, sc.Err()
}

func report(w io.Writer, sites []*site, detail bool) {
	fmt.Fprintln(w, "# Where the latency goes")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "New articles only, report latency = published → reported, split into the parts of LATENCY.md. "+
		"Shares are of the average latency (averages add up, medians do not).")
	fmt.Fprintln(w)
	fmt.Fprint(w, "| site | split | p50 min | p90 min | avg min |")
	for _, n := range measure.PartNames {
		fmt.Fprintf(w, " %s %% |", n)
	}
	fmt.Fprintln(w, " biggest part |")
	fmt.Fprint(w, "|---|---|---|---|---|")
	for range measure.PartNames {
		fmt.Fprint(w, "---|")
	}
	fmt.Fprintln(w, "---|")
	for _, s := range sites {
		if len(s.totals) == 0 {
			fmt.Fprintf(w, "| %s | 0 (%d not split) |%s\n", s.name, s.old, strings.Repeat(" |", len(measure.PartNames)+4))
			continue
		}
		tot := mean(s.totals)
		fmt.Fprintf(w, "| %s | %d | %.1f | %.1f | %.1f |", s.name, len(s.totals), pct(s.totals, 0.5)/60, pct(s.totals, 0.9)/60, tot/60)
		avgs := make([]float64, len(s.parts))
		for i, p := range s.parts {
			avgs[i] = mean(p)
			fmt.Fprintf(w, " %.0f |", share(avgs[i], tot))
		}
		name, _ := measure.Bottleneck(avgs)
		fmt.Fprintf(w, " %s |\n", name)
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "## Next step per site")
	fmt.Fprintln(w)
	for _, s := range sites {
		if len(s.totals) == 0 {
			continue
		}
		avgs := make([]float64, len(s.parts))
		for i, p := range s.parts {
			avgs[i] = mean(p)
		}
		name, advice := measure.Bottleneck(avgs)
		fmt.Fprintf(w, "- **%s**: %.1f min average, %.0f%% of it %s → %s\n", s.name, mean(s.totals)/60, share(avgs[slices.Index(measure.PartNames, name)], mean(s.totals)), name, advice)
	}
	if !detail {
		return
	}
	for _, s := range sites {
		fmt.Fprintf(w, "\n## %s\n\n%d new articles split (%d not split: from before the stage fields, or found on a source's first read).\n\n", s.name, len(s.totals), s.old)
		fmt.Fprintln(w, "| part | p50 s | p90 s | avg s | % of latency | what it is |")
		fmt.Fprintln(w, "|---|---|---|---|---|---|")
		tot := mean(s.totals)
		for i, n := range measure.PartNames {
			p := s.parts[i]
			fmt.Fprintf(w, "| %s | %.1f | %.1f | %.1f | %.0f | %s |\n", n, pct(p, 0.5), pct(p, 0.9), mean(p), share(mean(p), tot), measure.Meaning[n])
		}
		fmt.Fprintln(w, "\nOur processing per fetched new article (ms):")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "| stage | p50 ms | p95 ms |")
		fmt.Fprintln(w, "|---|---|---|")
		for i, n := range stageNames {
			fmt.Fprintf(w, "| %s | %.2f | %.2f |\n", n, pct(s.stages[i], 0.5), pct(s.stages[i], 0.95))
		}
	}
}

func mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	t := 0.0
	for _, x := range v {
		t += x
	}
	return t / float64(len(v))
}

// pct is the q-quantile of v (nearest rank).
func pct(v []float64, q float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := slices.Clone(v)
	slices.Sort(s)
	return s[min(int(q*float64(len(s))), len(s)-1)]
}

func share(part, total float64) float64 {
	if total <= 0 {
		return 0
	}
	return 100 * part / total
}
