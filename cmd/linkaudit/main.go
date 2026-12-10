// linkaudit: replays the homepages recorded in a run's cache through the
// link classifier (page.LooksLikeArticle) and writes, per site, every
// same-site link with its verdict plus what is known about the page behind
// it (if the run fetched it): og:type and whether it has a publish date.
// Use it to check the classifier against real pages:
//
//	go run ./cmd/linkaudit -cache data/runs/<id>/cache -sites sites.yaml -out audit/
package main

import (
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"exa-crawler/internal/fetch"
	"exa-crawler/internal/measure"
	"exa-crawler/internal/page"
	"exa-crawler/internal/sites"
)

func main() {
	cacheDir := flag.String("cache", "", "run cache dir (contains <host>/ and snapshots/)")
	sitesPath := flag.String("sites", "sites.yaml", "site list")
	out := flag.String("out", "audit", "output dir: one <site>.tsv per site")
	blockPath := flag.String("blocklist", "", "URL blocklist; matching links get verdict BLOCK")
	flag.Parse()

	raw, err := os.ReadFile(*sitesPath)
	if err != nil {
		log.Fatal(err)
	}
	cfg, err := sites.Parse(raw)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		log.Fatal(err)
	}
	var bl *sites.Blocklist
	if *blockPath != "" {
		raw, err := os.ReadFile(*blockPath)
		if err != nil {
			log.Fatal(err)
		}
		if bl, err = sites.ParseBlocklist(raw); err != nil {
			log.Fatal(err)
		}
	}
	c := fetch.Cache{Dir: *cacheDir}
	hosts, _ := os.ReadDir(*cacheDir)

	for _, s := range cfg.Sites {
		homes := homepages(*cacheDir, hosts, s.Domain)
		links := map[string]bool{}
		for _, h := range homes {
			for _, l := range page.Links(h.FinalURL, h.Body, h.Header.Get("Content-Type")) {
				if u, err := url.Parse(l); err == nil && page.SameSite(u, s.Domain) {
					links[l] = true
				}
			}
		}
		sorted := make([]string, 0, len(links))
		for l := range links {
			sorted = append(sorted, l)
		}
		sort.Strings(sorted)

		f, err := os.Create(filepath.Join(*out, s.Domain+".tsv"))
		if err != nil {
			log.Fatal(err)
		}
		fmt.Fprintln(f, "verdict\tfetched\tog_type\thas_published\turl")
		keep, block := 0, 0
		for _, l := range sorted {
			u, _ := url.Parse(l)
			v := "DROP"
			if page.LooksLikeArticle(u) {
				v = "KEEP"
				keep++
				if bl.Blocked(l) {
					v = "BLOCK"
					keep--
					block++
				}
			}
			fetched, ogType, hasPub := "-", "", ""
			if r, err := c.Get(nil, l); err == nil {
				fetched = fmt.Sprint(r.Status)
				if r.Status == 200 {
					a := page.ParseArticle(r.Body, r.Header.Get("Content-Type"))
					ogType = a.Social["og:type"]
					p, _ := measure.ResolvePublished(a.Dates, a.Locale, l, r.FetchedAt, s)
					hasPub = p.Source
				}
			}
			fmt.Fprintf(f, "%s\t%s\t%s\t%s\t%s\n", v, fetched, ogType, hasPub, l)
		}
		f.Close()
		fmt.Printf("%-22s homepages=%-3d links=%-4d keep=%-4d block=%-4d drop=%d\n", s.Domain, len(homes), len(sorted), keep, block, len(sorted)-keep-block)
	}
}

// homepages returns every recorded homepage of domain: the timestamped
// snapshots plus the latest cached response for each host's "/".
func homepages(dir string, hosts []os.DirEntry, domain string) []*fetch.Response {
	var out []*fetch.Response
	same := func(h string) bool { return h == domain || strings.HasSuffix(h, "."+domain) }
	snaps, _ := os.ReadDir(filepath.Join(dir, "snapshots"))
	for _, h := range snaps {
		if !same(h.Name()) {
			continue
		}
		metas, _ := filepath.Glob(filepath.Join(dir, "snapshots", h.Name(), "*.json"))
		for _, m := range metas {
			if r := load(m, strings.TrimSuffix(m, ".json")+".html.gz", true); r != nil {
				out = append(out, r)
			}
		}
	}
	for _, h := range hosts {
		if !same(h.Name()) {
			continue
		}
		metas, _ := filepath.Glob(filepath.Join(dir, h.Name(), "*.json"))
		for _, m := range metas {
			r := load(m, strings.TrimSuffix(m, ".json")+".body", false)
			if r == nil {
				continue
			}
			if u, err := url.Parse(r.URL); err == nil && (u.Path == "" || u.Path == "/") && u.RawQuery == "" {
				out = append(out, r)
			}
		}
	}
	return out
}

func load(meta, body string, gz bool) *fetch.Response {
	raw, err := os.ReadFile(meta)
	if err != nil {
		return nil
	}
	var r fetch.Response
	if json.Unmarshal(raw, &r) != nil {
		return nil
	}
	f, err := os.Open(body)
	if err != nil {
		return nil
	}
	defer f.Close()
	var rd io.Reader = f
	if gz {
		zr, err := gzip.NewReader(f)
		if err != nil {
			return nil
		}
		rd = zr
	}
	if r.Body, err = io.ReadAll(rd); err != nil {
		return nil
	}
	return &r
}
