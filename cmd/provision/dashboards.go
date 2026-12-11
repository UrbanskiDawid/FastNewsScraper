package main

// The dashboards. Every panel is SQL over the crawler's streams (fields are
// documented in METRICS.md). The dashboard time range filters all panels.

// gridCols is the width of the OpenObserve dashboard grid.
const gridCols = 192

func overview() dashboard {
	b := newDashboard("Crawler · Overview",
		"All sites: budget use, health and discoveries. Definitions: METRICS.md.", "3h", nil)
	l := &layout{}

	b.add(l.next(gridCols/7, 7), metric("Healthy workers (now)",
		"Last homepage poll answered 200 with article links on it, and a new article link was found recently.",
		`WITH `+latestHealth+`
SELECT sum(CASE WHEN healthy AND ts > `+nowMicros+` - 90000000 THEN 1 ELSE 0 END) AS y_axis_1 FROM h`))
	b.add(l.next(gridCols/7, 7), metric("New articles",
		"Articles published after the crawler started (class=new), deduplicated by URL.",
		`SELECT count(DISTINCT url) AS y_axis_1 FROM "crawler_articles" WHERE class = 'new'`))
	b.add(l.next(gridCols/7, 7), decimals(1, metric("Report latency p50 (min)",
		"Median minutes from publication to report (article fetched and delivered), new articles only. The number that matters: lower is better.",
		`SELECT round(approx_percentile_cont(report_delay_s, 0.5) / 60.0, 1) AS y_axis_1 FROM "crawler_articles" WHERE class = 'new'`)))
	b.add(l.next(gridCols/7, 7), metric("Polling delay p50 (s)",
		pollDelayDesc,
		`SELECT `+pollDelay+` AS y_axis_1 FROM "crawler_articles" WHERE class = 'new'`))
	b.add(l.next(gridCols/7, 7), metric("Queue wait p50 (s)",
		queueWaitDesc,
		`SELECT `+queueWait+` AS y_axis_1 FROM "crawler_articles" WHERE class = 'new'`))
	b.add(l.next(gridCols/7, 7), metric("Requests",
		"Every request sent, redirect hops included.",
		`SELECT count(*) AS y_axis_1 FROM "crawler_requests"`))
	b.add(l.next(gridCols/7, 7), metric("Non-200 responses %",
		"Errors, blocks (403, 202 challenge) and redirects, as a share of all requests.",
		`SELECT round(100.0 * sum(CASE WHEN coalesce(status, 0) <> 200 THEN 1 ELSE 0 END) / count(*), 1) AS y_axis_1 FROM "crawler_requests"`))
	l.row()

	b.add(l.next(gridCols/3, 16), latencyPerSiteTable())
	b.add(l.next(2*gridCols/3, 16), latencyPerSiteChart())
	l.row()

	b.add(l.next(gridCols/2, 18), latencySplitPerSiteChart())
	b.add(l.next(gridCols/2, 18), latencySplitPerSiteTable())
	l.row()

	b.add(l.next(gridCols, 12), processingPerSite(""))
	l.row()

	b.add(l.next(gridCols, 14), decimals(1, table("Discovery per site",
		"new counts; resurfaced = old articles rotated onto the homepage; unknown = no zoned publish time; startup = on the homepage when the crawler started (reported, not counted).",
		`SELECT site AS x_axis_1,
  count(DISTINCT CASE WHEN class = 'new' THEN url END) AS y_axis_1,
  count(DISTINCT CASE WHEN class = 'resurfaced' THEN url END) AS y_axis_2,
  count(DISTINCT CASE WHEN class = 'unknown' THEN url END) AS y_axis_3,
  count(DISTINCT CASE WHEN class = 'future' THEN url END) AS y_axis_4,
  round(approx_percentile_cont(report_delay_s, 0.5) / 60.0, 1) AS y_axis_5,
  round(approx_percentile_cont(report_delay_s, 0.9) / 60.0, 1) AS y_axis_6,
  round(100.0 * sum(CASE WHEN has_published THEN 1 ELSE 0 END) / count(*), 0) AS y_axis_7,
  count(DISTINCT CASE WHEN class = 'startup' THEN url END) AS y_axis_8
FROM "crawler_articles" GROUP BY x_axis_1 ORDER BY y_axis_1 DESC`,
		[]string{"site"},
		[]string{"new", "resurfaced", "unknown", "future", "report latency p50 min", "report latency p90 min", "% with publish time", "startup (not new)"})))
	l.row()

	b.add(l.next(gridCols/2, 14), table("Worker health (now)",
		healthDesc,
		`WITH `+latestHealth+`
SELECT site AS x_axis_1, `+healthCase+` AS x_axis_2, health_reason AS x_axis_3 FROM h ORDER BY x_axis_2 DESC, x_axis_1`,
		[]string{"site", "health", "reason"}, nil))
	b.add(l.next(gridCols/2, 14), timeseries("line", "Healthy workers over time",
		"Workers whose every stats snapshot in the minute was healthy. A drop = a site broke.",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1,
  count(DISTINCT site) - count(DISTINCT CASE WHEN NOT healthy THEN site END) AS y_axis_1, count(DISTINCT site) AS y_axis_2
FROM "crawler_site_stats" GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "healthy", "running"))
	l.row()

	b.add(l.next(gridCols, 14), table("Best source per site (now)",
		"The source each site's scheduler found to show new articles first most often (rate × first share), and how many sources it polls. Per-source detail: Crawler · Site → Sources.",
		`WITH lt AS (SELECT site, max(_timestamp) AS ts FROM "crawler_site_stats" GROUP BY site)
SELECT s.site AS x_axis_1, coalesce(s.best_source_kind, '') AS x_axis_2, coalesce(s.best_source, '(learning)') AS x_axis_3,
  s.sources_active AS y_axis_1, s.sources_total AS y_axis_2, s.discover_probes AS y_axis_3
FROM "crawler_site_stats" s JOIN lt ON s.site = lt.site AND s._timestamp = lt.ts ORDER BY x_axis_2, x_axis_1`,
		[]string{"site", "best kind", "best source"},
		[]string{"sources active", "sources found", "discovery requests"}))
	l.row()

	b.add(l.next(gridCols, 14), table("Coverage per site (now)",
		"How much of what each site publishes we find. coverage %: new articles seen ÷ capture–recapture estimate of articles published, from the two sources that share the most new articles (an upper bound: those sources are not independent; empty until they share 5). single-source %: new articles only one source showed. late %: new articles found more than 30 min after publication. text %: fetched article pages with main text. See METRICS.md → Coverage.",
		`WITH lt AS (SELECT site, max(_timestamp) AS ts FROM "crawler_site_stats" GROUP BY site),
a AS (SELECT site, round(100.0 * sum(CASE WHEN late THEN 1 ELSE 0 END) / nullif(sum(CASE WHEN class = 'new' THEN 1 ELSE 0 END), 0), 0) AS late_pct,
  round(100.0 * sum(CASE WHEN has_text THEN 1 ELSE 0 END) / nullif(sum(CASE WHEN status = 200 THEN 1 ELSE 0 END), 0), 0) AS text_pct
  FROM "crawler_articles" GROUP BY site)
SELECT s.site AS x_axis_1, coalesce(s.coverage_pair, '(not enough overlap yet)') AS x_axis_2,
  round(s.coverage_pct, 0) AS y_axis_1, s.coverage_seen AS y_axis_2, round(s.coverage_est_total, 0) AS y_axis_3,
  round(s.single_source_pct, 0) AS y_axis_4, a.late_pct AS y_axis_5, a.text_pct AS y_axis_6
FROM "crawler_site_stats" s JOIN lt ON s.site = lt.site AND s._timestamp = lt.ts LEFT JOIN a ON a.site = s.site
ORDER BY y_axis_1`,
		[]string{"site", "sources compared"},
		[]string{"coverage %", "seen", "estimated", "single-source %", "late %", "text %"}))
	l.row()

	b.add(l.next(gridCols, 14), table("Budget and health per site",
		"Requests by kind, success rate and HTTP response time. Budget utilisation over time is in the chart below.",
		`SELECT site AS x_axis_1,
  max(rpm_limit) AS y_axis_1,
  count(*) AS y_axis_2,
  sum(CASE WHEN kind = 'home' AND hop = 0 THEN 1 ELSE 0 END) AS y_axis_3,
  sum(CASE WHEN kind IN ('section', 'feed', 'sitemap') AND hop = 0 THEN 1 ELSE 0 END) AS y_axis_4,
  sum(CASE WHEN kind = 'discover' AND hop = 0 THEN 1 ELSE 0 END) AS y_axis_5,
  sum(CASE WHEN kind = 'article' AND hop = 0 THEN 1 ELSE 0 END) AS y_axis_6,
  sum(CASE WHEN hop > 0 THEN 1 ELSE 0 END) AS y_axis_7,
  round(100.0 * sum(CASE WHEN status = 200 OR status = 304 THEN 1 ELSE 0 END) / count(*), 1) AS y_axis_8,
  round(approx_percentile_cont(ms, 0.5)) AS y_axis_9,
  round(approx_percentile_cont(ms, 0.95)) AS y_axis_10
FROM "crawler_requests" GROUP BY x_axis_1 ORDER BY y_axis_8 ASC`,
		[]string{"site"},
		[]string{"rpm limit", "requests", "homepage", "feed / sitemap", "discovery", "article", "redirect hops", "ok %", "response p50 ms", "response p95 ms"}))
	l.row()

	b.add(l.next(gridCols/2, 12), timeseries("bar", "New articles per site",
		"New articles by discovery time, 10-minute buckets.",
		`SELECT histogram(_timestamp, '10 minute') AS x_axis_1, site AS breakdown_1, count(DISTINCT url) AS y_axis_1
FROM "crawler_articles" WHERE class = 'new' GROUP BY x_axis_1, breakdown_1 ORDER BY x_axis_1`,
		"site", "new articles"))
	b.add(l.next(gridCols/2, 12), timeseries("line", "Budget utilisation % per site",
		"Requests in the last minute ÷ allowed per minute (60 in setup, rpm after). Below ~90% in steady state = unused budget.",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1, site AS breakdown_1, round(avg(budget_util_pct), 1) AS y_axis_1
FROM "crawler_site_stats" GROUP BY x_axis_1, breakdown_1 ORDER BY x_axis_1`,
		"site", "budget %"))
	l.row()

	b.add(l.next(gridCols/2, 12), timeseries("line", "Requests per minute per site",
		"All requests including redirect hops.",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1, site AS breakdown_1, count(*) AS y_axis_1
FROM "crawler_requests" GROUP BY x_axis_1, breakdown_1 ORDER BY x_axis_1`,
		"site", "requests/min"))
	b.add(l.next(gridCols/2, 12), timeseries("bar", "Non-200 responses per site",
		"Errors (status 0), blocks and challenges (403, 202, 429), 5-minute buckets.",
		`SELECT histogram(_timestamp, '5 minute') AS x_axis_1, site AS breakdown_1, count(*) AS y_axis_1
FROM "crawler_requests" WHERE coalesce(status, 0) <> 200 GROUP BY x_axis_1, breakdown_1 ORDER BY x_axis_1`,
		"site", "responses"))
	return b
}

