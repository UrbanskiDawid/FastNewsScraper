package main

// Crawler · Reference: the crawler against Google News, one row per site,
// two values. refwatch writes one crawler_ref_stats row per site every
// 5 min (METRICS.md → Reference comparison); the table shows each site's
// newest row.
func reference() dashboard {
	b := newDashboard("Crawler · Reference",
		"The crawler against Google News, per site. found % = of the articles Google News listed for the site, the share we reported too. "+
			"lead = median minutes between our report and Google News first listing it, positive = we were faster. "+
			"NOT the selected time range: each value covers a fixed window, the articles Google News first listed between 6 h and 30 min before a snapshot "+
			"(refwatch takes one every 5 min); the table shows the newest snapshot inside the selected range. A longer or shorter range changes nothing; "+
			"a range ending in the past shows the state at that end. Sites with fewer than 10 Google News articles in the window are left out; "+
			"lead is blank below 10 matched articles. Definitions: METRICS.md → Reference comparison.",
		"1h", nil)
	l := &layout{}
	b.add(l.next(gridCols, 20), decimals(1, table("Crawler vs Google News · last 6 h before the newest snapshot (time range does not change it)",
		"found %: of the articles Google News listed, the share we reported too (low = we miss what it has, or it covers parts of the site we do not crawl). "+
			"lead min: median of (Google News first listed it − we reported it) on those articles; positive = we were faster. "+
			"Google News articles and matched = the counts behind both. "+
			"Independent of the selected time range: every row is the newest snapshot per site inside it (refwatch, every 5 min), "+
			"and each snapshot covers the articles Google News first listed 6 h to 30 min before it. "+
			"Templated pages (match stats, TV guide) are left out; ref/missed.jsonl lists the articles not matched.",
		`WITH lt AS (SELECT site, max(_timestamp) AS ts FROM "crawler_ref_stats" GROUP BY site)
SELECT s.site AS x_axis_1, s.found_pct AS y_axis_1,
  CASE WHEN s.lead_n >= 10 THEN s.lead_p50_min END AS y_axis_2,
  s.items AS y_axis_3, s.found AS y_axis_4
FROM "crawler_ref_stats" s JOIN lt ON s.site = lt.site AND s._timestamp = lt.ts
ORDER BY y_axis_1`,
		[]string{"site"},
		[]string{"found %", "lead min (+ = we faster)", "Google News articles", "matched"})))
	return b
}
