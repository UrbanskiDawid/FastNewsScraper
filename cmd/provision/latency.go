package main

// "Where the latency goes": the panels that split each new article's report
// latency into its parts (LATENCY.md). The parts and the advice come from
// internal/measure, so the dashboards and cmd/latencyreport say the same.

import (
	"fmt"
	"strings"

	"exa-crawler/internal/measure"
)

// latencyPart is one part of the report latency as a per-row SQL
// expression in seconds (0 when the part does not apply to the row).
type latencyPart struct{ name, expr string }

// latencyParts mirrors measure.Parts: the parts add up to report_delay_s.
var latencyParts = []latencyPart{
	{measure.PartSiteLag, `coalesce(site_lag_s, 0)`},
	{measure.PartPollGap, `coalesce(poll_gap_s, 0)`},
	{measure.PartDiscovery, `CASE WHEN poll_gap_s IS NULL THEN delay_s ELSE 0 END`},
	{measure.PartQueue, `queue_s`},
	{measure.PartBudgetWait, `budget_wait_s`},
	{measure.PartFetch, `fetch_s`},
	{measure.PartProcess, `process_s`},
}

// splitNew selects the new articles whose latency can be split: those
// reported since the stage fields exist (older rows have no queue_s).
const splitNew = `class = 'new' AND queue_s IS NOT NULL`

// partLabels are the part names, for chart legends and table headers.
func partLabels(suffix string) []string {
	out := make([]string, len(latencyParts))
	for i, p := range latencyParts {
		out[i] = p.name + suffix
	}
	return out
}

// biggestCase is a CASE naming the largest of exprs (in latencyParts
// order; the first wins a tie), like measure.Bottleneck.
func biggestCase(exprs []string) string {
	var b strings.Builder
	b.WriteString("CASE")
	for i := range len(exprs) - 1 {
		var conds []string
		for j := i + 1; j < len(exprs); j++ {
			conds = append(conds, fmt.Sprintf("%s >= %s", exprs[i], exprs[j]))
		}
		fmt.Fprintf(&b, " WHEN %s THEN '%s'", strings.Join(conds, " AND "), latencyParts[i].name)
	}
	fmt.Fprintf(&b, " ELSE '%s' END", latencyParts[len(exprs)-1].name)
	return b.String()
}

// adviceCase maps a part name (an SQL expression) to measure.Advice.
func adviceCase(name string) string {
	var b strings.Builder
	b.WriteString("CASE " + name)
	for _, p := range latencyParts {
		fmt.Fprintf(&b, " WHEN '%s' THEN '%s'", p.name, strings.ReplaceAll(measure.Advice[p.name], "'", "''"))
	}
	b.WriteString(" ELSE '' END")
	return b.String()
}

// partAverages are "avg(part) AS a<i>" columns for a GROUP BY.
func partAverages() string {
	var cols []string
	for i, p := range latencyParts {
		cols = append(cols, fmt.Sprintf("avg(%s) AS a%d", p.expr, i))
	}
	return strings.Join(cols, ", ")
}

// avgNames are the a<i> columns partAverages makes.
func avgNames() []string {
	out := make([]string, len(latencyParts))
	for i := range latencyParts {
		out[i] = fmt.Sprintf("a%d", i)
	}
	return out
}

const latencySplitDesc = "Every new article's report latency (published → reported) split into parts that add up to it exactly: " +
	"site lag (the site listed the article late on the source that found it) + poll gap (time since that source's previous answer: the most our polling added) " +
	"or, when the source was found late (first read), discovery (unsplit); then ours after the URL is found: queue (waiting for a turn) + budget wait (rate limit) + fetch (on the wire, redirects) + processing (parse, main text, classify, publish time). " +
	"Averages, because averages add up and medians do not. Only articles reported since these fields exist. Each part explained: LATENCY.md."

