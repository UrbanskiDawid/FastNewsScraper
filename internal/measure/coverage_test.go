package measure

import (
	"math"
	"testing"
	"time"
)

func TestChapman(t *testing.T) {
	// 100 articles, A sees 60, B sees 50, independently: overlap 30.
	if got := Chapman(60, 50, 30); math.Abs(got-99.6) > 0.5 {
		t.Fatalf("Chapman(60,50,30) = %.1f, want ≈ 100", got)
	}
}

func TestEstimateCoverage(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	srcs := []CaptureSource{{"home", t0}, {"feed", t0.Add(time.Minute)}, {"section", t0.Add(time.Hour)}}
	// 100 articles were published; we saw 80 of them: home saw ids 0..59,
	// feed saw 30..79 (and only after its baseline), the section saw few.
	var caps []Capture
	for i := 0; i < 80; i++ {
		var m uint64
		if i < 60 {
			m |= 1
		}
		if i >= 30 {
			m |= 2
		}
		if i%40 == 0 {
			m |= 4
		}
		caps = append(caps, Capture{At: t0.Add(2 * time.Minute), Shown: m})
	}
	caps = append(caps, Capture{At: t0, Shown: 1}) // before feed's baseline: not in the home×feed window
	est, ok := EstimateCoverage(srcs, caps)
	if !ok {
		t.Fatal("no estimate")
	}
	if est.A != "home" || est.B != "feed" || est.M != 30 || est.Seen != 80 {
		t.Fatalf("got %+v", est)
	}
	if est.Pct < 75 || est.Pct > 85 {
		t.Fatalf("coverage %.1f%%, want ≈ 80%%", est.Pct)
	}
}

func TestEstimateCoverageNeedsOverlap(t *testing.T) {
	t0 := time.Now()
	srcs := []CaptureSource{{"home", t0}, {"feed", t0}}
	caps := []Capture{{t0, 3}, {t0, 1}, {t0, 2}}
	if _, ok := EstimateCoverage(srcs, caps); ok {
		t.Fatal("estimate from an overlap of 1")
	}
}

func TestSingleSourceShare(t *testing.T) {
	if got := SingleSourceShare([]Capture{{Shown: 1}, {Shown: 3}, {Shown: 4}, {Shown: 7}}); got != 0.5 {
		t.Fatalf("got %v", got)
	}
}
