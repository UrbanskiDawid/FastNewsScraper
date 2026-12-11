package measure

// Where an article's report latency goes (LATENCY.md). For a new article
//
//	report_delay_s = site_lag_s + poll_gap_s + queue_s + budget_wait_s + fetch_s + process_s
//
// Articles found on a source's first read have no poll gap (no previous
// answer of that source to measure from): they are not split.
//
// The dashboards split it in SQL (cmd/provision/latency.go) and name the
// parts with these constants.

// Part names, in pipeline order.
const (
	PartSiteLag    = "site lag"
	PartPollGap    = "poll gap"
	PartQueue      = "queue"
	PartBudgetWait = "budget wait"
	PartFetch      = "fetch"
	PartProcess    = "processing"
)

// Meaning is what each part is: the stretch of time it covers.
var Meaning = map[string]string{
	PartSiteLag:    "From the article's publish time until it appeared on the feed or page where we found it.",
	PartPollGap:    "From our previous check of that feed or page until the check that found the article.",
	PartQueue:      "From finding the article's link until its download started.",
	PartBudgetWait: "Time the download waited for the site's request limit.",
	PartFetch:      "Downloading the article page, redirects included.",
	PartProcess:    "Reading the page: title, publish time, text, and whether it is an article.",
}