func siteDetail() dashboard {
	v := variable{
		Type: "query_values", Name: "site", Label: "Site",
		QueryData: &queryData{StreamType: "logs", Stream: "crawler_requests", Field: "site", MaxRecordSize: 200, Filter: []any{}},
		Options:   []any{},
	}
	b := newDashboard("Crawler · Site",
		"One site in detail: budget, responses, discoveries, backlog. Pick the site at the top. Definitions: METRICS.md.", "3h", []variable{v})
	l := &layout{}
	const site = `site = '$site'`

	b.add(l.next(gridCols/5, 7), decimals(1, metric("Report latency p50 (min)",
		"Median minutes from publication to report (article fetched and delivered), new articles of this site. The number that matters: lower is better.",
		`SELECT round(approx_percentile_cont(report_delay_s, 0.5) / 60.0, 1) AS y_axis_1 FROM "crawler_articles" WHERE `+site+` AND class = 'new'`)))
	b.add(l.next(gridCols/5, 7), metric("Polling delay p50 (s)",
		pollDelayDesc,
		`SELECT `+pollDelay+` AS y_axis_1 FROM "crawler_articles" WHERE `+site+` AND class = 'new'`))
	b.add(l.next(gridCols/5, 7), metric("Queue wait p50 (s)",
		queueWaitDesc,
		`SELECT `+queueWait+` AS y_axis_1 FROM "crawler_articles" WHERE `+site+` AND class = 'new'`))
	b.add(l.next(gridCols/5, 7), metric("New articles",
		"Articles published after the crawler started (class=new), deduplicated by URL.",
		`SELECT count(DISTINCT url) AS y_axis_1 FROM "crawler_articles" WHERE `+site+` AND class = 'new'`))
	b.add(l.next(gridCols/5, 7), decimals(1, metric("Report latency p90 (min)",
		"90th percentile of minutes from publication to report, new articles of this site: the slow tail (site lag, polling and queue wait split in Crawler · Overview → Report latency per site).",
		`SELECT round(approx_percentile_cont(report_delay_s, 0.9) / 60.0, 1) AS y_axis_1 FROM "crawler_articles" WHERE `+site+` AND class = 'new'`)))
	l.row()

	b.add(l.next(gridCols, 12), logLine("Report latency (min)",
		"p50 and p90 of publication → report (article delivered) in minutes, new articles, by report time, 5-minute buckets, log scale (1 min and 10 h both readable). Low-volume sites leave gaps.", "min",
		`SELECT histogram(_timestamp, '5 minute') AS x_axis_1,
  round(approx_percentile_cont(report_delay_s, 0.5) / 60.0, 1) AS y_axis_1, round(approx_percentile_cont(report_delay_s, 0.9) / 60.0, 1) AS y_axis_2
FROM "crawler_articles" WHERE `+site+` AND class = 'new' GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "p50", "p90"))
	l.row()

	b.add(l.next(gridCols/2, 14), latencySplitOverTime(site))
	b.add(l.next(gridCols/2, 14), latencySplitTable(site))
	l.row()

	b.add(l.next(gridCols/3, 9), table("Health (now)",
		healthDesc,
		`WITH lt AS (SELECT max(_timestamp) AS ts FROM "crawler_site_stats" WHERE `+site+`)
SELECT `+healthCase+` AS x_axis_1, s.health_reason AS x_axis_2, s.phase AS x_axis_3
FROM "crawler_site_stats" s JOIN lt ON s._timestamp = lt.ts WHERE s.`+site,
		[]string{"health", "reason", "phase"}, nil))
	b.add(l.next(2*gridCols/3, 9), timeseries("line", "Healthy (1 = ok)",
		"0 in a minute where any stats snapshot was unhealthy; the reasons are in Warnings and errors (worker unhealthy).",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1, min(CASE WHEN healthy THEN 1 ELSE 0 END) AS y_axis_1
FROM "crawler_site_stats" WHERE `+site+` GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "healthy"))
	l.row()

	b.add(l.next(gridCols, 16), table("Sources (now)",
		"Every source the worker found and how it compares. first share = smoothed share of the links new to it that it showed before any other source (0.5 = no data yet). lead = seconds ahead of the runner-up when first; lag = seconds behind the first source when not. budget % = its polls ÷ all the site's requests, last 10 min: the scheduler moves this towards the source that shows articles first. best = the one it counts on now.",
		`WITH lt AS (SELECT url, max(_timestamp) AS ts FROM "crawler_source_stats" WHERE `+site+` GROUP BY url),
  snap AS (SELECT max(_timestamp) AS ts FROM "crawler_source_stats" WHERE `+site+`)
SELECT CASE WHEN s.best THEN 'BEST' ELSE '' END AS x_axis_1, s.kind AS x_axis_2, s.url AS x_axis_3, s.state AS x_axis_4, s.origin AS x_axis_5,
  round(s.first_share, 2) AS y_axis_1, round(s.lead_s) AS y_axis_2, round(s.lag_s) AS y_axis_3,
  s.new_total AS y_axis_4, s.seconds AS y_axis_5, round(s.rate_per_h, 1) AS y_axis_6,
  round(s.budget_share_pct) AS y_axis_7, s.polls AS y_axis_8, round(s.not_modified_pct) AS y_axis_9, s.errors_in_row AS y_axis_10
FROM "crawler_source_stats" s JOIN lt ON s.url = lt.url AND s._timestamp = lt.ts CROSS JOIN snap
WHERE s.`+site+` AND s._timestamp >= snap.ts - 45000000
ORDER BY x_axis_1 DESC, y_axis_7 DESC`,
		[]string{"best", "kind", "url", "state", "found via"},
		[]string{"first share", "lead s", "lag s", "first finds", "later finds", "new/h", "budget %", "polls", "304 %", "errors in row"}))
	l.row()

	b.add(l.next(gridCols/2, 12), timeseries("bar", "New articles by source kind",
		"Which kind of source found each new article first (source_kind), 10-minute buckets.",
		`SELECT histogram(_timestamp, '10 minute') AS x_axis_1, source_kind AS breakdown_1, count(DISTINCT url) AS y_axis_1
FROM "crawler_articles" WHERE `+site+` AND class = 'new' GROUP BY x_axis_1, breakdown_1 ORDER BY x_axis_1`,
		"source kind", "articles"))
	b.add(l.next(gridCols/2, 12), timeseries("line", "Budget share by source (%)",
		"Each source's share of the site's requests over the last 10 min. A rising line = the scheduler moving polls to that source.",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1, kind || ' ' || url AS breakdown_1, round(avg(budget_share_pct), 1) AS y_axis_1
FROM "crawler_source_stats" WHERE `+site+` GROUP BY x_axis_1, breakdown_1 ORDER BY x_axis_1`,
		"source", "budget %"))
	l.row()

	b.add(l.next(gridCols/2, 12), timeseries("line", "Requests per minute vs limit",
		"requests = all requests incl. redirect hops; limit = rpm (60/min in the setup phase).",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1, count(*) AS y_axis_1,
  max(CASE WHEN phase = 'setup' THEN 60 ELSE rpm_limit END) AS y_axis_2
FROM "crawler_requests" WHERE `+site+` GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "requests", "limit"))
	b.add(l.next(gridCols/2, 12), timeseries("bar", "Requests by kind",
		"Where the budget goes: source polls (home, feed, sitemap), discovery probes, article fetches, redirect hops.",
		`SELECT histogram(_timestamp, '5 minute') AS x_axis_1,
  CASE WHEN hop > 0 THEN 'redirect' ELSE kind END AS breakdown_1, count(*) AS y_axis_1
FROM "crawler_requests" WHERE `+site+` GROUP BY x_axis_1, breakdown_1 ORDER BY x_axis_1`,
		"kind", "requests"))
	l.row()

	b.add(l.next(gridCols/2, 12), timeseries("bar", "Status codes",
		"0 = network error or timeout.",
		`SELECT histogram(_timestamp, '5 minute') AS x_axis_1, cast(coalesce(status, 0) AS VARCHAR) AS breakdown_1, count(*) AS y_axis_1
FROM "crawler_requests" WHERE `+site+` GROUP BY x_axis_1, breakdown_1 ORDER BY x_axis_1`,
		"status", "responses"))
	b.add(l.next(gridCols/2, 12), timeseries("line", "HTTP response time (ms)",
		"Request round-trip time, p50 and p95 per 5 minutes (not discovery latency).",
		`SELECT histogram(_timestamp, '5 minute') AS x_axis_1,
  round(approx_percentile_cont(ms, 0.5)) AS y_axis_1, round(approx_percentile_cont(ms, 0.95)) AS y_axis_2
FROM "crawler_requests" WHERE `+site+` GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "p50", "p95"))
	l.row()

	b.add(l.next(gridCols, 12), timeseries("bar", "Articles by class",
		"Only new counts. Many resurfaced = homepage rotation, not discovery.",
		`SELECT histogram(_timestamp, '10 minute') AS x_axis_1, class AS breakdown_1, count(DISTINCT url) AS y_axis_1
FROM "crawler_articles" WHERE `+site+` GROUP BY x_axis_1, breakdown_1 ORDER BY x_axis_1`,
		"class", "articles"))
	l.row()

	b.add(l.next(gridCols/3, 12), timeseries("line", "Article queue",
		"queue = new articles found but not fetched yet; oldest = minutes the longest-waiting one has waited since discovery. Both growing = article fetches cannot keep up (starvation): the queue part of the latency will follow.",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1, max(queue_len) AS y_axis_1, round(max(queue_oldest_s) / 60.0, 1) AS y_axis_2
FROM "crawler_site_stats" WHERE `+site+` GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "queue", "oldest min"))
	b.add(l.next(gridCols/3, 12), timeseries("line", "Homepage poll interval (s)",
		"Seconds between homepage polls (EWMA): the floor on discovery delay for this source.",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1, round(avg(home_poll_interval_s), 1) AS y_axis_1
FROM "crawler_site_stats" WHERE `+site+` GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "seconds"))
	b.add(l.next(gridCols/3, 12), timeseries("line", "Budget utilisation %",
		"Requests in the last minute ÷ allowed per minute.",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1, round(avg(budget_util_pct), 1) AS y_axis_1
FROM "crawler_site_stats" WHERE `+site+` GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "budget %"))
	l.row()

	b.add(l.next(gridCols, 18), latestNewArticles(site))
	l.row()

	b.add(l.next(gridCols, 12), table("Warnings, errors and health changes",
		"Newest first, from the crawler log. worker starting / healthy / unhealthy mark health changes.",
		`SELECT _timestamp AS x_axis_1, level AS x_axis_2, msg AS x_axis_3, coalesce(reason, err, why) AS x_axis_4, cast(status AS VARCHAR) AS x_axis_5
FROM "crawler_logs" WHERE `+site+` AND (level IN ('WARN', 'ERROR') OR msg IN ('worker healthy', 'worker starting')) ORDER BY _timestamp DESC LIMIT 100`,
		[]string{"time", "level", "message", "reason / error", "status"}, nil))
	return b
}

// nowMicros is the current time in _timestamp units (microseconds).
const nowMicros = `cast(to_unixtime(now()) AS BIGINT) * 1000000`

// latestHealth is a CTE pair giving each site's newest stats row ("h":
// site, healthy, health_reason, ts).
const latestHealth = `lt AS (SELECT site, max(_timestamp) AS ts FROM "crawler_site_stats" GROUP BY site),
h AS (SELECT s.site, s.healthy, s.health_state, s.health_reason, s.queue_len, s.queue_oldest_s, s._timestamp AS ts FROM "crawler_site_stats" s JOIN lt ON s.site = lt.site AND s._timestamp = lt.ts)`

// healthCase turns a newest stats row (healthy, health_state, ts) into OK /
// STARTING / UNHEALTHY / STOPPED (no report for 90 s).
const healthCase = `CASE WHEN ts <= ` + nowMicros + ` - 90000000 THEN 'STOPPED' WHEN healthy THEN 'OK'
  WHEN health_state = 'starting' THEN 'STARTING' ELSE 'UNHEALTHY' END`

const healthDesc = "OK = last homepage poll answered 200 with article links on it, and new article links are being found. STARTING = the page loads with article links but no new article has appeared since the crawler started: not proven yet, not counted as healthy. UNHEALTHY = reason is the first failed check; challenged (…), backing off … = the site answered with a bot wall or rate limit and we are cooling off. STOPPED = no report for 90 s."

// workers is the at-a-glance board: one row per running worker with the
// numbers that matter (requests sent, new articles found, how fast).
func workers() dashboard {
	b := newDashboard("Crawler · Workers",
		"Every site worker, requests sent, new articles discovered and discovery delay. Definitions: METRICS.md.", "6h", nil)
	b.Refresh = 30
	l := &layout{}

	b.add(l.next(gridCols/8, 7), metric("Healthy workers",
		"Workers whose last homepage poll answered 200 with article links on it, and that found a new article link recently (see the Workers table for reasons).",
		`WITH `+latestHealth+`
SELECT sum(CASE WHEN healthy AND ts > `+nowMicros+` - 90000000 THEN 1 ELSE 0 END) AS y_axis_1 FROM h`))
	b.add(l.next(gridCols/8, 7), metric("Workers running",
		"Sites whose worker reported in the last 90 seconds.",
		`SELECT count(DISTINCT site) AS y_axis_1 FROM "crawler_site_stats"
WHERE _timestamp > `+nowMicros+` - 90000000`))
	b.add(l.next(gridCols/8, 7), metric("New articles discovered",
		"Articles published after the crawler started (class=new), deduplicated by URL.",
		`SELECT count(DISTINCT url) AS y_axis_1 FROM "crawler_articles" WHERE class = 'new'`))
	b.add(l.next(gridCols/8, 7), metric("Startup articles (not new)",
		"Already on the homepage when the crawler started. Reported so every site shows data from the first minutes; never counted as discovered.",
		`SELECT count(DISTINCT url) AS y_axis_1 FROM "crawler_articles" WHERE class = 'startup'`))
	b.add(l.next(gridCols/8, 7), metric("Requests sent",
		"Every request, redirect hops included.",
		`SELECT count(*) AS y_axis_1 FROM "crawler_requests"`))
	b.add(l.next(gridCols/8, 7), decimals(1, metric("Report latency p50 (min)",
		"Median minutes from publication to report (article fetched and delivered), new articles. The number that matters: lower is better.",
		`SELECT round(approx_percentile_cont(report_delay_s, 0.5) / 60.0, 1) AS y_axis_1 FROM "crawler_articles" WHERE class = 'new'`)))
	b.add(l.next(gridCols/8, 7), metric("Queue wait p50 (s)",
		queueWaitDesc,
		`SELECT `+queueWait+` AS y_axis_1 FROM "crawler_articles" WHERE class = 'new'`))
	b.add(l.next(gridCols/8, 7), metric("Polling delay p50 (s)",
		pollDelayDesc,
		`SELECT `+pollDelay+` AS y_axis_1 FROM "crawler_articles" WHERE class = 'new'`))
	l.row()

	b.add(l.next(gridCols/2, 7), metric("Articles queued now",
		"New articles found but not fetched yet, all running workers (latest snapshot each). Rising over time = fetches falling behind: see Article queue per site.",
		`WITH `+latestHealth+`
SELECT sum(CASE WHEN ts > `+nowMicros+` - 90000000 THEN queue_len ELSE 0 END) AS y_axis_1 FROM h`))
	b.add(l.next(gridCols/2, 7), decimals(1, metric("Oldest queued article now (min)",
		"The longest any queued new article has waited since discovery, across running workers. Should stay near the article fetch interval; a steady climb = starvation somewhere (Workers table: oldest queued min).",
		`WITH `+latestHealth+`
SELECT round(max(CASE WHEN ts > `+nowMicros+` - 90000000 THEN queue_oldest_s ELSE 0 END) / 60.0, 1) AS y_axis_1 FROM h`)))
	l.row()

	b.add(l.next(gridCols/3, 16), latencyPerSiteTable())
	b.add(l.next(2*gridCols/3, 16), latencyPerSiteChart())
	l.row()

	b.add(l.next(gridCols/2, 18), latencySplitPerSiteChart())
	b.add(l.next(gridCols/2, 18), latencySplitPerSiteTable())
	l.row()

	b.add(l.next(gridCols, 20), decimals(1, table("Workers",
		"health: OK = last homepage poll answered 200 with article links on it and new article links are being found; STARTING = loads with article links, no new article yet (not proven, not counted healthy); UNHEALTHY = the first check that failed is in reason (challenged … backing off = bot wall / rate limit, cooling off); STOPPED = no report for 90 s. budget % = use of the allowed rate over the last 2 min. polling delay = the most our polling added, median seconds (p90, late % and the full split: Report latency per site). startup = already on the homepage when the crawler started: reported, never counted as new.",
		`WITH st AS (
  SELECT site, max(_timestamp) AS last_ts, max(phase) AS phase, max(rpm_limit) AS rpm, max(budget_used_total) AS req,
    avg(CASE WHEN _timestamp > `+nowMicros+` - 120000000 THEN budget_util_pct END) AS util
  FROM "crawler_site_stats" GROUP BY site),
ar AS (
  SELECT site, count(DISTINCT CASE WHEN class = 'new' THEN url END) AS new_articles,
    count(DISTINCT CASE WHEN class = 'startup' THEN url END) AS startup_articles,
    approx_percentile_cont(CASE WHEN class = 'new' THEN report_delay_s END, 0.5) AS p50,
    approx_percentile_cont(CASE WHEN class = 'new' THEN poll_gap_s END, 0.5) AS poll_delay
  FROM "crawler_articles" GROUP BY site),
`+latestHealth+`
SELECT st.site AS x_axis_1,
  CASE WHEN st.last_ts <= `+nowMicros+` - 90000000 THEN 'STOPPED'
       WHEN h.healthy THEN 'OK' WHEN h.health_state = 'starting' THEN 'STARTING' ELSE 'UNHEALTHY' END AS x_axis_2,
  coalesce(h.health_reason, '') AS x_axis_3,
  st.phase AS x_axis_4,
  st.rpm AS y_axis_1, st.req AS y_axis_2, round(st.util) AS y_axis_3,
  coalesce(ar.new_articles, 0) AS y_axis_4, round(ar.p50 / 60.0, 1) AS y_axis_5,
  round(ar.poll_delay) AS y_axis_6, coalesce(ar.startup_articles, 0) AS y_axis_7,
  h.queue_len AS y_axis_8, round(h.queue_oldest_s / 60.0, 1) AS y_axis_9
FROM st LEFT JOIN ar ON st.site = ar.site LEFT JOIN h ON st.site = h.site
ORDER BY x_axis_2 DESC, y_axis_4 DESC`,
		[]string{"site", "health", "reason", "phase"},
		[]string{"rpm limit", "requests sent", "budget %", "new articles", "report latency p50 min", "polling delay p50 s", "startup (not new)", "queue now", "oldest queued min"})))
	l.row()

	b.add(l.next(gridCols/2, 12), timeseries("line", "Article queue per site",
		"New articles found but not fetched yet, per site (max per minute). A line that keeps rising = that site's article fetches cannot keep up: an early warning of starvation, before it shows in the latency.",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1, site AS breakdown_1, max(queue_len) AS y_axis_1
FROM "crawler_site_stats" GROUP BY x_axis_1, breakdown_1 ORDER BY x_axis_1`,
		"site", "queued"))
	b.add(l.next(gridCols/2, 12), timeseries("line", "Oldest queued article per site (min)",
		"Minutes the longest-waiting queued new article has waited since discovery (0 = queue empty). Rising steadily = starvation: the site's requests go elsewhere (source polls, discovery) or its rpm is too small for its volume.",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1, site AS breakdown_1, round(max(queue_oldest_s) / 60.0, 1) AS y_axis_1
FROM "crawler_site_stats" GROUP BY x_axis_1, breakdown_1 ORDER BY x_axis_1`,
		"site", "oldest min"))
	l.row()

	b.add(l.next(gridCols/2, 12), timeseries("bar", "Articles reported, by class",
		"10-minute buckets. new = published after the crawler started (counts). startup = on the homepage when the crawler started (does not count). resurfaced / unknown / future: see METRICS.md.",
		`SELECT histogram(_timestamp, '10 minute') AS x_axis_1, class AS breakdown_1, count(DISTINCT url) AS y_axis_1
FROM "crawler_articles" GROUP BY x_axis_1, breakdown_1 ORDER BY x_axis_1`,
		"class", "articles"))
	b.add(l.next(gridCols/2, 12), timeseries("line", "Requests sent per minute",
		"All sites together, redirect hops included. Drops at the end of the 10-minute setup phase.",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1, count(*) AS y_axis_1
FROM "crawler_requests" GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "requests/min"))
	return b
}

// pollDelay is the crawler's own part of the discovery delay: the median
// poll gap (discovered − the finding source's previous answer, which did not
// list the link yet), in seconds. At most this much of the delay is ours; the
// rest is the time the site took to list the article.
const pollDelay = `round(approx_percentile_cont(poll_gap_s, 0.5), 0)`

// queueWait is the median wait between discovering an article's URL and
// reporting the article (fetch queue + the fetch itself), in seconds.
const queueWait = `round(approx_percentile_cont(queue_wait_s, 0.5), 0)`

const queueWaitDesc = "Median seconds from discovering an article's URL to reporting the article: waiting in the fetch queue plus the fetch. Ours entirely; high = the article queue is backed up (e.g. a newly found sitemap's backlog) or the budget is too small."

const pollDelayDesc = "The crawler's part of the discovery delay, median seconds: time between the poll that found an article and the previous poll of the same source, which did not list it yet. At most this much of the delay is ours; the rest is the site listing the article late (old stories moved onto the homepage, slow sitemaps). Only articles whose source had a previous answer."

// latencyPerSiteTable is the headline number per site: report latency
// (publication → report) of new articles and its split, worst site first.
func latencyPerSiteTable() panel {
	return decimals(1, table("Report latency per site",
		"Minutes from publication to report (article fetched and delivered), new articles only. late % = URL found more than 30 min after publication. Split, report latency = site lag + poll gap + queue wait: site lag = the least the site took to list the article (find a faster source); poll gap = time since the finding source's previous answer, the most our polling added (budget); queue wait = URL found → article reported (fetch queue backed up). Medians of the parts need not add up. Worst p50 first. Not HTTP latency.",
		`SELECT site AS x_axis_1, count(DISTINCT url) AS y_axis_1,
  round(approx_percentile_cont(report_delay_s, 0.5) / 60.0, 1) AS y_axis_2,
  round(approx_percentile_cont(report_delay_s, 0.9) / 60.0, 1) AS y_axis_3,
  round(100.0 * sum(CASE WHEN late THEN 1 ELSE 0 END) / count(*), 0) AS y_axis_4,
  round(approx_percentile_cont(poll_gap_s, 0.5) / 60.0, 1) AS y_axis_5,
  round(approx_percentile_cont(site_lag_s, 0.5) / 60.0, 1) AS y_axis_6,
  round(approx_percentile_cont(queue_wait_s, 0.5) / 60.0, 1) AS y_axis_7
FROM "crawler_articles" WHERE class = 'new' GROUP BY x_axis_1 ORDER BY y_axis_2 DESC`,
		[]string{"site"},
		[]string{"new", "p50 min", "p90 min", "late %", "poll gap p50 min", "site lag p50 min", "queue wait p50 min"}))
}

// latencyPerSiteChart plots each site's median report latency over time.
func latencyPerSiteChart() panel {
	return logLine("Report latency p50 per site (min)",
		"Median minutes from publication to report (article delivered), new articles, by report time, 5-minute buckets, log scale, one line per site (click the legend to isolate one). Low-volume sites leave gaps. One site in detail: Crawler · Site.", "min",
		`SELECT histogram(_timestamp, '5 minute') AS x_axis_1, site AS breakdown_1,
  round(approx_percentile_cont(report_delay_s, 0.5) / 60.0, 1) AS y_axis_1
FROM "crawler_articles" WHERE class = 'new' GROUP BY x_axis_1, breakdown_1 ORDER BY x_axis_1`,
		"site", "p50 min")
}
