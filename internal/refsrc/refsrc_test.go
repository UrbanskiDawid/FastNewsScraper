package refsrc

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"exa-crawler/internal/sites"
)

func TestParseGDELT(t *testing.T) {
	raw, err := os.ReadFile("testdata/gdelt_bbc.json")
	if err != nil {
		t.Fatal(err)
	}
	items, err := ParseGDELT(raw, "bbc.com")
	if err != nil {
		t.Fatal(err)
	}
	// Kept: the bbc.com article. Dropped: another domain that contains the
	// name, bbc.co.uk, and a record with an unreadable seendate.
	if len(items) != 1 {
		t.Fatalf("got %d items: %+v", len(items), items)
	}
	it := items[0]
	if it.Ref != "gdelt" || !it.ByURL || it.URL != "https://www.bbc.com/news/articles/c0l1n2xyz9o" {
		t.Errorf("item = %+v", it)
	}
	if want := time.Date(2026, 12, 11, 2, 30, 0, 0, time.UTC); !it.SeenAt.Equal(want) {
		t.Errorf("seen = %v, want %v", it.SeenAt, want)
	}
}

func TestParseGDELTThrottleAndEmpty(t *testing.T) {
	if _, err := ParseGDELT([]byte("Please limit requests to one every 5 seconds or contact …"), "bbc.com"); err != ErrThrottled {
		t.Errorf("throttle text: err = %v", err)
	}
	if items, err := ParseGDELT([]byte("{}"), "bbc.com"); err != nil || len(items) != 0 {
		t.Errorf("empty: %v %v", items, err)
	}
}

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
	if it.ByURL || !it.SeenAt.IsZero() || !strings.HasPrefix(it.URL, "https://news.google.com/") {
		t.Errorf("item = %+v", it)
	}
}

func TestParseGNewsDropsOtherSitesAndGenericTitles(t *testing.T) {
	item := func(title, src string) string {
		return `<item><title>` + title + `</title><link>https://news.google.com/rss/articles/x</link><pubDate>Fri, 11 Dec 2026 02:42:20 GMT</pubDate><source url="` + src + `">新浪网</source></item>`
	}
	raw := `<rss><channel>` + item("新浪跟帖_新浪网 - 新浪网", "https://comment5.news.sina.com.cn") +
		item("新浪跟帖_新浪网 - 新浪网", "https://comment5.news.sina.com.cn") +
		item("张凌赫为金靖把脉诊出喜脉 - 新浪网", "https://k.sina.com.cn") +
		item("某个别的网站的标题很长很长", "https://example.com") + `</channel></rss>`
	items, err := ParseGNews([]byte(raw), "sina.com.cn")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Title != "张凌赫为金靖把脉诊出喜脉" {
		t.Fatalf("items = %+v", items)
	}
}

