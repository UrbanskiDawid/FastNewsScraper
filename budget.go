package main

import (
	"context"
	"sync"
	"time"
)

// Budget is one site's request allowance. Every round trip to the site,
// redirect hops, robots.txt and failures included, waits on it in
// Fetcher.Get, so no code path can exceed the site's limit:
//   - setup (the run's first 10 minutes): at least 1 s between requests;
//   - steady: at least 60/rpm s between requests, and at most rpm requests
//     in any 60 s window (setup requests count, so the first steady minute
//     is throttled: conservative on purpose);
//   - never closer than the site's robots.txt Crawl-delay;
//   - nothing before notBefore: a cool-off after 429/503, or the pause
//     after a restart.
type Budget struct {
	Site       string
	rpm        int       // steady-state requests per minute
	setupUntil time.Time // end of the setup phase

	mu        sync.Mutex
	minGap    time.Duration
	notBefore time.Time
	strikes   int         // 429/503 answers in a row
	last      time.Time   // the last grant
	window    []time.Time // grants in the last minute, oldest first
}

func newBudget(site string, rpm int, setupUntil time.Time) *Budget {
	return &Budget{Site: site, rpm: rpm, setupUntil: setupUntil}
}

// Wait blocks until a request may go out, counts it and returns the grant time.
func (b *Budget) Wait(ctx context.Context) (time.Time, error) {
	for {
		b.mu.Lock()
		now := time.Now()
		at := b.earliest(now)
		if !at.After(now) {
			b.last = now
			b.window = append(b.window, now)
			b.mu.Unlock()
			return now, nil
		}
		b.mu.Unlock()
		select {
		case <-ctx.Done():
			return time.Time{}, ctx.Err()
		case <-time.After(at.Sub(now)):
		}
	}
}

// earliest is when the next request may go out. Called with mu held.
// window is the rate limit's minute, a little longer: the budget runs on the
// monotonic clock, the logs on the wall clock, which the system nudges by a
// few ms, and the logs must show every limit kept too.
const window = time.Minute + 100*time.Millisecond

func (b *Budget) earliest(now time.Time) time.Time {
	for len(b.window) > 0 && !b.window[0].After(now.Add(-window)) {
		b.window = b.window[1:]
	}
	gap, perMin := time.Second, 60
	if !b.setup(now) {
		gap, perMin = time.Minute/time.Duration(b.rpm), b.rpm
	}
	at := b.last.Add(max(gap, b.minGap))
	if n := len(b.window); n >= perMin {
		at = later(at, b.window[n-perMin].Add(window))
	}
	return later(at, b.notBefore)
}

func (b *Budget) setup(t time.Time) bool { return t.Before(b.setupUntil) }

// Phase is "setup" or "steady" at t.
func (b *Budget) Phase(t time.Time) string {
	if b.setup(t) {
		return "setup"
	}
	return "steady"
}

// pushBack cools the site off after it answered 429 or 503: 30 s, doubling
// per answer in a row up to 15 min, or a longer Retry-After (at most 30 min).
func (b *Budget) pushBack(retryAfter time.Duration) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.strikes++
	d := min((30*time.Second)<<min(b.strikes-1, 5), 15*time.Minute)
	d = max(d, min(retryAfter, 30*time.Minute))
	b.notBefore = later(b.notBefore, time.Now().Add(d))
	return d
}

// answered ends a run of pushbacks.
func (b *Budget) answered() {
	b.mu.Lock()
	b.strikes = 0
	b.mu.Unlock()
}

// pause holds every request until t.
func (b *Budget) pause(t time.Time) {
	b.mu.Lock()
	b.notBefore = later(b.notBefore, t)
	b.mu.Unlock()
}

// setMinGap sets the minimum gap between requests (robots.txt Crawl-delay).
func (b *Budget) setMinGap(d time.Duration) {
	b.mu.Lock()
	b.minGap = d
	b.mu.Unlock()
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
