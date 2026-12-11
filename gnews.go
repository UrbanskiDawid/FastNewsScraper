package main

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Ref compares the crawler with Google News, live, for evaluation only.
// It searches Google News for each site's articles of the last hour, and
// every 5 minutes reports per site (stream crawler_ref):
//
//	found %  of the articles Google News listed, the share we reported too
//	lead     median of (Google News first listed it − we reported it),
//	         minutes; positive = we were faster
//
// Its client reaches news.google.com and nothing else, so it can never
// spend a crawled site's budget, and nothing it learns flows back into the
// crawler: it only reads our records. Google News links are its own
// redirects, so articles are matched by title.
type Ref struct {
	start  time.Time
	sites  []Site
	client *http.Client
	save   func(refItem)

	mu    sync.Mutex
	ours  map[string]map[string]time.Time // site → title key → when we reported it
	items map[string]map[string]*refItem  // site → title key → its first listing
}

const (
	refHost     = "news.google.com"
	refEvery    = 5 * time.Minute  // each site's search, and the snapshots
	refGap      = 3 * time.Second  // between two searches
	refWindow   = 6 * time.Hour    // a snapshot counts the items first listed 6 h…
	refMargin   = 30 * time.Minute // …to 30 min ago: time for us to report one Google News had first
	refKeep     = 24 * time.Hour
	refMinItems = 10 // fewer items in the window: no row for the site
	refMinLead  = 10 // fewer matches with a known listing time: no lead
)

// refItem is an article as Google News listed it (a line of gnews.jsonl).
type refItem struct {
	Site      string    `json:"site"`
	Title     string    `json:"title"`
	Published time.Time `json:"published_at,omitzero"`
	SeenAt    time.Time `json:"seen_at"` // the first search that listed it
	// Baseline: listed on a site's first search after a start, so when
	// Google News got it is unknown: it counts for found %, not for lead.
	Baseline bool `json:"baseline,omitempty"`
}

// RefStats is one site's comparison: a row of the crawler_ref stream.
type RefStats struct {
	Time     time.Time `json:"time"`
	Site     string    `json:"site"`
	Items    int       `json:"items"` // Google News articles in the window
	Found    int       `json:"found"` // of them, reported by us too
	FoundPct float64   `json:"found_pct"`
	LeadN    int       `json:"lead_n"`       // matches whose listing time is known
	LeadMin  float64   `json:"lead_p50_min"` // meaningful from refMinLead matches
	Pending  int       `json:"pending"`      // listed in the last refMargin: not counted yet
}

// newRef starts the comparison where the run left it: the Google News items
// and our records of the last refKeep.
func newRef(start time.Time, sites []Site, dir string) (*Ref, error) {
	r := &Ref{start: start, sites: sites, client: &http.Client{Timeout: time.Minute, Transport: onlyHost(refHost)},
		ours: map[string]map[string]time.Time{}, items: map[string]map[string]*refItem{}}
	cut := time.Now().Add(-refKeep)
	readJSONL(filepath.Join(dir, "gnews.jsonl"), func(it refItem) {
		if it.SeenAt.After(cut) {
			r.add(it)
		}
	})
	readJSONL(filepath.Join(dir, "articles.jsonl"), func(rec Record) {
		if rec.ReportedAt.After(cut) {
			r.addOurs(rec)
		}
	})
	var err error
	r.save, err = appender[refItem](filepath.Join(dir, "gnews.jsonl"))
	return r, err
}

// addOurs indexes one of our records under every title it carries: Google
// News shows the headline as first published or the <h1>, which a page's
// <title> often is not.
func (r *Ref) addOurs(rec Record) {
	if rec.Status != 200 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.ours[rec.Site]
	if m == nil {
		m = map[string]time.Time{}
		r.ours[rec.Site] = m
	}
	for _, t := range []string{rec.Title, rec.Social["og:title"], rec.Social["twitter:title"], rec.H1, rec.SourceTitle} {
		for _, k := range titleKeys(t) {
			if _, ok := m[k]; !ok {
				m[k] = rec.ReportedAt
			}
		}
	}
}