// latencySplitPerSiteTable: per site, the share of the latency each part
// takes, the biggest part and what would lower it.
func latencySplitPerSiteTable() panel {
	a := avgNames()
	ys := []string{"new", "p50 min", "p90 min", "avg min"}
	var shares []string
	for i := range latencyParts {
		shares = append(shares, fmt.Sprintf("round(100.0 * %s / nullif(tot, 0), 0) AS y_axis_%d", a[i], i+5))
	}
	ys = append(ys, partLabels(" %")...)
	sql := `WITH s AS (SELECT site, count(DISTINCT url) AS n,
  approx_percentile_cont(report_delay_s, 0.5) AS p50, approx_percentile_cont(report_delay_s, 0.9) AS p90,
  avg(report_delay_s) AS tot, ` + partAverages() + `
  FROM "crawler_articles" WHERE ` + splitNew + ` GROUP BY site),
b AS (SELECT s.*, ` + biggestCase(a) + ` AS biggest FROM s)
SELECT site AS x_axis_1, biggest AS x_axis_2, ` + adviceCase("biggest") + ` AS x_axis_3,
  n AS y_axis_1, round(p50 / 60.0, 1) AS y_axis_2, round(p90 / 60.0, 1) AS y_axis_3, round(tot / 60.0, 1) AS y_axis_4,
  ` + strings.Join(shares, ",\n  ") + `
FROM b ORDER BY y_axis_4 DESC`
	return decimals(1, table("Where the latency goes, per site",
		latencySplitDesc+" % = the part's share of the site's average latency. biggest part = where to work first; next step = what lowers it.",
		sql, []string{"site", "biggest part", "next step"}, ys))
}

// latencySplitPerSiteChart: one horizontal bar per site, segments = the
// average minutes of each part, worst site on top.
func latencySplitPerSiteChart() panel {
	var cols []string
	for i, p := range latencyParts {
		cols = append(cols, fmt.Sprintf("round(avg(%s) / 60.0, 2) AS y_axis_%d", p.expr, i+1))
	}
	return stackedBar("Where the latency goes, per site (avg min)",
		latencySplitDesc+" One bar per site, worst on top; hover a bar for the minutes of each part, click the legend to hide a part.", "min",
		`SELECT site AS x_axis_1, `+strings.Join(cols, ", ")+`
FROM "crawler_articles" WHERE `+splitNew+` GROUP BY x_axis_1 ORDER BY avg(report_delay_s) DESC`,
		false, partLabels("")...)
}

// latencySplitOverTime: one site's parts over time (stacked, 15 min).
func latencySplitOverTime(site string) panel {
	var cols []string
	for i, p := range latencyParts {
		cols = append(cols, fmt.Sprintf("round(avg(%s) / 60.0, 2) AS y_axis_%d", p.expr, i+1))
	}
	return stackedBar("Where the latency goes, over time (avg min)",
		latencySplitDesc+" 15-minute buckets by report time: a growing segment shows which part got worse.", "min",
		`SELECT histogram(_timestamp, '15 minute') AS x_axis_1, `+strings.Join(cols, ", ")+`
FROM "crawler_articles" WHERE `+site+` AND `+splitNew+` GROUP BY x_axis_1 ORDER BY x_axis_1`,
		true, partLabels("")...)
}

// latencySplitTable: one site, one row per part: p50, p90, average and its
// share of the average latency.
func latencySplitTable(site string) panel {
	var rows []string
	for i, p := range latencyParts {
		rows = append(rows, fmt.Sprintf(`SELECT '%d. %s' AS x_axis_1, round(approx_percentile_cont(%s, 0.5), 1) AS y_axis_1,
  round(approx_percentile_cont(%s, 0.9), 1) AS y_axis_2, round(avg(%s), 1) AS y_axis_3,
  round(100.0 * avg(%s) / nullif(avg(report_delay_s), 0), 0) AS y_axis_4, '%s' AS x_axis_2 FROM b`,
			i+1, p.name, p.expr, p.expr, p.expr, p.expr, strings.ReplaceAll(measure.Meaning[p.name], "'", "''")))
	}
	sql := `WITH b AS (SELECT * FROM "crawler_articles" WHERE ` + site + ` AND ` + splitNew + `)
` + strings.Join(rows, "\nUNION ALL\n") + `
ORDER BY x_axis_1`
	return decimals(1, table("Latency parts (s)",
		latencySplitDesc+" One row per part, in pipeline order: what the part is, its p50 / p90 / average seconds and its share of the average latency. What lowers each part: Where the latency goes, per site (next step) and LATENCY.md.",
		sql, []string{"part", "what it is"}, []string{"p50 s", "p90 s", "avg s", "% of latency"}))
}

