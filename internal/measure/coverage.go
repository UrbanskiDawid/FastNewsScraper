package measure

import (
	"math/bits"
	"time"
)

// Coverage: how many of a site's new articles do we find at all?
//
// Nothing tells us how many articles a site published, so the total is
// estimated by capture–recapture, the method ecologists use to count a
// population they cannot see whole: two sources A and B that each show some
// of the site's new articles are two independent "catches". If A showed
// n_A, B showed n_B and m of those were the same articles, the population
// is about n_A·n_B/m (Chapman's form: (n_A+1)(n_B+1)/(m+1) − 1, which is
// unbiased for small m). Coverage is the articles any source showed divided
// by that estimate.
//
// Only articles first seen after both A and B had their baseline count:
// before that one of them could not have shown it as new. The pair used is
// the one with the largest overlap m (the tightest estimate); with m <
// MinOverlap there is no estimate.
//
// The method assumes the two sources pick articles independently. A
// homepage and a feed of the same site are positively correlated (both
// favour the main stories), which makes m too large and the estimate too
// low: coverage is then an upper bound. A sitemap that lists every article
// is the best partner: it makes the estimate close to exact.

// MinOverlap is the smallest overlap that gives an estimate.
const MinOverlap = 5

// CaptureSource is one source and when its baseline was taken.
type CaptureSource struct {
	Name  string
	Since time.Time // its baseline: it can only show articles as new after this
}

// Capture is one new article: when it was first seen and which sources
// showed it (bit i = sources[i]).
type Capture struct {
	At    time.Time
	Shown uint64
}

// CoverageEstimate is the result of EstimateCoverage.
type CoverageEstimate struct {
	A, B      string  // the two sources compared
	NA, NB, M int     // articles A showed, B showed, both showed
	Seen      int     // articles any source showed since both baselines
	Total     float64 // estimated articles published since then
	Pct       float64 // Seen / Total × 100, at most 100
}

// Chapman estimates a population from two catches of nA and nB with m in
// both.
func Chapman(nA, nB, m int) float64 {
	return float64((nA+1)*(nB+1))/float64(m+1) - 1
}

// EstimateCoverage picks the pair of sources with the largest overlap and
// estimates coverage from it. ok is false when no pair overlaps on at least
// MinOverlap articles.
func EstimateCoverage(sources []CaptureSource, caps []Capture) (est CoverageEstimate, ok bool) {
	n := min(len(sources), 64)
	for a := 0; a < n; a++ {
		for b := a + 1; b < n; b++ {
			since := sources[a].Since
			if sources[b].Since.After(since) {
				since = sources[b].Since
			}
			if since.IsZero() {
				continue
			}
			var nA, nB, m, seen int
			for _, c := range caps {
				if c.At.Before(since) || c.Shown == 0 {
					continue
				}
				seen++
				inA, inB := c.Shown&(1<<a) != 0, c.Shown&(1<<b) != 0
				if inA {
					nA++
				}
				if inB {
					nB++
				}
				if inA && inB {
					m++
				}
			}
			if m < MinOverlap || (ok && m <= est.M) {
				continue
			}
			total := max(Chapman(nA, nB, m), float64(seen))
			est = CoverageEstimate{A: sources[a].Name, B: sources[b].Name, NA: nA, NB: nB, M: m, Seen: seen, Total: total,
				Pct: 100 * float64(seen) / total}
			ok = true
		}
	}
	return est, ok
}

// SingleSourceShare is the share of new articles only one source showed:
// the ones a missed poll of that source would have lost. High means the
// site's articles are not shown in more than one place we watch.
func SingleSourceShare(caps []Capture) float64 {
	if len(caps) == 0 {
		return 0
	}
	single := 0
	for _, c := range caps {
		if bits.OnesCount64(c.Shown) == 1 {
			single++
		}
	}
	return float64(single) / float64(len(caps))
}

// LateAfter: a new article found this long after it was published is a
// late find: either no source we watch showed it sooner, or we missed it
// on the one that did. The share of late finds is the second coverage
// signal (it does not depend on capture–recapture's assumptions).
const LateAfter = 30 * time.Minute
