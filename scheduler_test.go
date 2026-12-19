package main

import (
	"context"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC) // the run start in these tests

// The budget holds on the wire: grants follow earliest(), each request
// leaves up to maxGrantAge after its grant (later ones are void), and still
// setup sends are ≥ 1 s apart and no 60 s window ending at a steady send
// holds more than rpm sends, setup ones included. After the first steady
// minute, use stays within 2 % of rpm.
func TestBudgetOnTheWire(t *testing.T) {
	for _, rpm := range []int{2, 5, 30} {
		b := budget{rpm: rpm, setupUntil: t0.Add(setupFor)}
		var sends []time.Time
		steady := 0
		for now := t0; now.Before(t0.Add(setupFor + 20*time.Minute)); {
			for at := b.earliest(now); at.After(now); at = b.earliest(now) {
				now = at // as wait() does: sleep, then check again (the phase may have changed)
			}
			b.take(now)
			send := now.Add(time.Duration(rand.Int64N(int64(maxGrantAge))))
			sends = append(sends, send)
			if !now.Before(b.setupUntil) {
				if now.After(b.setupUntil.Add(time.Minute)) { // the first steady minute is conservative on purpose
					steady++
				}
				n := 0
				for _, s := range sends {
					if send.Sub(s) < time.Minute {
						n++
					}
				}
				if n > rpm {
					t.Fatalf("rpm %d: %d sends in the 60 s before %s", rpm, n, send.Sub(t0))
				}
			} else if n := len(sends); n > 1 && send.Sub(sends[n-2]) < time.Second {
				t.Fatalf("rpm %d: setup sends %s apart", rpm, send.Sub(sends[n-2]))
			}
			now = now.Add(time.Millisecond)
		}
		if want := rpm * 19; steady < want*98/100 {
			t.Errorf("rpm %d: %d steady requests in 19 min, want about %d", rpm, steady, want)
		}
	}
}

func TestBudgetCrawlDelayAndCoolOff(t *testing.T) {
	b := budget{rpm: 30, minGap: 10 * time.Second, grants: []time.Time{t0}}
	if got := b.earliest(t0); got.Sub(t0) != 10*time.Second+maxGrantAge {
		t.Errorf("crawl delay: next at +%s", got.Sub(t0))
	}
	b = budget{rpm: 30}
	for i, want := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute} {
		if d := b.pushBack(t0, 0); d != want {
			t.Errorf("strike %d: cool-off %s, want %s", i+1, d, want)
		}
	}
	if d := b.pushBack(t0, time.Hour); d != 30*time.Minute {
		t.Errorf("Retry-After is capped at 30 min, got %s", d)
	}
}

func testSite(t *testing.T) *site {
	st, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return newSite(Site{Domain: "x.com", RPM: 6}, t0, st, nil)
}

func queued(s *site) []string {
	var out []string
	for _, q := range s.Queue {
		out = append(out, strings.TrimPrefix(q.URL, "https://x.com/"))
	}
	return out
}

func TestIngest(t *testing.T) {
	s, ctx := testSite(t), context.Background()
	src := &Source{URL: "https://x.com/rss", Kind: kindFeed}
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }

	// The first read is the baseline: only items dated during the run count.
	s.ingest(ctx, src, []Item{
		{URL: "https://x.com/undated"},
		{URL: "https://x.com/before", Published: at(-5)},
		{URL: "https://x.com/during", Published: at(5)},
	}, at(10))
	if got := queued(s); len(got) != 1 || got[0] != "during" || !s.Queue[0].Article.PrevOK.IsZero() {
		t.Fatalf("baseline queued %v, want [during] with no previous answer", got)
	}

	// Later reads: every unseen link counts, unless dated over oldSlack before the start.
	s.Queue = nil
	s.ingest(ctx, src, []Item{
		{URL: "https://x.com/fresh"},
		{URL: "https://x.com/resurfaced", Published: at(-120)},
		{URL: "https://x.com/late", Published: at(-30)}, // listed late: no age cutoff
		{URL: "https://x.com/undated?utm_source=x"},     // seen, under another URL
	}, at(20))
	if got := strings.Join(queued(s), " "); got != "late fresh" {
		t.Errorf("queued %q, want the bottom of the page first: \"late fresh\"", got)
	}
	if !s.Queue[0].Article.PrevOK.Equal(at(10)) || src.Firsts != 3 || !src.LastOK.Equal(at(20)) {
		t.Errorf("prev %v, firsts %d, last ok %v", s.Queue[0].Article.PrevOK, src.Firsts, src.LastOK)
	}
}

// What a read queued is stored with its seen marks at once, not at the
// next periodic save: a site started again from the store, without save(),
// still has it queued.
func TestIngestSurvivesCrash(t *testing.T) {
	s, ctx := testSite(t), context.Background()
	src := s.Sources[0]
	src.LastOK = t0
	s.ingest(ctx, src, []Item{{URL: "https://x.com/news/2026/a-story"}}, t0.Add(time.Minute))
	again := newSite(s.Site, t0, s.store, nil) // no save(): as after a kill
	if got := queued(again); len(got) != 1 || got[0] != "news/2026/a-story" {
		t.Fatalf("queued after the crash %v, want the story", got)
	}
}

// Every site belongs to exactly one shard, and an unsharded scheduler has
// them all.
func TestShards(t *testing.T) {
	sites, err := readSites("sites.txt")
	if err != nil {
		t.Fatal(err)
	}
	per := make([]int, 3)
	for _, d := range sites {
		n := 0
		for i := range per {
			if (shard{i, 3}).has(d.Domain) {
				n++
				per[i]++
			}
		}
		if n != 1 || !(shard{0, 1}).has(d.Domain) {
			t.Errorf("%s is in %d of 3 shards", d.Domain, n)
		}
	}
	if slices.Contains(per, 0) {
		t.Errorf("sites per shard %v: one is empty", per)
	}
}