// processingPerSite: our own processing stages, milliseconds. Shows
// whether parsing, main text, classification or the publish time cost
// anything next to the network and the queue.
func processingPerSite(where string) panel {
	return decimals(1, table("Our processing per stage (ms)",
		"Time our code spends on each fetched article after its body arrived, p50 (p95 for the total): parse = one HTML pass reading title, description, canonical, social tags (Open Graph, Twitter) and every date candidate; main text; classify = article or not; timestamp = choosing the publish time from the candidates; dedupe. processing = all of it (process_s). All fetched articles, not only new.",
		`SELECT site AS x_axis_1,
  round(approx_percentile_cont(parse_ms, 0.5), 1) AS y_axis_1, round(approx_percentile_cont(text_ms, 0.5), 1) AS y_axis_2,
  round(approx_percentile_cont(classify_ms, 0.5), 2) AS y_axis_3, round(approx_percentile_cont(published_ms, 0.5), 2) AS y_axis_4,
  round(approx_percentile_cont(dedupe_ms, 0.5), 2) AS y_axis_5,
  round(approx_percentile_cont(process_s, 0.5) * 1000, 1) AS y_axis_6, round(approx_percentile_cont(process_s, 0.95) * 1000, 1) AS y_axis_7,
  round(approx_percentile_cont(fetch_s, 0.5) * 1000, 0) AS y_axis_8
FROM "crawler_articles" WHERE `+where+`parse_ms IS NOT NULL GROUP BY x_axis_1 ORDER BY y_axis_7 DESC`,
		[]string{"site"},
		[]string{"parse (tags + dates) p50", "main text p50", "classify p50", "timestamp p50", "dedupe p50", "processing p50", "processing p95", "fetch (network) p50"}))
}

// latestNewArticles: one site's newest new articles with every part of
// their latency, the biggest part named.
func latestNewArticles(site string) panel {
	exprs := make([]string, len(latencyParts))
	for i, p := range latencyParts {
		exprs[i] = p.expr
	}
	return decimals(1, table("Latest new articles",
		"Newest report first, every part of each article's latency. total = published → reported = site lag + poll gap (or discovery unsplit, when the finding source was found late) + queue + budget wait + fetch + processing. "+
			"site lag: the site listed it late on the source that found it. poll gap: time since that source's previous answer, the most our polling added. queue: waiting for a turn after the URL was found. budget wait: the rate limit held the fetch. fetch: on the wire, redirects (hops) included. "+
			"processing (ms) = parse (title, description, canonical, social tags and date candidates, one HTML pass) + main text + classify (article or not) + timestamp (choosing the publish time) + dedupe. published via = where the publish time came from (jsonld, meta, feed, text, url…: its precision). Each part: LATENCY.md.",
		`SELECT reported_at AS x_axis_1, title AS x_axis_2, url AS x_axis_3, published_at AS x_axis_4, published_source AS x_axis_5, source_kind AS x_axis_6,
  CASE WHEN queue_s IS NULL THEN '' ELSE `+biggestCase(exprs)+` END AS x_axis_7,
  round(report_delay_s / 60.0, 1) AS y_axis_1, round(site_lag_s / 60.0, 1) AS y_axis_2, round(poll_gap_s / 60.0, 1) AS y_axis_3,
  round(CASE WHEN poll_gap_s IS NULL THEN delay_s END / 60.0, 1) AS y_axis_4,
  round(queue_s, 1) AS y_axis_5, round(budget_wait_s, 1) AS y_axis_6, round(fetch_s, 2) AS y_axis_7, hops AS y_axis_8,
  round(process_s * 1000, 1) AS y_axis_9, round(parse_ms, 1) AS y_axis_10, round(text_ms, 1) AS y_axis_11,
  round(classify_ms, 2) AS y_axis_12, round(published_ms, 2) AS y_axis_13, round(dedupe_ms, 2) AS y_axis_14
FROM "crawler_articles" WHERE `+site+` AND class = 'new' ORDER BY _timestamp DESC LIMIT 100`,
		[]string{"reported", "title", "url", "published", "published via", "found via", "biggest part"},
		[]string{"total min", "site lag min", "poll gap min", "discovery (unsplit) min", "queue s", "budget wait s", "fetch s", "hops",
			"processing ms", "parse (tags + dates) ms", "main text ms", "classify ms", "timestamp ms", "dedupe ms"}))
}
