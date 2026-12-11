package main

// Crawler · Reference: the crawler against outside references (GDELT,
// Google News), one site at a time. Every row of crawler_ref_compare is one
// article judged for one reference once it is 3 h old (refwatch, METRICS.md
// "Reference comparison"): side = both / ours_only / ref_only.

// refSides counts the comparison for the rows in scope: our new articles,
// the reference's articles, shared, only ours, only the reference's.
const (
	refOurs    = `sum(CASE WHEN our_class = 'new' THEN 1 ELSE 0 END)`
	refTotal   = `sum(CASE WHEN side IN ('both', 'ref_only') THEN 1 ELSE 0 END)`
	refBoth    = `sum(CASE WHEN side = 'both' THEN 1 ELSE 0 END)`
	refOnlyUs  = `sum(CASE WHEN side = 'ours_only' THEN 1 ELSE 0 END)`
	refOnlyRef = `sum(CASE WHEN side = 'ref_only' THEN 1 ELSE 0 END)`
	refFound   = `round(100.0 * ` + refBoth + ` / CASE WHEN ` + refTotal + ` = 0 THEN NULL ELSE ` + refTotal + ` END, 1)`
	refFirst   = `round(100.0 * sum(CASE WHEN outcome = 'we_first' THEN 1 ELSE 0 END) / CASE WHEN sum(CASE WHEN outcome IN ('we_first', 'tie', 'ref_first') THEN 1 ELSE 0 END) = 0 THEN NULL ELSE sum(CASE WHEN outcome IN ('we_first', 'tie', 'ref_first') THEN 1 ELSE 0 END) END, 1)`
	refLead    = `round(approx_percentile_cont(lead_s, 0.5) / 60.0, 1)`
)

const refIntro = "Rows are written 3 h after either side first had the article (the settle window), so the newest 3 h are always empty. "

