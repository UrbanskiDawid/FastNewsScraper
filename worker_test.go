package main

import (
	"math"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC) // the run start in these tests

func testWorker() *Worker {
	return &Worker{site: Site{Domain: "x.com", RPM: 6}, runStart: t0, state: state{Seen: map[string]int64{}}}
}

func queued(w *Worker) []string {
	var out []string
	for _, p := range w.Queue {
		out = append(out, strings.TrimPrefix(p.URL, "https://x.com/"))
	}
	return out
}

func TestIngest(t *testing.T) {
	w := testWorker()
	s := &Source{URL: "https://x.com/rss", Kind: "feed"}
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }

	// The first read is the baseline: only items dated during the run count.
	w.ingest(s, []item{
		{url: "https://x.com/undated"},
		{url: "https://x.com/before", published: at(-5)},
		{url: "https://x.com/during", published: at(5)},
	}, at(10))
	if got := queued(w); len(got) != 1 || got[0] != "during" || !w.Queue[0].PrevOK.IsZero() {
		t.Fatalf("baseline queued %v (prev %v), want [during] with no previous answer", got, w.Queue[0].PrevOK)
	}

	// Later reads: every unseen link counts, unless dated over oldSlack before the start.
	w.Queue = nil
	w.ingest(s, []item{
		{url: "https://x.com/fresh"},
		{url: "https://x.com/resurfaced", published: at(-120)},
		{url: "https://x.com/late", published: at(-30)}, // listed late: no age cutoff
		{url: "https://x.com/undated?utm_source=x"},     // seen, under another URL
	}, at(20))
	if got := strings.Join(queued(w), " "); got != "late fresh" {
		t.Errorf("queued %q, want the bottom of the page first: \"late fresh\"", got)
	}
	if !w.Queue[0].PrevOK.Equal(at(10)) || s.Firsts != 3 || !s.LastOK.Equal(at(20)) {
		t.Errorf("prev %v, firsts %d, last ok %v", w.Queue[0].PrevOK, s.Firsts, s.LastOK)
	}
}

func TestPick(t *testing.T) {
	now := t0.Add(time.Hour)
	w := testWorker()
	busy := &Source{URL: "busy", LastPoll: now.Add(-10 * time.Minute), FirstsD: 20, HoursD: 1}
	quiet := &Source{URL: "quiet", LastPoll: now.Add(-50 * time.Minute)}
	w.Sources = []*Source{quiet, busy}
	for i := 1; i < exploreOne; i++ {
		if s := w.pick(now); s != busy {
			t.Fatalf("poll %d picked %s, want busy: the most first finds waiting", i, s.URL)
		}
	}
	if s := w.pick(now); s != quiet {
		t.Errorf("poll %d picked %s, want quiet: the stalest", exploreOne, s.URL)
	}
}

func TestSplitAddsUp(t *testing.T) {
	pub := t0
	at := func(s float64) time.Time { return pub.Add(time.Duration(s * float64(time.Second))) }
	for _, c := range []struct {
		name         string
		prev         time.Time
		lag, pollGap float64
	}{
		{"listed between two polls", at(100), 100, 200},
		{"first read of the source", time.Time{}, 0, 300},
		{"previous answer before publication", at(-50), 0, 300},
	} {
		l := split(pub, c.prev, at(300), at(320), at(323.5), at(323.6), 2500)
		sum := l.SiteLagS + l.PollGapS + l.QueueS + l.BudgetWaitS + l.FetchS + l.ProcessS
		if math.Abs(sum-l.ReportDelayS) > 1e-9 || math.Abs(l.ReportDelayS-323.6) > 1e-9 {
			t.Errorf("%s: parts add to %v, report delay %v, want 323.6", c.name, sum, l.ReportDelayS)
		}
		if l.SiteLagS != c.lag || l.PollGapS != c.pollGap || l.QueueS != 20 || l.BudgetWaitS != 2.5 || math.Abs(l.FetchS-1) > 1e-9 {
			t.Errorf("%s: %+v", c.name, *l)
		}
	}
}

func TestClassify(t *testing.T) {
	for _, c := range []struct {
		r    Record
		want string
	}{
		{Record{Status: 404}, "failed"},
		{Record{Status: 200}, "unknown"},
		{Record{Status: 200, Article: Article{PublishedAt: t0.Add(-time.Minute)}}, "old"},
		{Record{Status: 200, Article: Article{PublishedAt: t0}}, "new"},
	} {
		c.r.classify(t0)
		if c.r.Class != c.want || (c.r.Latency != nil) != (c.want == "new") {
			t.Errorf("class %s (latency %v), want %s", c.r.Class, c.r.Latency, c.want)
		}
	}
}

