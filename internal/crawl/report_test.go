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
	reported(&r, now)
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
		reported(&r, now)
		if !r.ReportedAt.Equal(now) || r.ReportDelayS != nil || r.QueueWaitS != nil {
			t.Fatalf("%s: got ReportedAt %v, ReportDelayS %v, QueueWaitS %v; want only ReportedAt", class, r.ReportedAt, r.ReportDelayS, r.QueueWaitS)
		}
	}
}
