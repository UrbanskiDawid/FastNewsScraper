package refsrc

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"exa-crawler/internal/sites"
)

func TestParseGNews(t *testing.T) {
	raw, err := os.ReadFile("testdata/gnews_bbc.xml")
	if err != nil {
		t.Fatal(err)
	}
	items, err := ParseGNews(raw, "bbc.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("got %d items", len(items))
	}
	it := items[0]
	if it.Title != "Huang says Nvidia will overhaul chip sales model amid smuggling concerns" {
		t.Errorf("publisher suffix not cut: %q", it.Title)
	}
	if want := time.Date(2026, 12, 11, 2, 42, 20, 0, time.UTC); !it.PublishedAt.Equal(want) {
		t.Errorf("pubDate = %v", it.PublishedAt)
	}
	if !it.SeenAt.IsZero() || !strings.HasPrefix(it.URL, "https://news.google.com/") {
		t.Errorf("item = %+v", it)
	}
}

// Dropped: other sites, titles repeated in one answer (sina's comment
// pages) and titles that are not headlines (elmundo's topic pages).
func TestParseGNewsDropsNonArticles(t *testing.T) {
	item := func(title, src, name string) string {
		return `<item><title>` + title + `</title><link>https://news.google.com/rss/articles/x</link><pubDate>Fri, 11 Dec 2026 02:42:20 GMT</pubDate><source url="` + src + `">` + name + `</source></item>`
	}
	raw := `<rss><channel>` +
		item("新浪跟帖_新浪网 - 新浪网", "https://comment5.news.sina.com.cn", "新浪网") +
		item("新浪跟帖_新浪网 - 新浪网", "https://comment5.news.sina.com.cn", "新浪网") +
		item("张凌赫为金靖把脉诊出喜脉 - 新浪网", "https://k.sina.com.cn", "新浪网") +
		item("某个别的网站的标题很长很长", "https://example.com", "x") + `</channel></rss>`
	items, err := ParseGNews([]byte(raw), "sina.com.cn")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Title != "张凌赫为金靖把脉诊出喜脉" {
		t.Fatalf("items = %+v", items)
	}
	raw = `<rss><channel>` + item("FRANJA DE GAZA - El Mundo", "https://www.elmundo.es", "El Mundo") +
		item("Javier Sánchez - El Mundo", "https://www.elmundo.es", "El Mundo") +
		item("El Gobierno aprueba la nueva ley de vivienda - El Mundo", "https://www.elmundo.es", "El Mundo") + `</channel></rss>`
	items, _ = ParseGNews([]byte(raw), "elmundo.es")
	if len(items) != 1 || items[0].Title != "El Gobierno aprueba la nueva ley de vivienda" {
		t.Fatalf("items = %+v", items)
	}
}

func TestQueryURL(t *testing.T) {
	u, _ := url.Parse((&GNews{}).QueryURL("udn.com"))
	if u.Host != "news.google.com" || u.Query().Get("q") != "site:udn.com when:1h" || u.Query().Get("ceid") != "TW:zh-Hant" {
		t.Errorf("url = %s", u)
	}
	if e := editionFor("example.es"); e.ceid != "ES:es" {
		t.Errorf("tld edition = %+v", e)
	}
	if e := editionFor("example.com"); e.ceid != "US:en" {
		t.Errorf("default edition = %+v", e)
	}
}

// The client must never reach a crawled site: its budget would be spent
// behind the crawler's back.
func TestClientRefusesCrawledSites(t *testing.T) {
	raw, err := os.ReadFile("../../sites.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := sites.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range cfg.Sites {
		for _, h := range []string{s.Domain, "www." + s.Domain} {
			if Allowed(h) {
				t.Errorf("%s is allowed", h)
			}
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("request reached a non-reference host")
	}))
	defer srv.Close()
	if _, err := NewClient().Get(srv.URL); err == nil {
		t.Error("request to a non-reference host was not refused")
	}
}

