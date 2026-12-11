package main

import "time"

// Record is one fetched article: a line of articles.jsonl and a row of the
// crawler_articles stream.
type Record struct {
	Site        string `json:"site"`
	URL         string `json:"url"`
	Source      string `json:"source"`      // the feed, sitemap or homepage that showed the link first
	SourceKind  string `json:"source_kind"` // home, feed or sitemap
	SourceTitle string `json:"source_title,omitempty"`
	Class       string `json:"class"` // new, old, unknown or failed (see classify)
	Status      int    `json:"status,omitempty"`
	Error       string `json:"error,omitempty"`
	Article

	// The stages the article went through, in order (see split).
	SourcePrevAt time.Time `json:"source_prev_at,omitzero"` // the source's previous good answer, which did not list it
	DiscoveredAt time.Time `json:"discovered_at"`
	DequeuedAt   time.Time `json:"dequeued_at"`
	FetchedAt    time.Time `json:"fetched_at,omitzero"`
	ReportedAt   time.Time `json:"reported_at"`
	WaitMS       float64   `json:"wait_ms"` // the fetch waited this long for the site's budget
	WireMS       float64   `json:"wire_ms"`
	Hops         int       `json:"hops"`
	*Latency               // new articles only
}

// Latency is where a new article's time went, from its publish time to our
// report, in seconds. The parts add up to the total exactly:
//
//	report_delay_s = site_lag_s + poll_gap_s + queue_s + budget_wait_s + fetch_s + process_s
//	delay_s        = site_lag_s + poll_gap_s (published → discovered)
//
// The link appeared on its source between the source's previous good answer
// and the poll that found it, so the split of delay_s is bounded:
// site_lag_s is the least the site took to list it, poll_gap_s the most our
// polling added. An article found on a source's first read has no previous
// answer: all of its delay is poll gap.
type Latency struct {
	ReportDelayS float64 `json:"report_delay_s"`
	DelayS       float64 `json:"delay_s"`
	SiteLagS     float64 `json:"site_lag_s"`    // published → the source's previous answer (it was not listed yet)
	PollGapS     float64 `json:"poll_gap_s"`    // → our poll that found it
	QueueS       float64 `json:"queue_s"`       // → its fetch started: polls and other articles went first
	BudgetWaitS  float64 `json:"budget_wait_s"` // the fetch waited for the site's rate limit
	FetchS       float64 `json:"fetch_s"`       // on the wire, redirect hops included
	ProcessS     float64 `json:"process_s"`     // parsing, until reported
}

// classify sets r's class and, for a new article, its latency:
//   - failed: the fetch did not answer 200;
//   - unknown: no zoned publish time on the page or in the feed;
//   - old: published before the run started (it resurfaced);
//   - new: published during the run. Only these count.
func (r *Record) classify(runStart time.Time) {
	switch {
	case r.Status != 200:
		r.Class = "failed"
	case r.PublishedAt.IsZero():
		r.Class = "unknown"
	case r.PublishedAt.Before(runStart):
		r.Class = "old"
	default:
		r.Class = "new"
		r.Latency = split(r.PublishedAt, r.SourcePrevAt, r.DiscoveredAt, r.DequeuedAt, r.FetchedAt, r.ReportedAt, r.WaitMS)
	}
}

// split computes the parts from the stage timestamps: published, the
// source's previous answer (zero if none), discovered, dequeued, fetched,
// reported, and the budget wait inside the fetch.
func split(pub, prev, disc, deq, fetched, rep time.Time, waitMS float64) *Latency {
	delay := max(disc.Sub(pub).Seconds(), 0) // a few seconds below 0 is clock skew
	lag := 0.0
	if !prev.IsZero() {
		lag = min(max(prev.Sub(pub).Seconds(), 0), delay)
	}
	l := &Latency{
		DelayS:      delay,
		SiteLagS:    lag,
		PollGapS:    delay - lag,
		QueueS:      deq.Sub(disc).Seconds(),
		BudgetWaitS: waitMS / 1000,
		FetchS:      fetched.Sub(deq).Seconds() - waitMS/1000,
		ProcessS:    rep.Sub(fetched).Seconds(),
	}
	l.ReportDelayS = l.DelayS + l.QueueS + l.BudgetWaitS + l.FetchS + l.ProcessS
	return l
}
