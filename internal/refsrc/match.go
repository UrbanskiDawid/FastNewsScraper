package refsrc

import (
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"exa-crawler/internal/page"
)

// Ours is one record of the crawler's articles.jsonl, the fields matching
// needs.
type Ours struct {
	Site         string            `json:"site"`
	URL          string            `json:"url"`
	Title        string            `json:"title"`
	SourceTitle  string            `json:"source_title"`
	Headline     string            `json:"headline"`
	Social       map[string]string `json:"social"`
	DiscoveredAt time.Time         `json:"discovered_at"`
	FetchedAt    time.Time         `json:"fetched_at"`
	ReportedAt   time.Time         `json:"reported_at"`
}

// reported is when we delivered the article: reported_at, or the fetch time
// for records written before reported_at existed.
func (o Ours) reported() time.Time {
	if !o.ReportedAt.IsZero() {
		return o.ReportedAt
	}
	if !o.FetchedAt.IsZero() {
		return o.FetchedAt
	}
	return o.DiscoveredAt
}

// Stats is one site's comparison with Google News over the window: the
// record behind the Crawler · Reference board (stream crawler_ref_stats).
// Every field is always set, so OpenObserve knows every column from the
// first row.
type Stats struct {
	Time time.Time `json:"time"`
	Site string    `json:"site"`
	// Items: Google News articles first listed in the window, published
	// during the run. Found: those we reported too.
	Items    int     `json:"items"`
	Found    int     `json:"found"`
	FoundPct float64 `json:"found_pct"`
	// LeadP50Min: median of (Google News first listed it − we reported it)
	// in minutes over LeadN found articles whose listing time is known;
	// positive = we were faster. 0 when LeadN < MinLead.
	LeadN      int     `json:"lead_n"`
	LeadP50Min float64 `json:"lead_p50_min"`
}

// Window and thresholds of a snapshot.
const (
	WindowLen   = 6 * time.Hour    // Google News items first listed in the last 6 h…
	Margin      = 30 * time.Minute // …except the last 30 min: time for us to report one it had first
	MinItems    = 10               // fewer Google News items: the site is skipped
	MinLead     = 10               // fewer timed matches: no lead (a few re-listed old stories would swing the median)
	MinTemplate = 3                // items sharing a title ending: templated pages, left out
	tailWords   = 3                // words of that ending
	Keep        = 24 * time.Hour   // how long articles are kept for matching
)

// Store holds our articles and the Google News items, per site. Safe for
// concurrent use.
type Store struct {
	mu    sync.Mutex
	ours  map[string]map[string]*Ours // site → key (URL or title) → first record
	items map[string]map[string]*Item // site → first title key → first sighting
}

func NewStore() *Store {
	return &Store{ours: map[string]map[string]*Ours{}, items: map[string]map[string]*Item{}}
}

// AddOurs indexes one of our records under its URL and every title key of
// its title, og:title, twitter:title, <h1> and the title its source gave
// the link (sitemap news:title, feed title). Google News shows the
// headline as first published or the <h1>, which pages often differ from
// in <title> (udn, bbc). The first record of a key wins.
func (s *Store) AddOurs(o Ours) {
	if o.Site == "" || o.URL == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.ours[o.Site]
	if m == nil {
		m = map[string]*Ours{}
		s.ours[o.Site] = m
	}
	keys := []string{page.Key(o.URL)}
	for _, t := range []string{o.Title, o.Social["og:title"], o.Social["twitter:title"], o.Headline, o.SourceTitle} {
		keys = append(keys, TitleKeys(t)...)
	}
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			m[k] = &o
		}
	}
}

// AddItems adds what one poll listed, stamped seen at; items listed before
// keep their first sighting. It returns the new ones.
func (s *Store) AddItems(items []Item, at time.Time, baseline bool) []Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	var fresh []Item
	for _, it := range items {
		keys := TitleKeys(it.Title)
		if len(keys) == 0 {
			continue
		}
		m := s.items[it.Site]
		if m == nil {
			m = map[string]*Item{}
			s.items[it.Site] = m
		}
		if _, ok := m[keys[0]]; ok {
			continue
		}
		if it.SeenAt.IsZero() {
			it.SeenAt, it.Baseline = at, baseline
		}
		m[keys[0]] = &it
		fresh = append(fresh, it)
	}
	return fresh
}