func TestTitleKeys(t *testing.T) {
	cases := []struct {
		ours, gnews string
		same        bool
	}{
		{"Huang says Nvidia will overhaul chip sales - BBC News", "Huang says Nvidia will overhaul chip sales", true},
		{"Nvidia’s chief: “sales”", "Nvidia's Chief - \"Sales\"", true},
		{"張凌赫為金靖把脈 | 聯合新聞網", "張凌赫為金靖把脈", true},
		// sina: headline, then tags, then the channel name.
		{"林诗栋2026年全年WTT单打赛事为何一冠难求？|WTT中国大满贯|混团世界杯_新浪新闻", "林诗栋2026年全年WTT单打赛事为何一冠难求？", true},
		{"律师解读反复造谣王一博恋情后果_新浪财经_新浪网", "律师解读反复造谣王一博恋情后果", true},
		{"ＡＢＣ　ｎｅｗｓ　ｔｏｄａｙ ２０２６", "abc news today 2026", true},
		{"Storm hits the coast tonight", "Storm hits the coast tomorrow", false},
	}
	for _, c := range cases {
		if got := shareKey(TitleKeys(c.ours), TitleKeys(c.gnews)); got != c.same {
			t.Errorf("%q vs %q: same = %v", c.ours, c.gnews, got)
		}
	}
	if k := TitleKeys("BBC News"); len(k) != 0 {
		t.Errorf("short page name gave keys %v", k)
	}
}

