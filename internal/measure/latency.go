package measure

// Where an article's report latency goes (LATENCY.md). For a new article
//
//	report_delay_s = site_lag_s + poll_gap_s      (discovery, split)
//	               | delay_s                      (discovery, unsplit: no previous answer of the source)
//	               + queue_s + budget_wait_s + fetch_s + process_s
//
// The dashboards mirror Parts and Bottleneck in SQL (cmd/provision); keep
// the names and the advice in step.

// Part names, in pipeline order.
const (
	PartSiteLag    = "site lag"
	PartPollGap    = "poll gap"
	PartDiscovery  = "discovery (unsplit)"
	PartQueue      = "queue"
	PartBudgetWait = "budget wait"
	PartFetch      = "fetch"
	PartProcess    = "processing"
)

// PartNames lists every part in pipeline order.
var PartNames = []string{PartSiteLag, PartPollGap, PartDiscovery, PartQueue, PartBudgetWait, PartFetch, PartProcess}

// Meaning is what each part is: the stretch of time it covers.
var Meaning = map[string]string{
	PartSiteLag:    "the site's delay: from the publish time it stamps to the article appearing on the source that found it (at least this much)",
	PartPollGap:    "our polling: from that source's previous answer (without the link) to the poll that found it (at most this much)",
	PartDiscovery:  "found on a source's first read (the source was found late): site lag and poll gap together, not separable",
	PartQueue:      "after the URL was found, waiting for a turn in the article queue (other articles and source polls go first)",
	PartBudgetWait: "the article request was ready but the site's rate limit (rpm, crawl delay, cool-off) held it, every redirect hop",
	PartFetch:      "the HTTP request on the wire until the body is read, redirect hops included",
	PartProcess:    "our code after the body arrived: parse (title, description, social tags, date candidates), main text, classify, publish time, dedupe",
}

// Advice is what lowers each part, and whose it is.
var Advice = map[string]string{
	PartSiteLag:    "the site lists the article late on the source that found it: find a faster source (a latest-news list, a news sitemap, a JSON endpoint)",
	PartPollGap:    "our polling: poll the best source more often (scheduler share) or ask for more rpm",
	PartDiscovery:  "the finding source was itself found late (first read): discover sources sooner",
	PartQueue:      "the article waited for its turn: give new articles more of the requests, or ask for more rpm",
	PartBudgetWait: "the rate limit held the fetch: rpm is the bottleneck, make the case for more budget",
	PartFetch:      "slow server or redirect hops: fetch the final URL directly",
	PartProcess:    "our CPU (parsing, main text, classification, publish time): optimise the parser",
}

// Latency is the delay-related fields of one article record, in seconds;
// nil = not measured.
type Latency struct {
	DelayS, SiteLagS, PollGapS            *float64
	QueueS, BudgetWaitS, FetchS, ProcessS *float64
}

// Parts splits a record's report latency into its parts, in PartNames
// order (seconds; 0 when the part does not apply). ok is false when the
// record cannot be split (not new, or from before the stage fields).
func Parts(l Latency) (parts []float64, ok bool) {
	if l.DelayS == nil || l.QueueS == nil || l.BudgetWaitS == nil || l.FetchS == nil || l.ProcessS == nil {
		return nil, false
	}
	parts = make([]float64, len(PartNames))
	if l.PollGapS != nil && l.SiteLagS != nil {
		parts[0], parts[1] = *l.SiteLagS, *l.PollGapS
	} else {
		parts[2] = *l.DelayS
	}
	parts[3], parts[4], parts[5], parts[6] = *l.QueueS, *l.BudgetWaitS, *l.FetchS, *l.ProcessS
	return parts, true
}

// Bottleneck is the largest part (first on a tie) and its advice.
func Bottleneck(parts []float64) (name, advice string) {
	best := -1
	for i, v := range parts {
		if best < 0 || v > parts[best] {
			best = i
		}
	}
	if best < 0 {
		return "", ""
	}
	return PartNames[best], Advice[PartNames[best]]
}
