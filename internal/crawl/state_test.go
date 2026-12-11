package crawl

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"exa-crawler/internal/page"
	"exa-crawler/internal/sites"
)

// A worker restarted in the same run continues it: the homepage is not
// baselined again, a link already seen is not new again, and a link that
// appeared while it was down is new.
func TestStateRestartContinuesRun(t *testing.T) {
	captureLog(t)
	dir := t.TempDir()
	links := `<a href="/news/2026/12/10/story-a1">x</a><a href="/news/2026/12/10/story-a2">x</a>`
	runStart := time.Now()
	cfg := Config{NoDiscovery: true, RunStart: runStart, StateDir: dir, Emit: func(Record) {}}
	site := sites.Site{Domain: "example.com", RPM: 60}

	cfg.Transport = &seqHome{pages: []string{links, links + `<a href="/news/2026/12/10/story-n1">x</a>`}}
	w1 := New(site, cfg)
	if w1.Restored() {
		t.Fatal("nothing saved yet")
	}
	w1.pollHome(context.Background()) // baseline: a1, a2
	w1.pollHome(context.Background()) // n1 is new
	w1.learn.Classify("https://example.com/news/2026/12/10/story-n1", page.Article{Title: "A long headline about a thing"}, page.Evidence{})
	w1.budget.Wait(context.Background())
	w1.saveState(time.Now())

	tr := &seqHome{pages: []string{links + `<a href="/news/2026/12/10/story-n1">x</a><a href="/news/2026/12/10/story-n2">x</a>`}}
	cfg.Transport = tr
	w2 := New(site, cfg)
	if !w2.Restored() {
		t.Fatal("state not restored")
	}
	if w2.polls != 2 || len(w2.seen) != 3 || w2.newLinks != 1 || len(w2.queue) != 1 || w2.budget.Used() != 1 {
		t.Fatalf("restored polls=%d seen=%d newLinks=%d queue=%d used=%d", w2.polls, len(w2.seen), w2.newLinks, len(w2.queue), w2.budget.Used())
	}
	if len(w2.learn.templates) != 1 {
		t.Fatalf("learner not restored: %v", w2.learn.templates)
	}
	if !w2.homeSrc.Baselined || !w2.homeSrc.known[page.Key("https://example.com/news/2026/12/10/story-a1")] {
		t.Fatal("homepage source lost what it had shown")
	}
	w2.pollHome(context.Background())
	// backlog: a1 and a2 from the first process's baseline, restored, not added again
	if w2.newLinks != 2 || len(w2.queue) != 2 || len(w2.backlog) != 2 {
		t.Fatalf("after restart: newLinks=%d queue=%d backlog=%d (n2 alone should be new)", w2.newLinks, len(w2.queue), len(w2.backlog))
	}
	if sg := w2.seen[page.Key("https://example.com/news/2026/12/10/story-n1")]; sg == nil || !sg.counted || sg.src != w2.homeSrc {
		t.Fatalf("n1 sighting not restored: %+v", sg)
	}
}

func TestStateUnreadableStartsFresh(t *testing.T) {
	captureLog(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "example.com.json"), []byte(`{"version":99}`), 0o644); err != nil {
		t.Fatal(err)
	}
	w := New(sites.Site{Domain: "example.com", RPM: 60}, Config{NoDiscovery: true, StateDir: dir})
	if w.Restored() || len(w.srcs) != 1 || w.homeSrc == nil {
		t.Fatalf("restored=%v srcs=%d", w.Restored(), len(w.srcs))
	}
}

// State saved while section pages were still sources restores without
// them: they are no longer polled, but what they showed is still seen.
func TestStateDropsSectionSources(t *testing.T) {
	captureLog(t)
	dir := t.TempDir()
	links := `<a href="/news/2026/12/10/story-a1">x</a>`
	cfg := Config{NoDiscovery: true, RunStart: time.Now(), StateDir: dir, Emit: func(Record) {}}
	site := sites.Site{Domain: "example.com", RPM: 60}
	cfg.Transport = &seqHome{pages: []string{links}}
	w1 := New(site, cfg)
	w1.pollHome(context.Background())
	now := time.Now()
	sec := newSource("section", "https://example.com/world", "homepage-nav", now)
	feed := newSource(KindFeed, "https://example.com/rss", "guess", now)
	w1.srcs = append(w1.srcs, sec, feed)
	k := page.Key("https://example.com/news/2026/12/10/story-s1")
	sec.known[k], feed.known[k] = true, true
	w1.seen[k] = &sighting{src: sec, at: now, sources: 2}
	w1.saveState(now)

	cfg.Transport = &seqHome{pages: []string{links}}
	w2 := New(site, cfg)
	if !w2.Restored() || len(w2.srcs) != 2 || w2.srcs[1].Kind != KindFeed {
		t.Fatalf("restored=%v srcs=%d", w2.Restored(), len(w2.srcs))
	}
	sg := w2.seen[k]
	if sg == nil || sg.src.Kind != "section" || !w2.srcs[1].known[k] {
		t.Fatalf("sighting or feed's known set lost: %+v", sg)
	}
}

// A worker restored right after a good homepage poll reports "starting",
// not "unhealthy: no homepage poll yet".
func TestRestoredWorkerIsNotUnhealthy(t *testing.T) {
	captureLog(t)
	dir := t.TempDir()
	cfg := Config{NoDiscovery: true, RunStart: time.Now(), StateDir: dir, Emit: func(Record) {},
		Transport: &seqHome{pages: []string{`<a href="/news/2026/12/10/story-a1">x</a>`}}}
	site := sites.Site{Domain: "example.com", RPM: 60}
	w1 := New(site, cfg)
	w1.pollHome(context.Background())
	w1.saveState(time.Now())
	w2 := New(site, cfg)
	if w2.healthState != HealthStarting || w2.homeProblem != "" {
		t.Fatalf("restored health = %s (%s), problem %q", w2.healthState, w2.healthReason, w2.homeProblem)
	}
	fresh := New(sites.Site{Domain: "other.com", RPM: 60}, cfg)
	if fresh.healthState != HealthUnhealthy {
		t.Fatalf("a fresh worker has no homepage poll yet: %s", fresh.healthState)
	}
}
