package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseGNews(t *testing.T) {
	body := `<rss><channel>
<item><title>Rains flood the city as schools close - X News</title><pubDate>Thu, 11 Dec 2026 12:00:00 GMT</pubDate><source url="https://www.x.com">X News</source></item>
<item><title>Another site's story about the rain today - Y</title><source url="https://y.com">Y</source></item>
<item><title>FRANJA DE GAZA - X News</title><source url="https://x.com">X News</source></item>
<item><title>Live comments on the match tonight - X News</title><source url="https://x.com">X News</source></item>
<item><title>Live comments on the match tonight - X News</title><source url="https://x.com">X News</source></item>
<item><title>서울 도심에 폭우로 학교 휴교 - 조선일보</title><source url="https://www.x.com">조선일보</source></item>
</channel></rss>`
	items, err := parseGNews([]byte(body), "x.com")
	if err != nil || len(items) != 2 {
		t.Fatalf("parseGNews = %+v, %v; want the 2 headlines of x.com", items, err)
	}
	if items[0].Title != "Rains flood the city as schools close" || !items[0].Published.Equal(time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("first item %+v", items[0])
	}
}

func TestTitleKeysMatch(t *testing.T) {
	for _, c := range []struct {
		ours, theirs string
		match        bool
	}{
		{"Nvidia’s chief: sales rise | X News", "Nvidia's Chief – Sales Rise", true},
		{"标题新闻今日要闻发布|标签_新浪新闻", "标题新闻今日要闻发布", true},
		{"Weather - X News", "Weather - Y News", false}, // under 8 characters: a page name
		{"Rains flood the city", "Rains flood the town", false},
	} {
		got := false
		for _, a := range titleKeys(c.ours) {
			for _, b := range titleKeys(c.theirs) {
				got = got || a == b
			}
		}
		if got != c.match {
			t.Errorf("%q ~ %q: %v, want %v (keys %q, %q)", c.ours, c.theirs, got, c.match, titleKeys(c.ours), titleKeys(c.theirs))
		}
	}
}

// The Google News client must never reach a crawled site: that would spend
// its budget outside the fetcher.
func TestGuardRefusesCrawledSites(t *testing.T) {
	sites, err := readSites("sites.txt")
	if err != nil || len(sites) < 19 {
		t.Fatalf("sites.txt: %d sites, %v", len(sites), err)
	}
	guard := onlyHost(refHost)
	for _, s := range sites {
		for _, u := range []string{"https://" + s.Domain + "/", "https://www." + s.Domain + "/rss"} {
			req, _ := http.NewRequest(http.MethodGet, u, nil)
			if _, err := guard.RoundTrip(req); err == nil || !strings.Contains(err.Error(), "refused") {
				t.Errorf("%s: not refused (%v)", u, err)
			}
		}
	}
}

func TestSnapshot(t *testing.T) {
	now := t0.Add(3 * time.Hour)
	r := &Ref{start: t0, sites: []Site{{Domain: "x.com"}}, ours: map[string]map[string]time.Time{}, items: map[string]map[string]*refItem{}}
	words := strings.Fields("alpha bravo charlie delta echo foxtrot golf hotel india juliet kilo lima")
	for i, w := range words {
		title := "City council votes on the plan " + w
		seen := now.Add(-time.Hour)
		r.add(refItem{Site: "x.com", Title: title, Published: t0.Add(time.Hour), SeenAt: seen, Baseline: i == 0})
		if i < 11 { // we reported 11 of the 12, 5 minutes before Google News listed them
			r.addOurs(Record{Site: "x.com", Status: 200, Article: Article{Title: title + " - X News"}, ReportedAt: seen.Add(-5 * time.Minute)})
		}
	}
	r.add(refItem{Site: "x.com", Title: "Too recent a story to count yet", Published: now, SeenAt: now.Add(-time.Minute)})
	var got []RefStats
	r.snapshot(now, func(s RefStats) { got = append(got, s) })
	if len(got) != 1 {
		t.Fatalf("snapshot sent %d rows", len(got))
	}
	if s := got[0]; s.Items != 12 || s.Found != 11 || s.FoundPct != 91.7 || s.LeadN != 10 || s.LeadMin != 5 || s.Pending != 1 {
		t.Errorf("snapshot %+v", s)
	}
}

func TestShipperSendsEventTime(t *testing.T) {
	var mu sync.Mutex
	var got []map[string]any
	var path, user string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		path, user = r.URL.Path, r.Header.Get("Authorization")
		json.Unmarshal(b, &got)
	}))
	defer srv.Close()
	t.Setenv("OO_URL", srv.URL)
	t.Setenv("OO_USER", "u")
	t.Setenv("OO_TOKEN", "t")
	s := newShipper()
	s.Send("crawler_ref", t0, RefStats{Site: "x.com", Items: 3})
	s.Close()
	mu.Lock()
	defer mu.Unlock()
	if path != "/api/default/crawler_ref/_json" || user == "" || len(got) != 1 {
		t.Fatalf("posted %v to %s", got, path)
	}
	if got[0]["_timestamp"] != float64(t0.UnixMicro()) || got[0]["site"] != "x.com" || got[0]["items"] != float64(3) {
		t.Errorf("record %v", got[0])
	}
	var nilShipper *Shipper
	nilShipper.Send("x", t0, RefStats{}) // ships nothing, does not panic
	nilShipper.Close()
}
