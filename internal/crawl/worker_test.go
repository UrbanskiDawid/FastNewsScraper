package crawl

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"exa-crawler/internal/fetch"
	"exa-crawler/internal/sites"
)

type fakeHome struct{ body string }

func (f fakeHome) Get(_ context.Context, u string) (*fetch.Response, error) {
	return &fetch.Response{URL: u, FinalURL: u, Status: 200, FetchedAt: time.Now(),
		Header: http.Header{"Content-Type": {"text/html"}}, Body: []byte(f.body)}, nil
}

func captureLog(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func TestNoArticleLinksIsAnError(t *testing.T) {
	buf := captureLog(t)
	w := New(sites.Site{Domain: "example.com", RPM: 5}, Config{Transport: fakeHome{`<a href="/about">About</a>`}})
	w.pollHome(context.Background())
	w.pollHome(context.Background()) // throttled: no second error
	if n := strings.Count(buf.String(), `level=ERROR msg="no article links on homepage"`); n != 1 {
		t.Fatalf("want 1 error, got %d:\n%s", n, buf)
	}
}

func TestStaleSiteIsAnError(t *testing.T) {
	buf := captureLog(t)
	w := New(sites.Site{Domain: "example.com", RPM: 5, P10: 8}, Config{})
	now := time.Now()
	w.lastNewLink = now
	w.checkStale(now.Add(29 * time.Minute))
	if strings.Contains(buf.String(), "no new articles") {
		t.Fatalf("too early: %s", buf)
	}
	w.checkStale(now.Add(31 * time.Minute))
	w.checkStale(now.Add(40 * time.Minute)) // throttled
	if n := strings.Count(buf.String(), `level=ERROR msg="no new articles"`); n != 1 {
		t.Fatalf("want 1 error, got %d:\n%s", n, buf)
	}
}

func TestStaleAfter(t *testing.T) {
	for p10, want := range map[int]time.Duration{0: 3 * time.Hour, 1: 3 * time.Hour, 4: 45 * time.Minute, 8: 30 * time.Minute, 54: 30 * time.Minute} {
		if got := staleAfter(p10); got != want {
			t.Errorf("staleAfter(%d) = %v, want %v", p10, got, want)
		}
	}
}

// seqHome serves homepage i on the i-th homepage poll and a plain article
// page for any other URL, and records the order of requests.
type seqHome struct {
	pages []string
	polls int
	log   []string
}

func (s *seqHome) Get(_ context.Context, u string) (*fetch.Response, error) {
	body := `<html><head><meta property="article:published_time" content="2020-01-01T00:00:00Z"></head></html>`
	if u == "https://example.com/" {
		body = s.pages[min(s.polls, len(s.pages)-1)]
		s.polls++
		s.log = append(s.log, "home")
	} else {
		s.log = append(s.log, u[strings.LastIndex(u, "/")+1:])
	}
	return &fetch.Response{URL: u, FinalURL: u, Status: 200, FetchedAt: time.Now(),
		Header: http.Header{"Content-Type": {"text/html"}}, Body: []byte(body)}, nil
}

func TestStartupArticlesReportedButNotNew(t *testing.T) {
	captureLog(t)
	links := func(ids ...string) string {
		var b strings.Builder
		for _, id := range ids {
			b.WriteString(`<a href="/news/2026/12/10/story-` + id + `">x</a>`)
		}
		return b.String()
	}
	tr := &seqHome{pages: []string{links("a1", "a2", "a3"), links("a1", "a2", "a3", "n1")}}
	var got []Record
	// Steady state from the start: the backlog gets every third request.
	w := New(sites.Site{Domain: "example.com", RPM: 60}, Config{Transport: tr, NoDiscovery: true,
		SetupUntil: time.Now().Add(-time.Second), RunStart: time.Now(), Emit: func(r Record) { got = append(got, r) }})
	ctx := fetch.WithBudget(context.Background(), w.budget)
	for range 9 {
		w.step(ctx)
	}
	want := "home home story-n1 home home story-a1 home home story-a2" // n1 (new) jumps the startup backlog
	if s := strings.Join(tr.log, " "); s != want {
		t.Fatalf("request order\n got %s\nwant %s", s, want)
	}
	for _, r := range got {
		startup := r.URL != "https://example.com/news/2026/12/10/story-n1"
		if r.Baseline != startup || (startup && r.Class != "startup") || (!startup && r.Class == "startup") {
			t.Errorf("%s: baseline=%v class=%s", r.URL, r.Baseline, r.Class)
		}
		// Every record carries its latency stages (LATENCY.md).
		if r.DequeuedAt.IsZero() || r.QueueS == nil || r.BudgetWaitS == nil || r.FetchS == nil || r.ProcessS == nil ||
			r.ParseMS == nil || r.TextMS == nil || r.ClassifyMS == nil || r.PublishedMS == nil || r.DedupeMS == nil || r.Attempts != 1 {
			t.Errorf("%s: latency stages missing: %+v", r.URL, r)
		}
		if r.DequeuedAt.Before(r.DiscoveredAt) || r.ReportedAt.Before(r.FetchedAt) {
			t.Errorf("%s: stage times out of order: discovered %v dequeued %v fetched %v reported %v", r.URL, r.DiscoveredAt, r.DequeuedAt, r.FetchedAt, r.ReportedAt)
		}
	}
}

func TestHealth(t *testing.T) {
	buf := captureLog(t)
	tr := &seqHome{pages: []string{
		`<a href="/news/2026/12/10/story-a1">x</a>`,
		`<a href="/news/2026/12/10/story-a1">x</a>`,
		`<a href="/news/2026/12/10/story-a1">x</a><a href="/news/2026/12/10/story-n1">x</a>`,
		`<html>challenge</html>`,
	}}
	w := New(sites.Site{Domain: "example.com", RPM: 60, P10: 8}, Config{Transport: tr, RunStart: time.Now()})
	check := func(step, state, reason string) {
		t.Helper()
		if w.healthState != state || w.healthReason != reason {
			t.Fatalf("%s: got %s %q, want %s %q", step, w.healthState, w.healthReason, state, reason)
		}
	}
	check("before first poll", HealthUnhealthy, "no homepage poll yet")
	w.pollHome(context.Background())
	check("startup links only", HealthStarting, "homepage ok, waiting for the first new article")
	w.pollHome(context.Background())
	check("still nothing new", HealthStarting, "homepage ok, waiting for the first new article")
	w.pollHome(context.Background())
	check("first new article", HealthOK, "ok")
	w.pollHome(context.Background()) // loads, but no article links (e.g. a bot challenge)
	check("no article links", HealthUnhealthy, "no article links on homepage")
	w.homeProblem = ""
	if st, why := w.health(w.lastNewLink.Add(31 * time.Minute)); st != HealthUnhealthy || !strings.HasPrefix(why, "no new articles for 31 min") {
		t.Fatalf("stale: %s %q", st, why)
	}
	for _, want := range []string{`msg="worker starting" site=example.com`, `msg="worker healthy" site=example.com`,
		`msg="worker unhealthy" site=example.com reason="no article links on homepage"`} {
		if strings.Count(buf.String(), want) != 1 {
			t.Errorf("want exactly one %s in log:\n%s", want, buf)
		}
	}
}

func TestStartingTurnsUnhealthyWhenNothingNew(t *testing.T) {
	captureLog(t)
	tr := &seqHome{pages: []string{`<a href="/news/2026/12/10/story-a1">x</a>`}}
	w := New(sites.Site{Domain: "example.com", RPM: 60, P10: 8}, Config{Transport: tr})
	w.pollHome(context.Background())
	if st, why := w.health(w.lastNewLink.Add(31 * time.Minute)); st != HealthUnhealthy || !strings.HasPrefix(why, "no new articles") {
		t.Fatalf("got %s %q", st, why)
	}
}

func TestHealthBadStatus(t *testing.T) {
	captureLog(t)
	w := New(sites.Site{Domain: "example.com", RPM: 60}, Config{Transport: statusHome(202)})
	w.pollHome(context.Background())
	if w.healthState != HealthUnhealthy || w.healthReason != "challenged (status 202 on homepage), backing off 30s, 1 in a row" {
		t.Fatalf("got %s %q", w.healthState, w.healthReason)
	}
}

type statusHome int

func (s statusHome) Get(_ context.Context, u string) (*fetch.Response, error) {
	return &fetch.Response{URL: u, FinalURL: u, Status: int(s), Header: http.Header{}, Body: []byte("x")}, nil
}

func TestBackoffOnChallenge(t *testing.T) {
	buf := captureLog(t)
	waf := `<script>window.awsWafCookieDomainList = []</script>`
	tr := &statusSeq{statuses: []int{202, 202, 202, 200}, bodies: []string{waf, waf, waf, `<a href="/news/2026/12/10/story-a1">x</a>`}}
	w := New(sites.Site{Domain: "example.com", RPM: 60}, Config{Transport: tr})
	var cools []time.Duration
	reasons := []string{
		"challenged (status 202 challenge page), backing off 30s, 1 in a row",
		"challenged (status 202 challenge page), backing off 1m0s, 2 in a row",
		"challenged (status 202 challenge page), backing off 2m0s, 3 in a row",
		"homepage ok, waiting for the first new article", // challenge cleared: back to the normal checks
	}
	for i := range 4 {
		start := time.Now()
		w.pollHome(context.Background())
		cools = append(cools, w.budget.CoolingUntil().Sub(start).Round(time.Second))
		if w.healthReason != reasons[i] || (i < 3) != (w.healthState == HealthUnhealthy) {
			t.Fatalf("poll %d: health %s %q, want %q", i+1, w.healthState, w.healthReason, reasons[i])
		}
	}
	if want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute}; cools[0] != want[0] || cools[1] != want[1] || cools[2] != want[2] {
		t.Fatalf("cool-offs %v, want %v", cools[:3], want)
	}
	if w.strikes != 0 || !strings.Contains(buf.String(), `msg="challenge cleared"`) {
		t.Fatalf("a good homepage must end the streak: strikes=%d\n%s", w.strikes, buf)
	}
	if backoff(10) != backoffMax {
		t.Fatalf("backoff not capped: %v", backoff(10))
	}
}

