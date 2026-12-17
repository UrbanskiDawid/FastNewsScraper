package main

import (
	"slices"
	"time"
)

// budget is a site's request allowance, checked at every grant:
//   - setup (the run's first 10 minutes): at most 1 request a second;
//   - steady: at most rpm requests in any 60 s, spaced 60/rpm s apart;
//   - never closer than the robots.txt Crawl-delay;
//   - nothing before notBefore: a cool-off after 429/503, or after a restart.
//
// A request leaves at most maxGrantAge after its grant (the fetcher voids
// later ones), so every limit adds that margin and holds on the wire too.
type budget struct {
	rpm        int
	setupUntil time.Time
	minGap     time.Duration
	notBefore  time.Time
	strikes    int         // 429/503 answers in a row
	grants     []time.Time // the last max(rpm, 60) grants
}

// earliest is when the next request may go out. Its caller sleeps until
// then and asks again: the phase may have changed meanwhile.
func (b *budget) earliest(now time.Time) time.Time {
	at, n := b.notBefore, len(b.grants)
	if n == 0 {
		return at
	}
	gap := max(b.minGap, time.Second) + maxGrantAge + time.Millisecond
	if !now.Before(b.setupUntil) {
		gap = max(time.Minute/time.Duration(b.rpm), b.minGap+maxGrantAge)
		if n >= b.rpm { // setup grants count too: the first steady minute is conservative
			at = later(at, b.grants[n-b.rpm].Add(time.Minute+maxGrantAge+time.Millisecond))
		}
	}
	return later(at, b.grants[n-1].Add(gap))
}

func (b *budget) take(now time.Time) {
	b.grants = append(b.grants, now)
	if n, keep := len(b.grants), max(b.rpm, 60); n > keep {
		b.grants = slices.Delete(b.grants, 0, n-keep)
	}
}

// pushBack cools the site off after a 429 or 503: 30 s, doubling per answer
// in a row up to 15 min, or a longer Retry-After (at most 30 min).
func (b *budget) pushBack(now time.Time, retryAfter time.Duration) time.Duration {
	b.strikes++
	d := min((30*time.Second)<<min(b.strikes-1, 5), 15*time.Minute)
	d = max(d, min(retryAfter, 30*time.Minute))
	b.notBefore = later(b.notBefore, now.Add(d))
	return d
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