// add keeps an item's first listing; false if it was listed before.
func (r *Ref) add(it refItem) bool {
	keys := titleKeys(it.Title)
	if len(keys) == 0 {
		return false
	}
	m := r.items[it.Site]
	if m == nil {
		m = map[string]*refItem{}
		r.items[it.Site] = m
	}
	if _, ok := m[keys[0]]; ok {
		return false
	}
	m[keys[0]] = &it
	return true
}

// run searches each site every refEvery, refGap apart, and reports every
// refEvery, until ctx ends.
func (r *Ref) run(ctx context.Context, send func(RefStats)) {
	last, good := map[string]time.Time{}, map[string]time.Time{} // per site: the last search, the last good one
	var backoff time.Duration
	var pausedUntil time.Time
	search, snap := time.NewTicker(refGap), time.NewTicker(refEvery)
	defer search.Stop()
	defer snap.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-snap.C:
			r.snapshot(now, send)
		case now := <-search.C:
			site := ""
			for _, s := range r.sites {
				if now.Sub(last[s.Domain]) >= refEvery && (site == "" || last[s.Domain].Before(last[site])) {
					site = s.Domain
				}
			}
			if site == "" || now.Before(pausedUntil) {
				continue
			}
			last[site] = now
			items, err := r.search(ctx, site)
			switch {
			case errors.Is(err, errThrottled):
				backoff = min(max(2*backoff, 30*time.Second), 10*time.Minute)
				pausedUntil = now.Add(backoff)
				slog.Warn("google news throttled, backing off", "for", backoff.String())
				continue
			case err != nil:
				slog.Warn("google news search failed", "site", site, "err", err)
				continue
			}
			backoff = 0
			baseline := now.Sub(good[site]) > 2*refEvery // the first search after a start or a gap
			good[site] = now
			r.mu.Lock()
			for _, it := range items {
				it.SeenAt, it.Baseline = now, baseline
				if r.add(it) {
					r.save(it)
				}
			}
			r.mu.Unlock()
		}
	}
}

var errThrottled = errors.New("throttled")

