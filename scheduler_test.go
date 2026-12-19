package main

import (
	"context"
	"testing"
	"time"
)

// Setup grants are 1 s apart, steady ones 60/rpm s.
func TestBudget(t *testing.T) {
	now := time.Now()
	b := budget{rpm: 6, setupUntil: now.Add(time.Minute)}
	if !b.earliest().IsZero() {
		t.Fatal("the first request waits")
	}
	b.last = now
	if got := b.earliest().Sub(now); got != time.Second {
		t.Errorf("setup gap %s", got)
	}
	b.last = now.Add(time.Minute)
	if got := b.earliest().Sub(b.last); got != 10*time.Second {
		t.Errorf("steady gap %s", got)
	}
}

// robots.txt goes first; nothing else goes out until it answers; it names
// sitemaps, which become sources; what it disallows is dropped; a source's
// first read is a baseline, and links new after it are queued.
func TestScheduler(t *testing.T) {
	s, ctx, now := newSite(Site{Domain: "x.com", RPM: 6}, nil), context.Background(), time.Now()
	if task, _ := s.next(now); task.Kind != kindRobots || task.URL != "https://x.com/robots.txt" {
		t.Fatalf("first request %+v, want robots.txt", task)
	}
	if task, ok := s.next(now); ok {
		t.Fatalf("robots.txt not answered yet, but sent %+v", task)
	}
	s.apply(ctx, Parsed{Task: Task{Kind: kindRobots, URL: "https://x.com/robots.txt"}, Status: 200,
		Robots: []byte("User-agent: *\nDisallow: /private\nSitemap: https://x.com/news.xml\n")})
	if len(s.sources) != 2 || s.sources[1].URL != "https://x.com/news.xml" {
		t.Fatalf("sources %+v", s.sources)
	}
	read := func(urls ...string) {
		var items []Item
		for _, u := range urls {
			items = append(items, Item{URL: u})
		}
		s.apply(ctx, Parsed{Task: Task{Kind: kindSitemap, URL: "https://x.com/news.xml"}, Status: 200, Doc: kindSitemap, Items: items})
	}
	read("https://x.com/old")
	read("https://x.com/old", "https://x.com/private/a", "https://x.com/new")
	if len(s.queue) != 2 {
		t.Fatalf("queued %+v, want the 2 new links", s.queue)
	}
	var sent []string
	for range 4 {
		if task, ok := s.next(now); ok && task.Kind == kindArticle {
			sent = append(sent, task.URL)
		}
	}
	if len(sent) != 1 || sent[0] != "https://x.com/new" {
		t.Errorf("articles sent %v, want only the allowed one", sent)
	}
}

// A moved robots.txt is asked again where it moved to, and its rules are
// the first host's.
func TestRobotsMoved(t *testing.T) {
	s, ctx, now := newSite(Site{Domain: "x.com", RPM: 6}, nil), context.Background(), time.Now()
	first, _ := s.next(now)
	s.apply(ctx, Parsed{Task: first, Status: 301, Location: "http://x.com/robots.txt"})
	moved, ok := s.next(now)
	if !ok || moved.Kind != kindRobots || moved.URL != "http://x.com/robots.txt" || moved.For != "x.com" {
		t.Fatalf("after the redirect sent %+v, want the moved robots.txt", moved)
	}
	s.apply(ctx, Parsed{Task: moved, Status: 200, Robots: []byte("User-agent: *\nDisallow: /\n")})
	if task, ok := s.next(now); ok {
		t.Errorf("robots.txt disallows everything, but sent %+v", task)
	}
}