func reference() dashboard {
	// The pickers must not read crawler_ref_compare: it gets its first rows
	// only after the 3 h settle window (and a query on a stream that does
	// not exist yet gives an empty list). Sites come from the crawler's
	// stats, which every site writes every 30 s; the references are fixed.
	site := variable{
		Type: "query_values", Name: "site", Label: "Site",
		QueryData: &queryData{StreamType: "logs", Stream: "crawler_site_stats", Field: "site", MaxRecordSize: 200, Filter: []any{}},
		Options:   []any{},
	}
	first := "gnews" // GDELT lists few of these sites; Google News lists them all
	ref := variable{
		Type: "custom", Name: "ref", Label: "Reference", Value: &first,
		Options: []any{
			map[string]any{"label": "gnews", "value": "gnews", "selected": true},
			map[string]any{"label": "gdelt", "value": "gdelt", "selected": false},
		},
	}
	b := newDashboard("Crawler · Reference",
		"One site against an outside reference (gdelt = GDELT DOC API, gnews = Google News search): how many articles each side has and who had them first. Pick the site and the reference at the top. "+refIntro+"Definitions: METRICS.md → Reference comparison.",
		"24h", []variable{site, ref})
	l := &layout{}
	const where = `site = '$site' AND ref = '$ref'`

	// Live: raw counts, no matching, no settle window: shows data at once,
	// for any range. The judged numbers below are the ones to trust.
	b.add(l.next(gridCols/6, 8), metric("Live: our new articles",
		"New articles we reported in the range (crawler_articles, class new). Live, not matched: compare with the next tile.",
		`SELECT count(DISTINCT url) AS y_axis_1 FROM "crawler_articles" WHERE site = '$site' AND class = 'new'`))
	b.add(l.next(gridCols/6, 8), metric("Live: reference listed",
		"Articles the reference listed for this site in the range, by when it first had them (crawler_reference). Live, not matched. Includes articles from before the run.",
		`SELECT count(*) AS y_axis_1 FROM "crawler_reference" WHERE `+where))
	b.add(l.next(2*gridCols/3, 8), timeseries("line", "Live: reference items listed per 15 min",
		"Not matched, no settle window: the reference's items for this site by when it first had them. A flat zero means the reference is not answering (see Reference polls per site).",
		`SELECT histogram(_timestamp, '15 minute') AS x_axis_1, count(*) AS y_axis_1
FROM "crawler_reference" WHERE `+where+` GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "reference listed"))
	l.row()

	// Volume: the minimum the comparison must show.
	tiles := []struct{ title, desc, expr string }{
		{"Our new articles", "New articles we reported (class new) in the range, judged against this reference.", refOurs},
		{"Reference articles", "Articles the reference listed for this site, published during the run.", refTotal},
		{"Both", "Articles both we and the reference have.", refBoth},
		{"Only ours", "New articles we reported that the reference never listed within 3 h.", refOnlyUs},
		{"Only reference (missed)", "Articles the reference listed that we did not report within 3 h: what we missed. See the table below.", refOnlyRef},
	}
	for _, t := range tiles {
		b.add(l.next(gridCols/8, 7), metric(t.title, t.desc, `SELECT `+t.expr+` AS y_axis_1 FROM "crawler_ref_compare" WHERE `+where))
	}
	b.add(l.next(gridCols/8, 7), decimals(1, metric("% of reference we found",
		"both ÷ reference articles × 100: our coverage, measured against an outside list. Read it with the reference count beside it: a reference that lists few of the site's articles proves little.",
		`SELECT `+refFound+` AS y_axis_1 FROM "crawler_ref_compare" WHERE `+where)))
	b.add(l.next(gridCols/8, 7), decimals(1, metric("We were first %",
		"Of the shared articles with a known reference time, the share we reported before the reference had them by more than its resolution (GDELT 15 min, Google News one poll interval). Ties are counted in the denominator.",
		`SELECT `+refFirst+` AS y_axis_1 FROM "crawler_ref_compare" WHERE `+where+` AND side = 'both'`)))
	b.add(l.next(gridCols/8, 7), decimals(1, metric("Lead p50 (min)",
		"Median of reference seen − our report time on shared articles. Positive = we delivered it that many minutes before the reference had it.",
		`SELECT `+refLead+` AS y_axis_1 FROM "crawler_ref_compare" WHERE `+where+` AND side = 'both'`)))
	l.row()

	// Speed on the same articles, from the same publish time.
	b.add(l.next(gridCols/4, 8), decimals(1, metric("Our latency p50 (min), shared articles",
		"Median publish → our report, on articles both sides have (the publish time is ours when we have the article).",
		`SELECT round(approx_percentile_cont(our_latency_s, 0.5) / 60.0, 1) AS y_axis_1 FROM "crawler_ref_compare" WHERE `+where+` AND side = 'both' AND ref_latency_s IS NOT NULL`)))
	b.add(l.next(gridCols/4, 8), decimals(1, metric("Reference latency p50 (min), shared articles",
		"Median publish → the reference had it, on the same articles. GDELT's time is its 15-minute batch.",
		`SELECT round(approx_percentile_cont(ref_latency_s, 0.5) / 60.0, 1) AS y_axis_1 FROM "crawler_ref_compare" WHERE `+where+` AND side = 'both' AND our_latency_s IS NOT NULL`)))
	b.add(l.next(gridCols/2, 8), decimals(1, timeseries("line", "Latency on shared articles (min)",
		"p50 per hour of publish → report (ours) and publish → seen (reference), on articles both sides have.",
		`SELECT histogram(_timestamp, '1 hour') AS x_axis_1,
  round(approx_percentile_cont(our_latency_s, 0.5) / 60.0, 1) AS y_axis_1,
  round(approx_percentile_cont(ref_latency_s, 0.5) / 60.0, 1) AS y_axis_2
FROM "crawler_ref_compare" WHERE `+where+` AND side = 'both' AND our_latency_s IS NOT NULL AND ref_latency_s IS NOT NULL
GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "ours p50", "reference p50")))
	l.row()

	b.add(l.next(2*gridCols/3, 12), timeseries("line", "Articles per hour: ours vs reference",
		"By first sighting. ours = our new articles; reference = articles the reference listed; both = shared. Ours above the reference = we report more than it lists.",
		`SELECT histogram(_timestamp, '1 hour') AS x_axis_1, `+refOurs+` AS y_axis_1, `+refTotal+` AS y_axis_2, `+refBoth+` AS y_axis_3
FROM "crawler_ref_compare" WHERE `+where+` GROUP BY x_axis_1 ORDER BY x_axis_1`,
		"", "ours", "reference", "both"))
	b.add(l.next(gridCols/3, 12), sqlPanel("bar", "Who was first (shared articles)",
		"Lead = reference seen − our report. Within ± the reference's resolution (GDELT 15 min, Google News one poll) is a tie. unknown = the reference listed it on its first poll, so when it got it is not known.",
		`SELECT CASE WHEN lead_s IS NULL THEN '5 unknown'
  WHEN lead_s < -ref_resolution_s THEN '1 reference first'
  WHEN lead_s <= ref_resolution_s THEN '2 tie'
  WHEN lead_s <= 3600 THEN '3 we first, < 1 h'
  ELSE '4 we first, > 1 h' END AS x_axis_1, count(*) AS y_axis_1
FROM "crawler_ref_compare" WHERE `+where+` AND side = 'both' GROUP BY x_axis_1 ORDER BY x_axis_1`,
		[]string{"outcome"}, "", []string{"articles"}))
	l.row()

	b.add(l.next(gridCols/2, 16), table("Missed: only the reference has it",
		"Articles the reference listed that we did not report within 3 h, newest first. For Google News the link is a Google redirect. Check a few: a real miss, or a page that is not an article?",
		`SELECT ref_seen_at AS x_axis_1, title AS x_axis_2, ref_url AS x_axis_3
FROM "crawler_ref_compare" WHERE `+where+` AND side = 'ref_only' ORDER BY x_axis_1 DESC LIMIT 200`,
		[]string{"reference seen", "title", "reference URL"}, nil))
	b.add(l.next(gridCols/2, 16), table("Only ours: the reference does not have it",
		"New articles we reported that the reference never listed within 3 h, newest first.",
		`SELECT our_reported_at AS x_axis_1, title AS x_axis_2, our_url AS x_axis_3
FROM "crawler_ref_compare" WHERE `+where+` AND side = 'ours_only' ORDER BY x_axis_1 DESC LIMIT 200`,
		[]string{"reported", "title", "our URL"}, nil))
	l.row()

	b.add(l.next(gridCols, 16), decimals(1, table("Shared articles",
		"Articles both sides have, newest first. lead = reference seen − our report, in minutes (positive = we were first). match = how they were matched (url, or title for Google News). our class: an older article of ours (resurfaced, startup) still counts as found.",
		`SELECT published_at AS x_axis_1, title AS x_axis_2, our_class AS x_axis_3, outcome AS x_axis_4, match_by AS x_axis_5,
  our_reported_at AS x_axis_6, ref_seen_at AS x_axis_7, round(lead_s / 60.0, 1) AS y_axis_1, our_url AS x_axis_8
FROM "crawler_ref_compare" WHERE `+where+` AND side = 'both' ORDER BY our_reported_at DESC LIMIT 300`,
		[]string{"published", "title", "our class", "outcome", "match", "we reported", "reference seen", "our URL"},
		[]string{"lead min"})))
	l.row()

	// All sites, to choose which one to look at (the site picker does not apply).
	b.add(l.next(2*gridCols/3, 16), decimals(1, table("All sites vs reference",
		"One row per site, for the reference picked at the top (the site picker does not apply). Lowest % found first.",
		`SELECT site AS x_axis_1, `+refOurs+` AS y_axis_1, `+refTotal+` AS y_axis_2, `+refBoth+` AS y_axis_3,
  `+refOnlyUs+` AS y_axis_4, `+refOnlyRef+` AS y_axis_5, `+refFound+` AS y_axis_6, `+refFirst+` AS y_axis_7,
  round(approx_percentile_cont(CASE WHEN side = 'both' THEN lead_s END, 0.5) / 60.0, 1) AS y_axis_8
FROM "crawler_ref_compare" WHERE ref = '$ref' GROUP BY x_axis_1 ORDER BY y_axis_6 ASC`,
		[]string{"site"},
		[]string{"our new", "reference", "both", "only ours", "only reference", "% of ref found", "we first %", "lead p50 min"})))
	b.add(l.next(gridCols/3, 16), decimals(1, table("Reference polls per site",
		"How well the reference itself is working: polls, failed polls and answers that hit its cap (Google News: 100 items, GDELT: 250); capped answers can leave articles out, so its count is a lower bound there.",
		`SELECT site AS x_axis_1, count(*) AS y_axis_1,
  sum(CASE WHEN error IS NOT NULL AND error <> '' THEN 1 ELSE 0 END) AS y_axis_2,
  round(100.0 * sum(CASE WHEN capped THEN 1 ELSE 0 END) / count(*), 1) AS y_axis_3,
  sum(fresh) AS y_axis_4
FROM "crawler_ref_polls" WHERE ref = '$ref' GROUP BY x_axis_1 ORDER BY y_axis_3 DESC`,
		[]string{"site"},
		[]string{"polls", "failed", "capped %", "items listed"})))
	return b
}
