package crawl

import (
	"context"
	"sync"
	"testing"
	"time"

	"exa-crawler/internal/fetch"
	"exa-crawler/internal/sites"
)

// recorder serves an xmlSite and records the URLs asked for; it cancels the
// run after stopAfter requests.
type recorder struct {
	xmlSite
	mu        sync.Mutex
	urls      []string
	stopAfter int
	cancel    context.CancelFunc
}

func (r *recorder) Get(ctx context.Context, u string) (*fetch.Response, error) {
	r.mu.Lock()
	r.urls = append(r.urls, u)
	if len(r.urls) >= r.stopAfter {
		r.cancel()
	}
	r.mu.Unlock()
	return r.xmlSite.Get(ctx, u)
}

const zaobaoRobots = "User-agent: *\nCrawl-delay: 10\nUser-agent: *\nAllow: /core/*.css$\nSitemap: https://example.com/news-sitemap.xml\n"

func TestRobotsIsFirstRequestAndPacesSetup(t *testing.T) {
	captureLog(t)
	ctx, cancel := context.WithCancel(context.Background())
	r := &recorder{xmlSite: xmlSite{"https://example.com/robots.txt": zaobaoRobots}, stopAfter: 2, cancel: cancel}
	w := New(sites.Site{Domain: "example.com", RPM: 2}, Config{Transport: r, RunStart: time.Now(),
		SetupUntil: time.Now().Add(10 * time.Minute), Emit: func(Record) {}})
	if w.budget.Phase(time.Now()) != "setup" {
		t.Fatalf("want setup phase")
	}
	w.Run(ctx)
	if len(r.urls) == 0 || r.urls[0] != "https://example.com/robots.txt" {
		t.Fatalf("first request %v, want robots.txt", r.urls)
	}
	if got := w.budget.CrawlDelay(); got != 10*time.Second {
		t.Fatalf("crawl delay %v, want 10s", got)
	}
	if !w.disc.tried["example.com/robots.txt"] {
		t.Fatalf("robots.txt must not be probed again in round 0")
	}
	if len(w.disc.queue) == 0 || w.disc.queue[0].url != "https://example.com/news-sitemap.xml" {
		t.Fatalf("sitemap from robots.txt not queued: %+v", w.disc.queue)
	}
}

func TestRobotsMissingMeansNoDelay(t *testing.T) {
	captureLog(t)
	ctx, cancel := context.WithCancel(context.Background())
	r := &recorder{xmlSite: xmlSite{}, stopAfter: 3, cancel: cancel}
	w := New(sites.Site{Domain: "example.com", RPM: 60}, Config{Transport: r, RunStart: time.Now(), Emit: func(Record) {}})
	w.Run(ctx)
	if !w.robotsRead || w.budget.CrawlDelay() != 0 {
		t.Fatalf("read=%v delay=%v, want read with no delay", w.robotsRead, w.budget.CrawlDelay())
	}
	n := 0
	for _, u := range r.urls {
		if u == "https://example.com/robots.txt" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("robots.txt fetched %d times, want 1: %v", n, r.urls)
	}
}

func TestRobotsDelayUpdatedAndCapped(t *testing.T) {
	captureLog(t)
	w := discWorker(xmlSite{})
	w.handleRobots([]byte("User-agent: *\nCrawl-delay: 5\n"), true)
	if w.budget.CrawlDelay() != 5*time.Second {
		t.Fatalf("delay %v, want 5s", w.budget.CrawlDelay())
	}
	w.handleRobots([]byte("User-agent: *\nCrawl-delay: 99999\n"), true)
	if w.budget.CrawlDelay() != 600*time.Second {
		t.Fatalf("delay %v, want capped at 600s", w.budget.CrawlDelay())
	}
	w.handleRobots([]byte("User-agent: *\n"), true)
	if w.budget.CrawlDelay() != 0 {
		t.Fatalf("delay %v, want 0 once robots.txt drops it", w.budget.CrawlDelay())
	}
}

func TestRobotsDelayRemembered(t *testing.T) {
	captureLog(t)
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	r := &recorder{xmlSite: xmlSite{"https://example.com/robots.txt": zaobaoRobots}, stopAfter: 2, cancel: cancel}
	cfg := Config{NoDiscovery: true, RunStart: time.Now(), StateDir: dir, Emit: func(Record) {}}
	cfg.Transport = r
	New(sites.Site{Domain: "example.com", RPM: 2}, cfg).Run(ctx) // saves state on exit

	ctx2, cancel2 := context.WithCancel(context.Background())
	r2 := &recorder{xmlSite: r.xmlSite, stopAfter: 1, cancel: cancel2}
	cfg.Transport = r2
	w := New(sites.Site{Domain: "example.com", RPM: 2}, cfg)
	if !w.Restored() || w.budget.CrawlDelay() != 10*time.Second {
		t.Fatalf("restored=%v delay=%v, want the saved 10s before any request", w.Restored(), w.budget.CrawlDelay())
	}
	w.Run(ctx2)
	for _, u := range r2.urls {
		if u == "https://example.com/robots.txt" {
			t.Fatalf("restarted worker fetched robots.txt again: %v", r2.urls)
		}
	}
}
