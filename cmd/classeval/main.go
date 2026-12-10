// classeval replays recorded runs through the article classifier
// (page.Classify) and the link Learner, offline: it shows how many links a
// run would have skipped, and which pages were judged not to be articles,
// for checking by hand.
//
//	classeval -runs data/runs -out /tmp/classeval
//
// For every run it reads articles.jsonl, the article pages in cache/, and
// the homepages (cache/ and cache/snapshots/) for the text each link was
// shown with. Links are replayed per site in fetch order, as the crawler
// met them. Writes <out>/pages.tsv (one row per fetched page) and prints a
// summary per site.
package main

import (
	"bufio"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"exa-crawler/internal/crawl"
	"exa-crawler/internal/fetch"
	"exa-crawler/internal/measure"
	"exa-crawler/internal/page"
)

type rec struct {
	Site      string    `json:"site"`
	URL       string    `json:"url"`
	Source    string    `json:"source"`
	Status    int       `json:"status"`
	FetchedAt time.Time `json:"fetched_at"`
}

type siteSum struct {
	pages, articles, notArticles       int // unique pages across runs
	replayed, skipped, skippedArticles int // links replayed, per run
	props                              map[string]int
}

func main() {
	runs := flag.String("runs", "data/runs", "runs directory")
	out := flag.String("out", "classeval-out", "output directory")
	only := flag.String("site", "", "only this site")
	flag.Parse()
	if err := os.MkdirAll(*out, 0o755); err != nil {
		log.Fatal(err)
	}
	tsv, err := os.Create(filepath.Join(*out, "pages.tsv"))
	if err != nil {
		log.Fatal(err)
	}
	defer tsv.Close()
	fmt.Fprintln(tsv, "run\tsite\tskipped\tkind\tprops\ttemplate\turl\ttitle\th1\tanchor")

	dirs, _ := filepath.Glob(filepath.Join(*runs, "*"))
	sums := map[string]*siteSum{}
	seenURL := map[string]bool{} // unique pages across runs, for the summary
	for _, dir := range dirs {
		recs := readRecords(filepath.Join(dir, "articles.jsonl"))
		if len(recs) == 0 {
			continue
		}
		cache := fetch.Cache{Dir: filepath.Join(dir, "cache")}
		anchors := readAnchors(cache, recs)
		bySite := map[string][]rec{}
		for _, r := range recs {
			if r.Status == 200 && (*only == "" || r.Site == *only) {
				bySite[r.Site] = append(bySite[r.Site], r)
			}
		}
		for site, rs := range bySite {
			slices.SortStableFunc(rs, func(a, b rec) int { return a.FetchedAt.Compare(b.FetchedAt) })
			l := crawl.NewLearner()
			done := map[string]bool{}
			for _, r := range rs {
				if done[r.URL] {
					continue
				}
				done[r.URL] = true
				resp, err := cache.Get(nil, r.URL)
				if err != nil {
					continue
				}
				a := page.ParseArticle(resp.Body, resp.Header.Get("Content-Type"))
				ev := page.Evidence{Anchor: anchors[r.URL], URLDated: measure.URLDated(r.URL)}
				skipped := l.Skip(r.URL, ev.Anchor)
				var kind page.Kind
				var props []string
				if skipped {
					ev.Shared = l.SharedTitle // judged as it would have been, without learning from it
					kind, props = page.Classify(a, ev)
				} else {
					kind, props = l.Classify(r.URL, a, ev)
				}
				fmt.Fprintf(tsv, "%s\t%s\t%v\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", filepath.Base(dir), site, skipped, kind,
					strings.Join(props, ","), page.Template(r.URL), r.URL, clean(a.Title), clean(a.H1), clean(ev.Anchor))
				s := sums[site]
				if s == nil {
					s = &siteSum{props: map[string]int{}}
					sums[site] = s
				}
				s.replayed++
				if skipped {
					s.skipped++
					if kind == page.KindArticle {
						s.skippedArticles++
					}
				}
				if seenURL[r.URL] {
					continue
				}
				seenURL[r.URL] = true
				s.pages++
				if kind == page.KindArticle {
					s.articles++
				} else {
					s.notArticles++
				}
				for _, p := range props {
					s.props[p]++
				}
			}
		}
	}
	report(sums)
}

func report(sums map[string]*siteSum) {
	sites := make([]string, 0, len(sums))
	for s := range sums {
		sites = append(sites, s)
	}
	slices.SortFunc(sites, func(a, b string) int { return cmp.Compare(sums[b].pages, sums[a].pages) })
	props := []string{page.PropDeclared, page.PropTitle, page.PropH1, page.PropDated, page.PropLinked, page.PropText, page.PropListing}
	// pages/art/not: unique pages; skipped, skip% (of links replayed) and
	// skip-art (skipped links whose page is an article): summed over runs.
	fmt.Printf("%-22s %6s %6s %6s %8s %7s %9s", "site", "pages", "art", "not", "skipped", "skip%", "skip-art")
	for _, p := range props {
		fmt.Printf(" %8s", p)
	}
	fmt.Println()
	var tot siteSum
	links := 0
	for _, name := range sites {
		s := sums[name]
		fmt.Printf("%-22s %6d %6d %6d %8d %6.1f%% %9d", name, s.pages, s.articles, s.notArticles, s.skipped, pct(s.skipped, s.replayed), s.skippedArticles)
		for _, p := range props {
			fmt.Printf(" %7.0f%%", pct(s.props[p], s.pages))
		}
		fmt.Println()
		tot.pages += s.pages
		tot.articles += s.articles
		tot.notArticles += s.notArticles
		tot.skipped += s.skipped
		tot.skippedArticles += s.skippedArticles
		links += s.replayed
	}
	fmt.Printf("%-22s %6d %6d %6d %8d %6.1f%% %9d\n", "TOTAL", tot.pages, tot.articles, tot.notArticles, tot.skipped, pct(tot.skipped, links), tot.skippedArticles)
}

func pct(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return 100 * float64(a) / float64(b)
}

func clean(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 120 {
		s = string(r[:120])
	}
	return s
}

func readRecords(path string) []rec {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []rec
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var r rec
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			out = append(out, r)
		}
	}
	return out
}

// readAnchors returns, for every link on the run's homepages, the longest
// text it was shown with: from the homepages in the cache (the last copy)
// and every snapshot.
func readAnchors(cache fetch.Cache, recs []rec) map[string]string {
	out := map[string]string{}
	add := func(base string, body []byte, ct string) {
		for _, l := range page.LinksText(base, body, ct) {
			if len(l.Text) > len(out[l.URL]) {
				out[l.URL] = l.Text
			}
		}
	}
	sources := map[string]bool{}
	for _, r := range recs {
		sources[r.Source] = true
	}
	for s := range sources {
		if resp, err := cache.Get(nil, s); err == nil {
			add(cmp.Or(resp.FinalURL, s), resp.Body, resp.Header.Get("Content-Type"))
		}
	}
	metas, _ := filepath.Glob(filepath.Join(cache.Dir, "snapshots", "*", "*.json"))
	for _, m := range metas {
		var resp fetch.Response
		raw, err := os.ReadFile(m)
		if err != nil || json.Unmarshal(raw, &resp) != nil {
			continue
		}
		f, err := os.Open(strings.TrimSuffix(m, ".json") + ".html.gz")
		if err != nil {
			continue
		}
		zr, err := gzip.NewReader(f)
		if err == nil {
			if body, err := io.ReadAll(zr); err == nil {
				add(cmp.Or(resp.FinalURL, resp.URL), body, resp.Header.Get("Content-Type"))
			}
		}
		f.Close()
	}
	return out
}
