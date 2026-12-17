package main

// The stage registry. Every piece of work the crawler does is one of these
// stages, and every stage reports the same signals (obs.go): a span, its
// duration, its count by outcome, and how many are in flight. Views of the
// system — a map of the stages, a waterfall of where the time goes, the
// top bottlenecks — are queries over those few metrics, filtered by site
// or kind. A new stage shows up in all of them by being listed here.
//
// Bump stageSchema when a stage is renamed or removed.
const stageSchema = "1"

// The request pipeline, in order: one budget grant becomes one round trip.
const (
	stBudgetWait  = "budget.wait"     // a site waiting for its next allowed request
	stDecide      = "schedule.decide" // choosing what the granted request is for
	stBusTasks    = "bus.tasks"       // granted → picked up by a fetcher
	stFetch       = "fetch"           // the whole round trip; its parts follow
	stDNS         = "fetch.dns"
	stConnect     = "fetch.connect"
	stTLS         = "fetch.tls"
	stTTFB        = "fetch.ttfb" // request written → first response byte
	stBody        = "fetch.body" // first byte → body read
	stBusResults  = "bus.results"
	stParse       = "parse" // kind: robots, home, feed, sitemap, probe or article
	stBusParsed   = "bus.parsed"
	stIngest      = "ingest" // dedupe, queue new articles, learn about the source
	stBusArticles = "bus.articles"
	stSink        = "sink.write"
)

// The article pipeline, in order: where a new article's time went, from its
// publish time to our report. The parts add up to the total.
const (
	stSiteLag = "article.site_lag" // published → the source's previous good read, which did not list it yet
	stPollGap = "article.poll_gap" // → our poll that listed it
	stQueue   = "article.queue"    // → its fetch was granted
	stArtGet  = "article.fetch"    // → fetched
	stProcess = "article.process"  // → reported
)

// Outcomes: a small fixed set, so they can label metrics.
const (
	okOutcome  = "ok"
	errOutcome = "error"   // failed: network error, HTTP error, unparsable
	skipped    = "skipped" // deliberately not done: expired grant, disallowed, duplicate
)