// A site stops taking grants with twice a timeout's worth of tasks out
// (rpm 6: 6), takes them again as answers come back, and counts a task
// unanswered for sentTTL as lost.
func TestBusy(t *testing.T) {
	s, now := testSite(t), t0.Add(time.Hour)
	for range 6 {
		s.sent = append(s.sent, now)
	}
	if !s.busy(now) {
		t.Fatal("6 out at rpm 6: not busy")
	}
	s.apply(context.Background(), Parsed{Task: Task{Kind: kindFeed, Of: "gone"}, Status: 200})
	if s.busy(now) {
		t.Fatal("still busy after an answer")
	}
	s.sent = append(s.sent, now)
	if !s.busy(now) || s.busy(now.Add(sentTTL+time.Second)) {
		t.Error("lost tasks are never dropped")
	}
}

// A new discovery round forgets candidates probed over triedTTL ago, and
// keeps the recent ones.
func TestTriedExpires(t *testing.T) {
	s, now := testSite(t), t0.Add(30*24*time.Hour)
	s.Tried = map[string]time.Time{"old": now.Add(-triedTTL - time.Hour), "recent": now.Add(-time.Hour)}
	s.discoveryDue(now)
	if _, ok := s.Tried["old"]; ok || len(s.Tried) != 1 {
		t.Errorf("tried %v, want only the recent one", s.Tried)
	}
}

// Any normal answer, a redirect too, ends a 429 streak.
func TestStrikesReset(t *testing.T) {
	s := testSite(t)
	s.strikes = 3
	s.apply(context.Background(), Parsed{Task: Task{Kind: kindFeed, Of: "gone"}, Status: 301, Location: "https://x.com/b"})
	if s.strikes != 0 {
		t.Errorf("strikes %d after a 301", s.strikes)
	}
}

// robots.txt goes first on every host, and what it disallows is dropped.
func TestRobotsGate(t *testing.T) {
	s, now := testSite(t), t0.Add(time.Hour)
	if task, _ := s.next(now); task.Kind != kindRobots || task.URL != "https://x.com/robots.txt" {
		t.Fatalf("first request %+v, want robots.txt", task)
	}
	if task, ok := s.next(now.Add(time.Second)); ok {
		t.Fatalf("robots.txt not answered yet, but sent %+v", task)
	}
	s.apply(context.Background(), Parsed{Task: Task{Kind: kindRobots, URL: "https://x.com/robots.txt", Of: "https://x.com/robots.txt"},
		Status: 200, Robots: []byte("User-agent: *\nDisallow: /private\nCrawl-delay: 5\nSitemap: https://x.com/news.xml\n")})
	if s.minGap != 5*time.Second || len(s.Cands) != 1 || s.Cands[0].URL != "https://x.com/news.xml" {
		t.Fatalf("crawl delay %s, candidates %+v", s.minGap, s.Cands)
	}
	for _, path := range []string{"private/a", "ok/b"} {
		s.Queue = append(s.Queue, Task{Site: "x.com", Kind: kindArticle, URL: "https://x.com/" + path, Article: &Found{Discovered: now}})
	}
	var got []string
	for range 6 {
		if task, _ := s.next(now); task.Kind == kindArticle {
			got = append(got, task.URL)
		}
	}
	if !slices.Equal(got, []string{"https://x.com/ok/b"}) {
		t.Errorf("articles sent %v, want only the allowed one", got)
	}
	s.Queue = append(s.Queue, Task{Site: "x.com", Kind: kindArticle, URL: "https://news.x.com/c", Article: &Found{Discovered: now}})
	for task, _ := s.next(now); task.Kind != kindRobots; task, _ = s.next(now) {
		if task.Kind == kindArticle {
			t.Fatal("an article went to a host whose robots.txt was not read")
		}
	}
}

func TestPick(t *testing.T) {
	now, s := t0.Add(time.Hour), &site{}
	busy := &Source{URL: "busy", LastPoll: now.Add(-10 * time.Minute), FirstsD: 20, HoursD: 1}
	quiet := &Source{URL: "quiet", LastPoll: now.Add(-50 * time.Minute)}
	s.Sources = []*Source{quiet, busy}
	for i := 1; i < exploreOne; i++ {
		if c := s.pick(now); c != busy {
			t.Fatalf("poll %d picked %s, want busy: the most first finds waiting", i, c.URL)
		}
	}
	if c := s.pick(now); c != quiet {
		t.Errorf("poll %d picked %s, want quiet: the stalest", exploreOne, c.URL)
	}
}

func TestPickChildren(t *testing.T) {
	now := t0
	got := pickChildren([]Item{
		{URL: "https://x.com/video-sitemap.xml", Modified: now},
		{URL: "https://x.com/sitemap-2020.xml", Modified: now.Add(-1000 * time.Hour)},
		{URL: "https://x.com/sitemap-today.xml", Modified: now.Add(-time.Hour)},
		{URL: "https://x.com/news-sitemap.xml"},
		{URL: "https://x.com/sitemap-yesterday.xml", Modified: now.Add(-20 * time.Hour)},
	}, now)
	want := []string{"https://x.com/news-sitemap.xml", "https://x.com/sitemap-today.xml", "https://x.com/sitemap-yesterday.xml"}
	if !slices.Equal(got, want) {
		t.Errorf("pickChildren = %v, want %v", got, want)
	}
}