// statusSeq answers the i-th request with statuses[i] and bodies[i].
type statusSeq struct {
	statuses []int
	bodies   []string
	n        int
}

func (s *statusSeq) Get(_ context.Context, u string) (*fetch.Response, error) {
	i := min(s.n, len(s.statuses)-1)
	s.n++
	return &fetch.Response{URL: u, FinalURL: u, Status: s.statuses[i], FetchedAt: time.Now(),
		Header: http.Header{"Content-Type": {"text/html"}}, Body: []byte(s.bodies[i])}, nil
}

func TestChallengedArticleMakesSiteUnhealthy(t *testing.T) {
	captureLog(t)
	waf := `<script>window.awsWafCookieDomainList = []</script>`
	home := `<a href="/news/2026/12/10/story-a1">x</a>`
	tr := &statusSeq{statuses: []int{200, 200, 202}, bodies: []string{home, home + `<a href="/news/2026/12/10/story-n1">x</a>`, waf}}
	w := New(sites.Site{Domain: "example.com", RPM: 60}, Config{Transport: tr, RunStart: time.Now(), Emit: func(Record) {}})
	w.pollHome(context.Background())
	w.pollHome(context.Background()) // n1 is new: worker proven
	if w.healthState != HealthOK {
		t.Fatalf("want ok, got %s %q", w.healthState, w.healthReason)
	}
	w.fetchArticle(context.Background(), pop(&w.queue)) // answered with a challenge page
	if w.healthState != HealthUnhealthy || !strings.HasPrefix(w.healthReason, "challenged (status 202 challenge page), backing off 30s") {
		t.Fatalf("want unhealthy after a challenged article, got %s %q", w.healthState, w.healthReason)
	}
	if len(w.queue) != 1 {
		t.Fatalf("challenged article should be retried after the cool-off, queue=%d", len(w.queue))
	}
}
