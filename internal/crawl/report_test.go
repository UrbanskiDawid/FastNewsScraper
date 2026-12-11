package crawl

import (
	"testing"
	"time"

	"exa-crawler/internal/measure"
)

func TestReportedNew(t *testing.T) {
	pub := time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)
	disc := pub.Add(90 * time.Second)
	now := disc.Add(10 * time.Minute)
	d := disc.Sub(pub).Seconds()
	r := Record{Class: measure.ClassNew, DiscoveredAt: disc, DelayS: &d}
	reported(&r, stageTimes{}, now)
	if !r.ReportedAt.Equal(now) {
		t.Fatalf("ReportedAt = %v, want %v", r.ReportedAt, now)
	}
	if r.QueueWaitS == nil || *r.QueueWaitS != 600 {
		t.Fatalf("QueueWaitS = %v, want 600", r.QueueWaitS)
	}
	if r.ReportDelayS == nil || *r.ReportDelayS != 690 {
		t.Fatalf("ReportDelayS = %v, want 690 (90 s to discover + 600 s to report)", r.ReportDelayS)
	}
}

func TestReportedNotNew(t *testing.T) {
	now := time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)
	for _, class := range []string{measure.ClassStartup, measure.ClassResurfaced, measure.ClassUnknown, measure.ClassDuplicate} {
		r := Record{Class: class, DiscoveredAt: now.Add(-time.Minute)}
		reported(&r, stageTimes{}, now)
		if !r.ReportedAt.Equal(now) || r.ReportDelayS != nil || r.QueueWaitS != nil {
			t.Fatalf("%s: got ReportedAt %v, ReportDelayS %v, QueueWaitS %v; want only ReportedAt", class, r.ReportedAt, r.ReportDelayS, r.QueueWaitS)
		}
	}
}

// The stages of the time since discovery add up exactly to the queue wait,
// and the queue wait plus discovery to the report latency (LATENCY.md).
func TestReportedStagesAddUp(t *testing.T) {
	pub := time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)
	disc := pub.Add(90 * time.Second)
	deq := disc.Add(40 * time.Second)                         // 40 s in the queue
	fetched := deq.Add(25*time.Second + 700*time.Millisecond) // 25 s budget wait, 0.7 s on the wire
	now := fetched.Add(30 * time.Millisecond)                 // 30 ms processing
	d := disc.Sub(pub).Seconds()
	parse, text, classify, published, dedupe := 4.0, 9.0, 0.2, 0.1, 0.05
	r := Record{Class: measure.ClassNew, DiscoveredAt: disc, DequeuedAt: deq, FetchedAt: fetched, DelayS: &d}
	reported(&r, stageTimes{budgetWait: 25 * time.Second, parse: &parse, text: &text, classify: &classify, published: &published, dedupe: &dedupe}, now)
	near := func(got *float64, want float64) bool { return got != nil && *got > want-1e-6 && *got < want+1e-6 }
	if !near(r.QueueS, 40) || !near(r.BudgetWaitS, 25) || !near(r.FetchS, 0.7) || !near(r.ProcessS, 0.03) {
		t.Fatalf("stages: queue %v, budget wait %v, fetch %v, process %v; want 40, 25, 0.7, 0.03", *r.QueueS, *r.BudgetWaitS, *r.FetchS, *r.ProcessS)
	}
	if sum := *r.QueueS + *r.BudgetWaitS + *r.FetchS + *r.ProcessS; !near(r.QueueWaitS, sum) {
		t.Fatalf("queue_wait_s = %v, stages sum to %v", *r.QueueWaitS, sum)
	}
	if !near(r.ReportDelayS, d+*r.QueueWaitS) {
		t.Fatalf("report_delay_s = %v, want delay %v + queue wait %v", *r.ReportDelayS, d, *r.QueueWaitS)
	}
	if !near(r.ParseMS, 4) || !near(r.TextMS, 9) || !near(r.ClassifyMS, 0.2) || !near(r.PublishedMS, 0.1) || !near(r.DedupeMS, 0.05) {
		t.Fatalf("processing stages not copied: %+v", r)
	}
}

// A failed fetch has no fetch time: the attempt counts until the report.
func TestReportedFailedFetch(t *testing.T) {
	disc := time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)
	deq := disc.Add(10 * time.Second)
	now := deq.Add(20 * time.Second)
	r := Record{Class: measure.ClassUnknown, DiscoveredAt: disc, DequeuedAt: deq}
	reported(&r, stageTimes{budgetWait: 5 * time.Second}, now)
	if *r.QueueS != 10 || *r.BudgetWaitS != 5 || *r.FetchS != 15 || *r.ProcessS != 0 {
		t.Fatalf("queue %v, budget wait %v, fetch %v, process %v; want 10, 5, 15, 0", *r.QueueS, *r.BudgetWaitS, *r.FetchS, *r.ProcessS)
	}
}

func TestOldestWait(t *testing.T) {
	now := time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)
	if got := oldestWait(nil, now); got != 0 {
		t.Fatalf("empty queue: %v", got)
	}
	q := []pending{{discoveredAt: now.Add(-30 * time.Second)}, {discoveredAt: now.Add(-5 * time.Minute)}, {discoveredAt: now.Add(-time.Second)}}
	if got := oldestWait(q, now); got != 300 {
		t.Fatalf("oldestWait = %v, want 300", got)
	}
}