func TestParseArticle(t *testing.T) {
	page := `<html><head><title>Rains flood the city | X News</title>
<link rel="canonical" href="/news/rains-flood-the-city-123456">
<meta name="description" content="Streets closed.">
<meta property="og:title" content="Rains flood the city">
<meta property="og:image" content="https://x.com/i.jpg">
<meta name="twitter:card" content="summary">
<meta property="article:published_time" content="2026-12-11T13:00:00+01:00">
<script type="application/ld+json">{"@type":"NewsArticle","datePublished":"2026-12-11T11:58:00Z","dateModified":"2026-12-11T12:30:00Z"}</script>
</head><body><nav><p>Home News Sport Weather Video Live and a long navigation paragraph</p></nav>
<h1>Rains flood the city</h1><time datetime="2026-12-11T09:00:00Z">old</time>
<article><p>Heavy rain flooded the old town on Thursday, closing streets and schools across the district.</p>
<p>The weather service expects more rain overnight, and residents were told to stay at home.</p></article>
<footer><p>© X News. All rights reserved. Terms, privacy, cookies and contact.</p></footer></body></html>`
	a := parseArticle([]byte(page), "text/html; charset=utf-8", "https://x.com/news/rains-flood-the-city-123456?utm_source=rss",
		time.Time{}, time.Time{}, t0.Add(time.Hour))
	want := Article{Canonical: "https://x.com/news/rains-flood-the-city-123456", Title: "Rains flood the city", Description: "Streets closed.",
		H1: "Rains flood the city", PublishedAt: t0.Add(-2 * time.Minute), PublishedFrom: "jsonld", ModifiedAt: t0.Add(30 * time.Minute)}
	if a.Canonical != want.Canonical || a.Title != want.Title || a.Description != want.Description || a.H1 != want.H1 ||
		!a.PublishedAt.Equal(want.PublishedAt) || a.PublishedFrom != want.PublishedFrom || !a.ModifiedAt.Equal(want.ModifiedAt) {
		t.Errorf("got %+v\nwant %+v", a, want)
	}
	if a.Social["og:image"] != "https://x.com/i.jpg" || a.Social["twitter:card"] != "summary" || len(a.Social) != 4 {
		t.Errorf("social %v", a.Social)
	}
	if !strings.HasPrefix(a.Text, "Heavy rain flooded") || !strings.HasSuffix(a.Text, "stay at home.") || strings.Contains(a.Text, "rights") {
		t.Errorf("text %q", a.Text)
	}

	// A page rendered in the browser: the text is in its scripts' JSON.
	app := `<html><body><div id="app"></div><script>window.state={"content_elements":[
{"content":"서울 도심에 폭우가 내려 학교가 휴교하고 도로가 통제되었다고 시 당국이 오늘 오후 기자회견에서 밝혔다.","type":"text"},
{"content":"https://img.x.com/a.jpg","type":"image"},{"content":"기상청은 밤사이 수도권에 비가 더 내릴 것으로 내다봤다.","type":"text"}]}</script></body></html>`
	if a := parseArticle([]byte(app), "", "https://x.com/a", time.Time{}, time.Time{}, t0); !strings.HasPrefix(a.Text, "서울") ||
		!strings.HasSuffix(a.Text, "내다봤다.") || strings.Contains(a.Text, "http") {
		t.Errorf("script text %q", a.Text)
	}

	// Without JSON-LD the meta time counts; a time after the fetch is a zone bug.
	page = strings.Replace(page, `"datePublished":"2026-12-11T11:58:00Z"`, `"datePublished":"2026-12-11T23:00:00Z"`, 1)
	if a := parseArticle([]byte(page), "", "https://x.com/a", time.Time{}, time.Time{}, t0.Add(time.Hour)); a.PublishedFrom != "meta" || !a.PublishedAt.Equal(t0) {
		t.Errorf("published %v from %s, want %v from meta", a.PublishedAt, a.PublishedFrom, t0)
	}
}

func TestQueueStats(t *testing.T) {
	w := testWorker()
	s := &Source{URL: "https://x.com/rss", LastOK: t0}
	w.ingest(s, []item{{url: "https://x.com/a"}, {url: "https://x.com/b"}}, t0.Add(time.Minute))
	w.publish()
	if st := w.stats(t0.Add(3 * time.Minute)); st.Queue != 2 || st.OldestS != 120 {
		t.Errorf("stats %+v, want 2 queued, the oldest for 120 s", st)
	}
	w.Queue = nil
	w.publish()
	if st := w.stats(t0); st.Queue != 0 || st.OldestS != 0 {
		t.Errorf("empty queue: %+v", st)
	}
}