// search asks Google News for the site's articles of the last hour, in the
// site's own edition.
func (r *Ref) search(ctx context.Context, site string) ([]refItem, error) {
	e := edition(site)
	q := url.Values{"q": {"site:" + site + " when:1h"}, "hl": {e[0]}, "gl": {e[1]}, "ceid": {e[2]}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+refHost+"/rss/search?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "news-crawler-evaluation/1.0 (low rate)")
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == 429 || resp.StatusCode == 503:
		return nil, errThrottled
	case resp.StatusCode != 200:
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	return parseGNews(body, site)
}

// onlyHost is a transport that refuses every host but one, redirects included.
type onlyHost string

func (h onlyHost) RoundTrip(req *http.Request) (*http.Response, error) {
	if !strings.EqualFold(req.URL.Hostname(), string(h)) {
		return nil, fmt.Errorf("refused: %s is not %s", req.URL.Hostname(), string(h))
	}
	return http.DefaultTransport.RoundTrip(req)
}

// parseGNews reads a Google News RSS answer. It drops items of other sites
// (site: is a hint, not a filter), cuts the " - Publisher" suffix, and drops
// titles repeated within the answer (comment pages) and titles that are no
// headline (topic pages such as "FRANJA DE GAZA").
func parseGNews(body []byte, site string) ([]refItem, error) {
	var rss struct {
		Items []struct {
			Title   string `xml:"title"`
			PubDate string `xml:"pubDate"`
			Source  struct {
				URL  string `xml:"url,attr"`
				Name string `xml:",chardata"`
			} `xml:"source"`
		} `xml:"channel>item"`
	}
	if err := xml.Unmarshal(body, &rss); err != nil {
		return nil, fmt.Errorf("google news: %w", err)
	}
	var out []refItem
	count := map[string]int{}
	for _, it := range rss.Items {
		if it.Source.URL != "" && !onSite(it.Source.URL, site) {
			continue
		}
		title := strings.TrimSpace(it.Title)
		if n := strings.TrimSpace(it.Source.Name); n != "" {
			title = strings.TrimSpace(strings.TrimSuffix(title, " - "+n))
		}
		pub, _ := parseTime(it.PubDate)
		out = append(out, refItem{Site: site, Title: title, Published: pub})
		count[normTitle(title)]++
	}
	return slices.DeleteFunc(out, func(it refItem) bool { return count[normTitle(it.Title)] > 1 || !headline(it.Title) }), nil
}

// snapshot reports every site with enough Google News items in the window.
func (r *Ref) snapshot(now time.Time, send func(RefStats)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prune(now)
	for _, s := range r.sites {
		st := RefStats{Time: now, Site: s.Domain}
		var leads []float64
		var missed []string
		in, pending := r.window(s.Domain, now)
		st.Pending = pending
		for _, it := range in {
			st.Items++
			at, ok := r.match(it)
			if !ok {
				missed = append(missed, it.Title)
				continue
			}
			st.Found++
			if !it.Baseline {
				leads = append(leads, it.SeenAt.Sub(at).Minutes())
			}
		}
		// Every site gets a row, so the comparison shows from the first
		// snapshot; the dashboard shows found % and lead from refMinItems and
		// refMinLead on.
		if st.Items > 0 {
			st.FoundPct = round1(100 * float64(st.Found) / float64(st.Items))
		}
		if st.LeadN = len(leads); st.LeadN > 0 {
			slices.Sort(leads)
			st.LeadMin = round1((leads[(len(leads)-1)/2] + leads[len(leads)/2]) / 2)
		}
		send(st)
		if st.Items < refMinItems {
			continue
		}
		slog.Info("google news", "site", s.Domain, "items", st.Items, "found_pct", st.FoundPct, "lead_n", st.LeadN,
			"missed", missed[:min(3, len(missed))])
	}
}

// window is the site's items a snapshot counts: first listed between
// refWindow and refMargin ago, published during the run, and not templated
// pages: titles ending in the same 3 words as 3 or more others ("X vs Y:
// League One stats & head-to-head", TV guides). pending: those listed in
// the last refMargin, counted later.
func (r *Ref) window(site string, now time.Time) (in []*refItem, pending int) {
	tails := map[string]int{}
	for _, it := range r.items[site] {
		switch {
		case it.SeenAt.Before(now.Add(-refWindow)) || !it.Published.IsZero() && it.Published.Before(r.start):
		case it.SeenAt.After(now.Add(-refMargin)):
			pending++
		default:
			in = append(in, it)
			tails[titleTail(it.Title)]++
		}
	}
	return slices.DeleteFunc(in, func(it *refItem) bool { t := titleTail(it.Title); return t != "" && tails[t] >= 3 }), pending
}

// match is when we reported the item, if we did.
func (r *Ref) match(it *refItem) (time.Time, bool) {
	for _, k := range titleKeys(it.Title) {
		if at, ok := r.ours[it.Site][k]; ok {
			return at, true
		}
	}
	return time.Time{}, false
}

func (r *Ref) prune(now time.Time) {
	cut := now.Add(-refKeep)
	for _, m := range r.ours {
		maps.DeleteFunc(m, func(_ string, at time.Time) bool { return at.Before(cut) })
	}
	for _, m := range r.items {
		maps.DeleteFunc(m, func(_ string, it *refItem) bool { return it.SeenAt.Before(cut) })
	}
}

func round1(x float64) float64 { return math.Round(x*10) / 10 }

// normTitle reduces a title to its letters and digits, lower case, after
// NFKC: "Nvidia’s chief: sales" and "Nvidia's Chief – Sales" are one key,
// and CJK titles need no word splitting.
func normTitle(s string) string {
	var b strings.Builder
	for _, r := range norm.NFKC.String(s) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// titleKeys are the keys a title is matched under: whole, and cut at its
// first and its last separator, since pages append the site name
// ("Headline - BBC News", "标题|标签_新浪新闻"). Keys under 8 characters are
// page names, not headlines.
func titleKeys(title string) []string {
	var keys []string
	add := func(s string) {
		if k := normTitle(s); utf8.RuneCountInString(k) >= 8 && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	title = strings.TrimSpace(title)
	add(title)
	first, last := -1, -1
	for _, sep := range []string{" - ", " | ", " – ", " — ", "｜", " :: ", "_", "|"} {
		if i := strings.Index(title, sep); i > 0 && (first < 0 || i < first) {
			first = i
		}
		last = max(last, strings.LastIndex(title, sep))
	}
	if first > 0 {
		add(title[:first])
	}
	if last > 0 {
		add(title[:last])
	}
	return keys
}

// headline reports whether a title reads as a headline: about 4 words, or
// 8 characters of a script written without spaces.
func headline(s string) bool {
	score, inWord := 0, false
	for _, r := range s {
		switch {
		case unbroken(r):
			score, inWord = score+1, false
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '\'' || r == '’':
			if !inWord {
				score += 2
			}
			inWord = true
		default:
			inWord = false
		}
	}
	return score >= 8
}

func unbroken(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// titleTail is the last 3 words of a title, normalised; "" for shorter
// titles and for scripts without spaces, whose spaces only set off section
// names real articles share.
func titleTail(title string) string {
	if strings.ContainsFunc(title, unbroken) {
		return ""
	}
	w := strings.Fields(title)
	if len(w) <= 3 {
		return ""
	}
	return normTitle(strings.Join(w[len(w)-3:], " "))
}

// edition is the Google News edition (hl, gl, ceid) that lists a site's
// articles: by site, else by country-code TLD, else US English.
func edition(site string) [3]string {
	if e, ok := siteEditions[site]; ok {
		return e
	}
	if e, ok := tldEditions[site[strings.LastIndex(site, ".")+1:]]; ok {
		return e
	}
	return [3]string{"en-US", "US", "US:en"}
}

var siteEditions = map[string][3]string{
	"sina.com.cn": {"zh-CN", "CN", "CN:zh-Hans"}, "eastmoney.com": {"zh-CN", "CN", "CN:zh-Hans"}, "ce.cn": {"zh-CN", "CN", "CN:zh-Hans"},
	"udn.com": {"zh-TW", "TW", "TW:zh-Hant"}, "chosun.com": {"ko", "KR", "KR:ko"}, "youm7.com": {"ar", "EG", "EG:ar"},
	"bbc.com": {"en-GB", "GB", "GB:en"}, "haberturk.com": {"tr", "TR", "TR:tr"}, "indiatimes.com": {"en-IN", "IN", "IN:en"},
	"newindianexpress.com": {"en-IN", "IN", "IN:en"}, "antaranews.com": {"id", "ID", "ID:id"},
	"zaobao.com.sg": {"en-SG", "SG", "SG:en"}, // the zh-Hans edition lists none of its articles
}

var tldEditions = map[string][3]string{
	"cn": {"zh-CN", "CN", "CN:zh-Hans"}, "tw": {"zh-TW", "TW", "TW:zh-Hant"}, "kr": {"ko", "KR", "KR:ko"},
	"jp": {"ja", "JP", "JP:ja"}, "in": {"en-IN", "IN", "IN:en"}, "id": {"id", "ID", "ID:id"}, "tr": {"tr", "TR", "TR:tr"},
	"eg": {"ar", "EG", "EG:ar"}, "es": {"es", "ES", "ES:es"}, "fr": {"fr", "FR", "FR:fr"}, "de": {"de", "DE", "DE:de"},
	"br": {"pt-BR", "BR", "BR:pt-419"}, "cl": {"es-419", "CL", "CL:es-419"}, "mx": {"es-419", "MX", "MX:es-419"},
	"uk": {"en-GB", "GB", "GB:en"}, "sg": {"en-SG", "SG", "SG:en"},
}