// match is our record for a Google News item, or nil.
func (s *Store) match(it *Item) *Ours {
	m := s.ours[it.Site]
	for _, k := range TitleKeys(it.Title) {
		if o := m[k]; o != nil {
			return o
		}
	}
	return nil
}

// Snapshot compares one site with Google News over the window ending now
// (see window). ok is false when there are fewer than MinItems: the site is
// then skipped.
func (s *Store) Snapshot(site string, now, runStart time.Time) (Stats, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Stats{Time: now, Site: site}
	var leads []float64
	for _, it := range s.window(site, now, runStart) {
		st.Items++
		o := s.match(it)
		if o == nil {
			continue
		}
		st.Found++
		if !it.Baseline {
			leads = append(leads, it.SeenAt.Sub(o.reported()).Minutes())
		}
	}
	if st.Items < MinItems {
		return st, false
	}
	st.FoundPct = round1(100 * float64(st.Found) / float64(st.Items))
	if st.LeadN = len(leads); st.LeadN >= MinLead {
		st.LeadP50Min = round1(median(leads))
	}
	return st, true
}

// Missed lists the items a Snapshot of site at now counts and finds no
// record of ours for, oldest listing first: where to look when found % is
// low.
func (s *Store) Missed(site string, now, runStart time.Time) []Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Item
	for _, it := range s.window(site, now, runStart) {
		if s.match(it) == nil {
			out = append(out, *it)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SeenAt.Before(out[j].SeenAt) })
	return out
}

// window is the site's Google News items a snapshot at now counts: first
// listed between WindowLen and Margin ago, published after runStart, and
// not templated pages: titles that end in the same words as MinTemplate
// or more of the window's items are generated pages, not articles ("X vs Y:
// League One stats & head-to-head" on bbc, "<show> 11 Aralık 2026 - Saat
// Kaçta Başlıyor? - TV Rehberi" on hurriyet).
func (s *Store) window(site string, now, runStart time.Time) []*Item {
	from, to := now.Add(-WindowLen), now.Add(-Margin)
	var in []*Item
	tails := map[string]int{}
	for _, it := range s.items[site] {
		if it.SeenAt.Before(from) || it.SeenAt.After(to) || (!it.PublishedAt.IsZero() && it.PublishedAt.Before(runStart)) {
			continue
		}
		in = append(in, it)
		if t := titleTail(it.Title); t != "" {
			tails[t]++
		}
	}
	out := in[:0]
	for _, it := range in {
		if t := titleTail(it.Title); t == "" || tails[t] < MinTemplate {
			out = append(out, it)
		}
	}
	return out
}

// titleTail is the normalised last tailWords words of a title, or "" when
// it has fewer. Scripts written without spaces (Chinese, Japanese, Thai)
// have no words to count: their spaces only set off section names, which
// real articles share ("…| 政治 | 要聞" on udn).
func titleTail(title string) string {
	for _, r := range title {
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar) {
			return ""
		}
	}
	w := strings.Fields(title)
	if len(w) <= tailWords {
		return ""
	}
	return NormTitle(strings.Join(w[len(w)-tailWords:], " "))
}

// Sites lists the sites that have Google News items.
func (s *Store) Sites() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for site := range s.items {
		out = append(out, site)
	}
	sort.Strings(out)
	return out
}

// Prune forgets what is older than Keep.
func (s *Store) Prune(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cut := now.Add(-Keep)
	for _, m := range s.ours {
		for k, o := range m {
			if o.DiscoveredAt.Before(cut) {
				delete(m, k)
			}
		}
	}
	for _, m := range s.items {
		for k, it := range m {
			if it.SeenAt.Before(cut) {
				delete(m, k)
			}
		}
	}
}

func median(xs []float64) float64 {
	sort.Float64s(xs)
	n := len(xs)
	if n%2 == 1 {
		return xs[n/2]
	}
	return (xs[n/2-1] + xs[n/2]) / 2
}

func round1(x float64) float64 {
	if x < 0 {
		return -float64(int64(-x*10+0.5)) / 10
	}
	return float64(int64(x*10+0.5)) / 10
}