func shareKey(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

var (
	runStart = time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	now      = runStart.Add(10 * time.Hour)
)

// gn adds n Google News items for bbc.com, first listed at seen.
func gn(s *Store, prefix string, n int, seen time.Time, baseline bool) {
	var items []Item
	for i := range n {
		items = append(items, Item{Site: "bbc.com", Title: fmt.Sprintf("News about story %s %d", prefix, i), PublishedAt: seen.Add(-5 * time.Minute)})
	}
	s.AddItems(items, seen, baseline)
}

// ours adds our article for one of those titles, reported at reported, with
// the title in <title> or only in og:title.
func ours(s *Store, prefix string, i int, reported time.Time, og bool) {
	title := fmt.Sprintf("News about story %s %d - BBC News", prefix, i)
	o := Ours{Site: "bbc.com", URL: fmt.Sprintf("https://www.bbc.com/news/%s-%d", prefix, i), DiscoveredAt: reported.Add(-time.Minute), ReportedAt: reported}
	if og {
		o.Title, o.Social = "BBC", map[string]string{"og:title": title}
	} else {
		o.Title = title
	}
	s.AddOurs(o)
}

func TestSnapshot(t *testing.T) {
	s := NewStore()
	seen := now.Add(-2 * time.Hour)
	gn(s, "a", 20, seen, false)
	// We have 15 of the 20: 10 reported 10 min before Google News listed
	// them (one matched through og:title), 4 reported 4 min after it.
	for i := range 9 {
		ours(s, "a", i, seen.Add(-10*time.Minute), false)
	}
	ours(s, "a", 9, seen.Add(-10*time.Minute), true)
	for i := 10; i < 14; i++ {
		ours(s, "a", i, seen.Add(4*time.Minute), false)
	}
	ours(s, "a", 14, seen.Add(-10*time.Minute), false)
	// Outside the window: too new (listed 10 min ago), too old (8 h ago),
	// published before the run start.
	gn(s, "new", 5, now.Add(-10*time.Minute), false)
	gn(s, "old", 5, now.Add(-8*time.Hour), false)
	s.AddItems([]Item{{Site: "bbc.com", Title: "Story from before the run about the news", PublishedAt: runStart.Add(-time.Hour)}}, seen, false)

	st, ok := s.Snapshot("bbc.com", now, runStart)
	if !ok {
		t.Fatal("site skipped")
	}
	if st.Items != 20 || st.Found != 15 || st.FoundPct != 75 || st.LeadN != 15 || st.LeadP50Min != 10 {
		t.Errorf("stats = %+v", st)
	}
}

// A match that arrives later counts in the next snapshot: nothing is final.
func TestSnapshotLateMatchCounts(t *testing.T) {
	s := NewStore()
	seen := now.Add(-2 * time.Hour)
	gn(s, "a", 10, seen, false)
	if st, _ := s.Snapshot("bbc.com", now, runStart); st.Found != 0 {
		t.Fatalf("stats = %+v", st)
	}
	ours(s, "a", 0, seen.Add(20*time.Minute), false) // reported 20 min after Google News had it
	st, _ := s.Snapshot("bbc.com", now, runStart)
	if st.Found != 1 || st.LeadN != 1 || st.LeadP50Min != 0 { // 1 timed match: below MinLead, no lead
		t.Errorf("stats = %+v", st)
	}
}

func TestSnapshotSkipsThinSites(t *testing.T) {
	s := NewStore()
	gn(s, "a", MinItems-1, now.Add(-time.Hour), false)
	if _, ok := s.Snapshot("bbc.com", now, runStart); ok {
		t.Error("site with too few Google News items not skipped")
	}
	if _, ok := s.Snapshot("nowhere.com", now, runStart); ok {
		t.Error("unknown site not skipped")
	}
}

// Baseline items (first poll after a start) count for found %, not lead.
func TestSnapshotBaselineHasNoLead(t *testing.T) {
	s := NewStore()
	seen := now.Add(-2 * time.Hour)
	gn(s, "a", 10, seen, true)
	for i := range 10 {
		ours(s, "a", i, seen.Add(-time.Hour), false)
	}
	st, _ := s.Snapshot("bbc.com", now, runStart)
	if st.Found != 10 || st.LeadN != 0 || st.LeadP50Min != 0 {
		t.Errorf("stats = %+v", st)
	}
}

func TestAddItemsKeepsFirstSighting(t *testing.T) {
	s := NewStore()
	gn(s, "a", 1, now.Add(-3*time.Hour), false)
	if fresh := s.AddItems([]Item{{Site: "bbc.com", Title: "News about story a 0"}}, now, false); len(fresh) != 0 {
		t.Errorf("re-listed item counted as new: %+v", fresh)
	}
}

// Every field is in every row, so OpenObserve knows every column.
func TestStatsFieldsAlwaysPresent(t *testing.T) {
	raw, _ := json.Marshal(Stats{})
	var m map[string]any
	json.Unmarshal(raw, &m)
	for _, f := range []string{"time", "site", "items", "found", "found_pct", "lead_n", "lead_p50_min"} {
		if _, ok := m[f]; !ok {
			t.Errorf("field %s missing from %s", f, raw)
		}
	}
}

// Templated pages (match stats, TV listings) are left out; CJK titles that
// share only their section names are not.
func TestSnapshotDropsTemplatedPages(t *testing.T) {
	s := NewStore()
	seen := now.Add(-2 * time.Hour)
	gn(s, "a", 10, seen, false)
	var items []Item
	for i := range MinTemplate {
		items = append(items, Item{Site: "bbc.com", Title: fmt.Sprintf("Team %d vs Team %d: League One stats & head-to-head", i, i+1)})
	}
	for i := range MinTemplate {
		items = append(items, Item{Site: "bbc.com", Title: fmt.Sprintf("立委補選第%d次民調結果出爐| 政治 | 要聞", i)})
	}
	s.AddItems(items, seen, false)
	st, _ := s.Snapshot("bbc.com", now, runStart)
	if st.Items != 10+MinTemplate {
		t.Errorf("items = %d, want %d: the stats pages dropped, the CJK articles kept", st.Items, 10+MinTemplate)
	}
	if m := s.Missed("bbc.com", now, runStart); len(m) != st.Items-st.Found {
		t.Errorf("missed = %d, want %d", len(m), st.Items-st.Found)
	}
}

// Google News shows the headline as first published or the <h1>; a page
// whose <title> was edited still matches through those.
func TestMatchByHeadlineAndSourceTitle(t *testing.T) {
	s := NewStore()
	seen := now.Add(-2 * time.Hour)
	s.AddItems([]Item{
		{Site: "bbc.com", Title: "Why packaging is becoming collectable"},
		{Site: "bbc.com", Title: "守承諾與北市社工客廳會 蔣萬安說明"},
	}, seen, false)
	s.AddOurs(Ours{Site: "bbc.com", URL: "https://www.bbc.com/news/a", Title: "Why packaging has become collectable - BBC News", Headline: "Why packaging is becoming collectable"})
	s.AddOurs(Ours{Site: "bbc.com", URL: "https://udn.com/news/story/1", Title: "信守承諾與北市社工客廳會 | 聯合新聞網", SourceTitle: "守承諾與北市社工客廳會 蔣萬安說明"})
	if m := s.Missed("bbc.com", now, runStart); len(m) != 0 {
		t.Errorf("missed %v", m)
	}
}