func TestQueryURLs(t *testing.T) {
	g := (&GDELT{}).QueryURL("udn.com")
	u, _ := url.Parse(g)
	if u.Host != "api.gdeltproject.org" || u.Query().Get("query") != "domain:udn.com" || u.Query().Get("timespan") != "45min" {
		t.Errorf("gdelt url = %s", g)
	}
	n := (&GNews{}).QueryURL("udn.com")
	u, _ = url.Parse(n)
	if u.Host != "news.google.com" || u.Query().Get("q") != "site:udn.com when:1h" || u.Query().Get("ceid") != "TW:zh-Hant" {
		t.Errorf("gnews url = %s", n)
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
	cfg, err := sites.Load("../../sites.yaml")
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
		a, b string
		same bool
	}{
		{"Huang says Nvidia will overhaul chip sales - BBC News", "Huang says Nvidia will overhaul chip sales", true},
		{"Nvidia’s chief: “sales”", "Nvidia's Chief - \"Sales\"", true},
		{"張凌赫為金靖把脈 | 聯合新聞網", "張凌赫為金靖把脈", true},
		{"张凌赫为金靖把脉诊出喜脉_新浪网", "张凌赫为金靖把脉诊出喜脉", true},
		{"ＡＢＣ　ｎｅｗｓ　ｔｏｄａｙ ２０２６", "abc news today 2026", true},
		{"Storm hits the coast tonight", "Storm hits the coast tomorrow", false},
	}
	for _, c := range cases {
		if got := shareKey(TitleKeys(c.a), TitleKeys(c.b)); got != c.same {
			t.Errorf("%q vs %q: same = %v", c.a, c.b, got)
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

var t0 = time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)

func newTestTracker() *Tracker {
	tr := NewTracker(t0, 3*time.Hour, map[string]time.Duration{"gdelt": 15 * time.Minute, "gnews": 5 * time.Minute})
	tr.Polled("gdelt", "bbc.com", t0, 45*time.Minute)
	tr.Polled("gnews", "bbc.com", t0, time.Hour)
	return tr
}

func ours(path, title, class string, disc time.Time) Ours {
	return Ours{Site: "bbc.com", URL: "https://www.bbc.com" + path, Title: title, Class: class,
		DiscoveredAt: disc, ReportedAt: disc.Add(time.Minute), PublishedAt: disc.Add(-2 * time.Minute)}
}

func bySide(rows []Row) map[string][]Row {
	m := map[string][]Row{}
	for _, r := range rows {
		m[r.Ref+"/"+r.Side] = append(m[r.Ref+"/"+r.Side], r)
	}
	return m
}

func TestFinalise(t *testing.T) {
	tr := newTestTracker()
	at := t0.Add(time.Hour)
	// a: both references have it; we reported at 01:01, GDELT saw it 01:30
	// (we were first), Google News listed it at 01:00 (a tie within 5 min).
	tr.AddOurs(ours("/news/a", "Storm hits the coast tonight - BBC News", "new", at))
	tr.AddRef([]Item{{Ref: "gdelt", Site: "bbc.com", URL: "http://bbc.com/news/a", Title: "x", SeenAt: at.Add(30 * time.Minute), ByURL: true}}, at, false)
	tr.AddRef([]Item{{Ref: "gnews", Site: "bbc.com", URL: "https://news.google.com/rss/articles/A", Title: "Storm hits the coast tonight"}}, at, false)
	// b: only ours. c: only GDELT. d: GDELT has an old article of ours.
	tr.AddOurs(ours("/news/b", "Only we found this one", "new", at))
	tr.AddRef([]Item{{Ref: "gdelt", Site: "bbc.com", URL: "https://www.bbc.com/news/c", Title: "c", SeenAt: at, ByURL: true}}, at, false)
	tr.AddOurs(ours("/news/d", "An older story rotated back", "resurfaced", at))
	tr.AddRef([]Item{{Ref: "gdelt", Site: "bbc.com", URL: "https://www.bbc.com/news/d", Title: "d", SeenAt: at, ByURL: true}}, at, false)

	if rows := tr.Finalise(at.Add(2 * time.Hour)); len(rows) != 0 {
		t.Fatalf("judged before the settle window: %+v", rows)
	}
	rows := tr.Finalise(at.Add(4 * time.Hour))
	m := bySide(rows)
	if len(m["gdelt/both"]) != 2 || len(m["gdelt/ours_only"]) != 1 || len(m["gdelt/ref_only"]) != 1 {
		t.Fatalf("gdelt rows: %+v", m)
	}
	for _, r := range m["gdelt/both"] {
		switch r.OurURL {
		case "https://www.bbc.com/news/a":
			if r.Outcome != "we_first" || *r.LeadS != 29*60 || r.MatchBy != "url" || !r.OurNew {
				t.Errorf("a: %+v lead %v", r, *r.LeadS)
			}
		case "https://www.bbc.com/news/d":
			if r.OurClass != "resurfaced" || r.OurNew {
				t.Errorf("d: %+v", r)
			}
		}
	}
	if r := m["gnews/both"]; len(r) != 1 || r[0].Outcome != "tie" || r[0].MatchBy != "title" {
		t.Errorf("gnews both: %+v", r)
	}
	if r := m["gnews/ours_only"]; len(r) != 1 || r[0].OurURL != "https://www.bbc.com/news/b" {
		t.Errorf("gnews ours_only: %+v", r)
	}
	if again := tr.Finalise(at.Add(5 * time.Hour)); len(again) != 0 {
		t.Errorf("judged twice: %+v", again)
	}
}

func TestFinaliseSkipsWhatTheReferenceCouldNotSee(t *testing.T) {
	tr := NewTracker(t0, 3*time.Hour, nil)
	// GDELT started watching at 05:00 (first poll 05:45, 45 min lookback):
	// our article from 02:00 is not held against it.
	tr.Polled("gdelt", "bbc.com", t0.Add(5*time.Hour+45*time.Minute), 45*time.Minute)
	tr.AddOurs(ours("/news/early", "Found before the reference watched", "new", t0.Add(2*time.Hour)))
	// An item from before the run start is not a miss.
	tr.AddRef([]Item{{Ref: "gdelt", Site: "bbc.com", URL: "https://www.bbc.com/news/old", Title: "old", SeenAt: t0.Add(-time.Hour), ByURL: true}}, t0, false)
	if rows := tr.Finalise(t0.Add(12 * time.Hour)); len(rows) != 0 {
		t.Fatalf("rows: %+v", rows)
	}
}

func TestFinaliseLateSideIsNotCountedTwice(t *testing.T) {
	tr := newTestTracker()
	at := t0.Add(time.Hour)
	tr.AddOurs(ours("/news/a", "Storm hits the coast tonight", "new", at))
	rows := tr.Finalise(at.Add(3*time.Hour + time.Minute))
	if m := bySide(rows); len(m["gdelt/ours_only"]) != 1 {
		t.Fatalf("rows: %+v", rows)
	}
	// GDELT lists it 5 h later: too late, already judged ours_only.
	tr.AddRef([]Item{{Ref: "gdelt", Site: "bbc.com", URL: "https://www.bbc.com/news/a", Title: "a", SeenAt: at.Add(5 * time.Hour), ByURL: true}}, at.Add(5*time.Hour), false)
	if rows := tr.Finalise(at.Add(9 * time.Hour)); len(rows) != 0 {
		t.Errorf("counted twice: %+v", rows)
	}
}

func TestStateSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	at := t0.Add(time.Hour)
	tr := newTestTracker()
	tr.AddOurs(ours("/news/a", "Storm hits the coast tonight", "new", at))
	tr.AddRef([]Item{{Ref: "gdelt", Site: "bbc.com", URL: "https://www.bbc.com/news/c", Title: "c", SeenAt: at, ByURL: true}}, at, false)
	first := tr.Finalise(at.Add(4 * time.Hour))
	if len(first) != 3 { // gdelt ours_only + ref_only, gnews ours_only
		t.Fatalf("first: %+v", first)
	}
	if err := tr.Save(path); err != nil {
		t.Fatal(err)
	}
	re := NewTracker(t0, 3*time.Hour, nil)
	if err := re.Load(path); err != nil {
		t.Fatal(err)
	}
	re.AddOurs(ours("/news/a", "Storm hits the coast tonight", "new", at)) // re-read from articles.jsonl
	if rows := re.Finalise(at.Add(5 * time.Hour)); len(rows) != 0 {
		t.Errorf("judged again after restart: %+v", rows)
	}
}

// Google News items on the first poll were listed at an unknown time: they
// count for volume, not for who was first.
func TestBaselineItemsHaveNoLead(t *testing.T) {
	tr := newTestTracker()
	at := t0.Add(time.Hour)
	pub := at.Add(-20 * time.Minute)
	tr.AddOurs(ours("/news/a", "Storm hits the coast tonight", "new", at))
	tr.AddRef([]Item{{Ref: "gnews", Site: "bbc.com", URL: "https://news.google.com/rss/articles/A", Title: "Storm hits the coast tonight", PublishedAt: pub}}, at.Add(30*time.Minute), true)
	rows := bySide(tr.Finalise(at.Add(4 * time.Hour)))["gnews/both"]
	if len(rows) != 1 {
		t.Fatalf("rows: %+v", rows)
	}
	r := rows[0]
	if r.Outcome != "unknown" || r.LeadS != nil || r.RefLatencyS != nil || !r.RefSeenAt.Equal(pub) {
		t.Errorf("baseline row: %+v", r)
	}
}
