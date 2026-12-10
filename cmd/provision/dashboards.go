package main

// The dashboards. Every panel is SQL over the crawler's streams (fields are
// documented in METRICS.md). Dashboard time range filters all panels; runs
// never overlap in time, so the range also selects the run.

// gridCols is the width of the OpenObserve dashboard grid.
const gridCols = 192

func overview() dashboard {
	b := newDashboard("Crawler · Overview",
		"All sites: budget use, health and discoveries. Definitions: METRICS.md.", "3h", nil)
	l := &layout{}

	b.add(l.next(gridCols/5, 7), metric("Healthy workers (now)",
		"Newest run: last homepage poll answered 200 with article links on it, and a new article link was found recently.",
		`WITH `+latestHealth+`
SELECT sum(CASE WHEN healthy AND ts > `+nowMicros+` - 90000000 THEN 1 ELSE 0 END) AS y_axis_1 FROM h`))
	b.add(l.next(gridCols/5, 7), metric("New articles",
		"Articles published after the run started (class=new), deduplicated by URL.",
		`SELECT count(DISTINCT url) AS y_axis_1 FROM "crawler_articles" WHERE class = 'new'`))
	b.add(l.next(gridCols/5, 7), metric("Discovery delay p50 (s)",
		"Median seconds from publication to discovery, new articles only.",
		`SELECT approx_percentile_cont(delay_s, 0.5) AS y_axis_1 FROM "crawler_articles" WHERE class = 'new'`))
	b.add(l.next(gridCols/5, 7), metric("Requests",
		"Every request sent, redirect hops included.",
		`SELECT count(*) AS y_axis_1 FROM "crawler_requests"`))
	b.add(l.next(gridCols/5, 7), metric("Non-200 responses %",
		"Errors, blocks (403, 202 challenge) and redirects, as a share of all requests.",
		`SELECT round(100.0 * sum(CASE WHEN coalesce(status, 0) <> 200 THEN 1 ELSE 0 END) / count(*), 1) AS y_axis_1 FROM "crawler_requests"`))
	l.row()

	b.add(l.next(gridCols, 14), table("Discovery per site",
		"new counts; resurfaced = old articles rotated onto the homepage; unknown = no zoned publish time; startup = on the homepage when the run began (reported, not counted).",
		`SELECT site AS x_axis_1,
  count(DISTINCT CASE WHEN class = 'new' THEN url END) AS y_axis_1,
  count(DISTINCT CASE WHEN class = 'resurfaced' THEN url END) AS y_axis_2,
  count(DISTINCT CASE WHEN class = 'unknown' THEN url END) AS y_axis_3,
  count(DISTINCT CASE WHEN class = 'future' THEN url END) AS y_axis_4,
  round(approx_percentile_cont(delay_s, 0.5)) AS y_axis_5,
  round(approx_percentile_cont(delay_s, 0.9)) AS y_axis_6,
  round(100.0 * sum(CASE WHEN has_published THEN 1 ELSE 0 END) / count(*), 0) AS y_axis_7,
  count(DISTINCT CASE WHEN class = 'startup' THEN url END) AS y_axis_8
FROM "crawler_articles" GROUP BY x_axis_1 ORDER BY y_axis_1 DESC`,
		[]string{"site"},
		[]string{"new", "resurfaced", "unknown", "future", "delay p50 s", "delay p90 s", "% with publish time", "startup (not new)"}))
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

	b.add(l.next(gridCols, 14), table("Budget and health per site",
		"Requests by kind, success rate and latency. Budget utilisation over time is in the chart below.",
		`SELECT site AS x_axis_1,
  max(rpm_limit) AS y_axis_1,
  count(*) AS y_axis_2,
  sum(CASE WHEN kind = 'home' AND hop = 0 THEN 1 ELSE 0 END) AS y_axis_3,
  sum(CASE WHEN kind = 'article' AND hop = 0 THEN 1 ELSE 0 END) AS y_axis_4,
  sum(CASE WHEN hop > 0 THEN 1 ELSE 0 END) AS y_axis_5,
  round(100.0 * sum(CASE WHEN status = 200 THEN 1 ELSE 0 END) / count(*), 1) AS y_axis_6,
  round(approx_percentile_cont(ms, 0.5)) AS y_axis_7,
  round(approx_percentile_cont(ms, 0.95)) AS y_axis_8
FROM "crawler_requests" GROUP BY x_axis_1 ORDER BY y_axis_6 ASC`,
		[]string{"site"},
		[]string{"rpm limit", "requests", "homepage", "article", "redirect hops", "ok %", "latency p50 ms", "latency p95 ms"}))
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

	b.add(l.next(gridCols/3, 9), table("Health (now)",
		healthDesc,
		`WITH lt AS (SELECT max(_timestamp) AS ts FROM "crawler_site_stats" WHERE `+site+` AND `+latestRun+`)
SELECT `+healthCase+` AS x_axis_1, s.health_reason AS x_axis_2, s.phase AS x_axis_3
FROM "crawler_site_stats" s JOIN lt ON s._timestamp = lt.ts WHERE s.`+site,
		[]string{"health", "reason", "phase"}, nil))
	b.add(l.next(2*gridCols/3, 9), timeseries("line", "Healthy (1 = ok)",
		"0 in a minute where any stats snapshot was unhealthy; the reasons are in Warnings and errors (worker unhealthy).",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1, min(CASE WHEN healthy THEN 1 ELSE 0 END) AS y_axis_1
FROM "crawler_site_stats" WHERE `+site+` GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "healthy"))
	l.row()

	b.add(l.next(gridCols/2, 12), timeseries("line", "Requests per minute vs limit",
		"requests = all requests incl. redirect hops; limit = rpm (60/min in the setup phase).",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1, count(*) AS y_axis_1,
  max(CASE WHEN phase = 'setup' THEN 60 ELSE rpm_limit END) AS y_axis_2
FROM "crawler_requests" WHERE `+site+` GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "requests", "limit"))
	b.add(l.next(gridCols/2, 12), timeseries("bar", "Requests by kind",
		"Where the budget goes: homepage polls, article fetches, redirect hops.",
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
	b.add(l.next(gridCols/2, 12), timeseries("line", "Latency (ms)",
		"p50 and p95 per 5 minutes.",
		`SELECT histogram(_timestamp, '5 minute') AS x_axis_1,
  round(approx_percentile_cont(ms, 0.5)) AS y_axis_1, round(approx_percentile_cont(ms, 0.95)) AS y_axis_2
FROM "crawler_requests" WHERE `+site+` GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "p50", "p95"))
	l.row()

	b.add(l.next(gridCols/2, 12), timeseries("bar", "Articles by class",
		"Only new counts. Many resurfaced = homepage rotation, not discovery.",
		`SELECT histogram(_timestamp, '10 minute') AS x_axis_1, class AS breakdown_1, count(DISTINCT url) AS y_axis_1
FROM "crawler_articles" WHERE `+site+` GROUP BY x_axis_1, breakdown_1 ORDER BY x_axis_1`,
		"class", "articles"))
	b.add(l.next(gridCols/2, 12), timeseries("line", "Discovery delay (s)",
		"p50 and p90 of publication → discovery, new articles, 30-minute buckets. Compare with the homepage poll interval: close = budget-bound.",
		`SELECT histogram(_timestamp, '30 minute') AS x_axis_1,
  round(approx_percentile_cont(delay_s, 0.5)) AS y_axis_1, round(approx_percentile_cont(delay_s, 0.9)) AS y_axis_2
FROM "crawler_articles" WHERE `+site+` AND class = 'new' GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "p50", "p90"))
	l.row()

	b.add(l.next(gridCols/3, 12), timeseries("line", "Article backlog",
		"Articles found but not fetched yet. Growing = article fetches cannot keep up.",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1, max(queue_len) AS y_axis_1
FROM "crawler_site_stats" WHERE `+site+` GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "queue"))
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

	b.add(l.next(gridCols, 14), table("Latest new articles",
		"Newest first.",
		`SELECT discovered_at AS x_axis_1, title AS x_axis_2, url AS x_axis_3, published_at AS x_axis_4, round(delay_s) AS y_axis_1
FROM "crawler_articles" WHERE `+site+` AND class = 'new' ORDER BY _timestamp DESC LIMIT 100`,
		[]string{"discovered", "title", "url", "published"}, []string{"delay s"}))
	l.row()

	b.add(l.next(gridCols, 12), table("Warnings, errors and health changes",
		"Newest first, from the crawler log. worker starting / healthy / unhealthy mark health changes.",
		`SELECT _timestamp AS x_axis_1, level AS x_axis_2, msg AS x_axis_3, coalesce(reason, err) AS x_axis_4, cast(status AS VARCHAR) AS x_axis_5
FROM "crawler_logs" WHERE `+site+` AND (level IN ('WARN', 'ERROR') OR msg IN ('worker healthy', 'worker starting')) ORDER BY _timestamp DESC LIMIT 100`,
		[]string{"time", "level", "message", "reason / error", "status"}, nil))
	return b
}

// latestRun limits a query to the newest run (each crawler start is one).
const latestRun = `run_id = (SELECT max(run_id) FROM "crawler_site_stats")`

// nowMicros is the current time in _timestamp units (microseconds).
const nowMicros = `cast(to_unixtime(now()) AS BIGINT) * 1000000`

// latestHealth is a CTE pair giving each site's newest stats row ("h":
// site, healthy, health_reason, ts) in the newest run.
const latestHealth = `lt AS (SELECT site, max(_timestamp) AS ts FROM "crawler_site_stats" WHERE ` + latestRun + ` GROUP BY site),
h AS (SELECT s.site, s.healthy, s.health_state, s.health_reason, s._timestamp AS ts FROM "crawler_site_stats" s JOIN lt ON s.site = lt.site AND s._timestamp = lt.ts)`

// healthCase turns a newest stats row (healthy, health_state, ts) into OK /
// STARTING / UNHEALTHY / STOPPED (no report for 90 s).
const healthCase = `CASE WHEN ts <= ` + nowMicros + ` - 90000000 THEN 'STOPPED' WHEN healthy THEN 'OK'
  WHEN health_state = 'starting' THEN 'STARTING' ELSE 'UNHEALTHY' END`

const healthDesc = "OK = last homepage poll answered 200 with article links on it, and new article links are being found. STARTING = the page loads with article links but no new article has appeared since the run began: not proven yet, not counted as healthy. UNHEALTHY = reason is the first failed check; challenged (…), backing off … = the site answered with a bot wall or rate limit and we are cooling off. STOPPED = no report for 90 s."

// workers is the at-a-glance board: one row per running worker with the
// numbers that matter (requests sent, new articles found, how fast).
func workers() dashboard {
	b := newDashboard("Crawler · Workers",
		"Newest run only: every site worker, requests sent, new articles discovered and discovery delay. Definitions: METRICS.md.", "6h", nil)
	b.Refresh = 30
	l := &layout{}

	b.add(l.next(gridCols/6, 7), metric("Healthy workers",
		"Workers whose last homepage poll answered 200 with article links on it, and that found a new article link recently (see the Workers table for reasons).",
		`WITH `+latestHealth+`
SELECT sum(CASE WHEN healthy AND ts > `+nowMicros+` - 90000000 THEN 1 ELSE 0 END) AS y_axis_1 FROM h`))
	b.add(l.next(gridCols/6, 7), metric("Workers running",
		"Sites whose worker reported in the last 90 seconds.",
		`SELECT count(DISTINCT site) AS y_axis_1 FROM "crawler_site_stats"
WHERE `+latestRun+` AND _timestamp > `+nowMicros+` - 90000000`))
	b.add(l.next(gridCols/6, 7), metric("New articles discovered",
		"Articles published after the run started (class=new), deduplicated by URL.",
		`SELECT count(DISTINCT url) AS y_axis_1 FROM "crawler_articles" WHERE class = 'new' AND `+latestRun))
	b.add(l.next(gridCols/6, 7), metric("Startup articles (not new)",
		"Already on the homepage when the run began. Reported so every site shows data from the first minutes; never counted as discovered.",
		`SELECT count(DISTINCT url) AS y_axis_1 FROM "crawler_articles" WHERE class = 'startup' AND `+latestRun))
	b.add(l.next(gridCols/6, 7), metric("Requests sent",
		"Every request, redirect hops included.",
		`SELECT count(*) AS y_axis_1 FROM "crawler_requests" WHERE `+latestRun))
	b.add(l.next(gridCols/6, 7), metric("Discovery delay p50 (min)",
		"Median minutes from publication to discovery, new articles. Lower is better: speed is the goal.",
		`SELECT round(approx_percentile_cont(delay_s, 0.5) / 60.0, 1) AS y_axis_1 FROM "crawler_articles" WHERE class = 'new' AND `+latestRun))
	l.row()

	b.add(l.next(gridCols, 20), table("Workers",
		"health: OK = last homepage poll answered 200 with article links on it and new article links are being found; STARTING = loads with article links, no new article yet (not proven, not counted healthy); UNHEALTHY = the first check that failed is in reason (challenged … backing off = bot wall / rate limit, cooling off); STOPPED = no report for 90 s. budget % = use of the allowed rate over the last 2 min. startup = already on the homepage when the run began: reported, never counted as new.",
		`WITH st AS (
  SELECT site, max(_timestamp) AS last_ts, max(phase) AS phase, max(rpm_limit) AS rpm, max(budget_used_total) AS req,
    avg(CASE WHEN _timestamp > `+nowMicros+` - 120000000 THEN budget_util_pct END) AS util
  FROM "crawler_site_stats" WHERE `+latestRun+` GROUP BY site),
ar AS (
  SELECT site, count(DISTINCT CASE WHEN class = 'new' THEN url END) AS new_articles,
    count(DISTINCT CASE WHEN class = 'startup' THEN url END) AS startup_articles,
    approx_percentile_cont(CASE WHEN class = 'new' THEN delay_s END, 0.5) AS p50
  FROM "crawler_articles" WHERE `+latestRun+` GROUP BY site),
`+latestHealth+`
SELECT st.site AS x_axis_1,
  CASE WHEN st.last_ts <= `+nowMicros+` - 90000000 THEN 'STOPPED'
       WHEN h.healthy THEN 'OK' WHEN h.health_state = 'starting' THEN 'STARTING' ELSE 'UNHEALTHY' END AS x_axis_2,
  coalesce(h.health_reason, '') AS x_axis_3,
  st.phase AS x_axis_4,
  st.rpm AS y_axis_1, st.req AS y_axis_2, round(st.util) AS y_axis_3,
  coalesce(ar.new_articles, 0) AS y_axis_4, round(ar.p50 / 60.0, 1) AS y_axis_5,
  coalesce(ar.startup_articles, 0) AS y_axis_6
FROM st LEFT JOIN ar ON st.site = ar.site LEFT JOIN h ON st.site = h.site
ORDER BY x_axis_2 DESC, y_axis_4 DESC`,
		[]string{"site", "health", "reason", "phase"},
		[]string{"rpm limit", "requests sent", "budget %", "new articles", "delay p50 min", "startup (not new)"}))
	l.row()

	b.add(l.next(gridCols/2, 12), timeseries("bar", "Articles reported, by class",
		"10-minute buckets. new = published during the run (counts). startup = on the homepage when the run began (does not count). resurfaced / unknown / future: see METRICS.md.",
		`SELECT histogram(_timestamp, '10 minute') AS x_axis_1, class AS breakdown_1, count(DISTINCT url) AS y_axis_1
FROM "crawler_articles" WHERE `+latestRun+` GROUP BY x_axis_1, breakdown_1 ORDER BY x_axis_1`,
		"class", "articles"))
	b.add(l.next(gridCols/2, 12), timeseries("line", "Requests sent per minute",
		"All sites together, redirect hops included. Drops at the end of the 10-minute setup phase.",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1, count(*) AS y_axis_1
FROM "crawler_requests" WHERE `+latestRun+` GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "requests/min"))
	return b
}
