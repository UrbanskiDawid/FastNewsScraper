package fetch

import (
	"context"
	"slices"
	"sync"
	"time"
)

// Budget is one site's request allowance. Every round trip the HTTP
// transport makes for the site (first request, each redirect hop, retries,
// failures) calls Wait first, so the site can never go over its limit,
// whatever the caller does.
//
// The rules:
//   - Spacing: at least 1s between requests during setup, 60s/RPM after,
//     and never less than the site's crawl delay (if set).
//   - Rolling window (steady state): never more than RPM requests in any
//     60s window. Setup requests count too, so the first minute of steady
//     state is throttled while setup traffic ages out: conservative on
//     purpose.
//   - Cool-off: after CoolOff(until) nothing is granted before until (the
//     site challenged or rate-limited us).
type Budget struct {
	Site string

	mu         sync.Mutex
	rpm        int
	setupUntil time.Time
	last       time.Time
	window     []time.Time // grants in the last minute, oldest first
	used       int64
	crawlDelay time.Duration
	coolUntil  time.Time
}

func NewBudget(site string, rpm int, setupUntil time.Time) *Budget {
	return &Budget{Site: site, rpm: rpm, setupUntil: setupUntil}
}

// RPM is the steady-state limit.
func (b *Budget) RPM() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.rpm
}

// Phase is "setup" or "steady" at time t.
func (b *Budget) Phase(t time.Time) string {
	if t.Before(b.setupUntil) {
		return "setup"
	}
	return "steady"
}

// LastMinute counts the requests granted in the 60s before now.
func (b *Budget) LastMinute(now time.Time) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	cut := now.Add(-time.Minute)
	n := 0
	for _, t := range b.window {
		if t.After(cut) {
			n++
		}
	}
	return n
}

// SetRPM changes the steady-state limit (sites.yaml reload).
func (b *Budget) SetRPM(rpm int) {
	b.mu.Lock()
	b.rpm = rpm
	b.mu.Unlock()
}

// SetCrawlDelay sets the minimum gap between requests, in every phase.
func (b *Budget) SetCrawlDelay(d time.Duration) {
	b.mu.Lock()
	b.crawlDelay = d
	b.mu.Unlock()
}

// CrawlDelay is the minimum gap between requests.
func (b *Budget) CrawlDelay() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.crawlDelay
}

// CoolOff holds every request until t (a later call may move it either way).
func (b *Budget) CoolOff(t time.Time) {
	b.mu.Lock()
	b.coolUntil = t
	b.mu.Unlock()
}

// CoolingUntil is the end of the current cool-off; zero or past = none.
func (b *Budget) CoolingUntil() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.coolUntil
}

// Used returns how many requests have been granted.
func (b *Budget) Used() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// Wait blocks until a request may be sent, counts it and returns the grant
// time (the time the budget's spacing is measured from: log this one).
func (b *Budget) Wait(ctx context.Context) (time.Time, error) {
	for {
		b.mu.Lock()
		now := time.Now()
		at := b.earliest(now)
		if !at.After(now) {
			b.last = now
			b.window = append(b.window, now)
			b.used++
			b.mu.Unlock()
			return now, nil
		}
		b.mu.Unlock()
		t := time.NewTimer(at.Sub(now))
		select {
		case <-ctx.Done():
			t.Stop()
			return time.Time{}, ctx.Err()
		case <-t.C:
		}
	}
}

// earliest is when the next request may go out. Called with mu held.
func (b *Budget) earliest(now time.Time) time.Time {
	cut := now.Add(-time.Minute)
	i := 0
	for i < len(b.window) && !b.window[i].After(cut) {
		i++
	}
	b.window = b.window[i:]

	var at time.Time
	if now.Before(b.setupUntil) {
		at = b.last.Add(time.Second)
	} else {
		at = b.last.Add(time.Minute / time.Duration(b.rpm))
		if n := len(b.window); n >= b.rpm {
			if w := b.window[n-b.rpm].Add(time.Minute); w.After(at) {
				at = w
			}
		}
	}
	if d := b.last.Add(b.crawlDelay); d.After(at) {
		at = d
	}
	if b.coolUntil.After(at) {
		at = b.coolUntil
	}
	return at
}

// Restore carries a run's budget across a restart of the process: the
// requests granted so far and any cool-off still running.
func (b *Budget) Restore(used int64, coolUntil time.Time) {
	b.mu.Lock()
	b.used = used
	b.coolUntil = coolUntil
	b.mu.Unlock()
}

// Seed tells a budget about requests an earlier process of the same run
// sent in the last minute (from the run's requests.jsonl), so a restart
// cannot burst past the limit, and treats now as the last grant: a request
// that was in flight when that process died went out unlogged.
func (b *Budget) Seed(grants []time.Time, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cut := now.Add(-time.Minute)
	for _, t := range grants {
		if t.After(cut) && !t.After(now) {
			b.window = append(b.window, t)
		}
	}
	slices.SortFunc(b.window, func(x, y time.Time) int { return x.Compare(y) })
	if now.After(b.last) {
		b.last = now
	}
}

type budgetKey struct{}
type kindKey struct{}

// WithKind labels the requests sent with ctx ("home", "article", ...) in the
// request log.
func WithKind(ctx context.Context, kind string) context.Context {
	return context.WithValue(ctx, kindKey{}, kind)
}

func kindFrom(ctx context.Context) string {
	k, _ := ctx.Value(kindKey{}).(string)
	return k
}

// WithBudget makes every request sent with ctx spend b.
func WithBudget(ctx context.Context, b *Budget) context.Context {
	return context.WithValue(ctx, budgetKey{}, b)
}

func budgetFrom(ctx context.Context) *Budget {
	b, _ := ctx.Value(budgetKey{}).(*Budget)
	return b
}
