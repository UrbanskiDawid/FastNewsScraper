package main

// The stage registry. Every piece of work the crawler does is one of these
// stages, and every stage reports the same signals (obs.go): a span, its
// duration, its count by outcome, and how many are in flight. Views of the
// system — a map of the stages, a waterfall of where the time goes, the
// top bottlenecks — are queries over those few metrics, filtered by site
// or kind. A new stage shows up in all of them by being listed here.
//
// Bump stageSchema when a stage is renamed or removed.
const stageSchema = "2"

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
	stParse       = "parse" // kind: robots, home, feed, sitemap or article
	stBusParsed   = "bus.parsed"
	stIngest      = "ingest" // dedupe, queue new links, add sources
	stBusArticles = "bus.articles"
	stSink        = "sink.write"
)

// An article's time, from its publish time to stored.
const (
	stDiscovery = "article.discovery" // published → our poll that listed it
	stDelivery  = "article.delivery"  // that poll → stored
)

// The role that does each stage, its metrics' label role: a view of one
// kind of worker. A bus stage belongs to the role that takes from it.
var stageRole = map[string]string{
	stBudgetWait: "scheduler", stDecide: "scheduler", stBusParsed: "scheduler", stIngest: "scheduler",
	stBusTasks: "fetcher", stFetch: "fetcher", stDNS: "fetcher", stConnect: "fetcher", stTLS: "fetcher", stTTFB: "fetcher", stBody: "fetcher",
	stBusResults: "parser", stParse: "parser",
	stBusArticles: "sink", stSink: "sink", stDiscovery: "sink", stDelivery: "sink",
}

// Outcomes: a small fixed set, so they can label metrics.
const (
	okOutcome  = "ok"
	errOutcome = "error"   // failed: network error, HTTP error, unparsable
	skipped    = "skipped" // deliberately not done: nothing to parse, nothing robots.txt allows
)
