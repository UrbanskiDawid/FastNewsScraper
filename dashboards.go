package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// The dashboards "Crawler" (all sites) and "Crawler · Site" (one), defined
// here and upserted by title in OpenObserve when the crawler starts (OO_URL,
// OO_USER, OO_PASSWORD), so they survive redeploys. Edits made in the UI are
// overwritten: copy them here.

// parts are the latency parts (Latency), in pipeline order.
var parts = []struct{ name, col string }{
	{"site lag", "site_lag_s"}, {"poll gap", "poll_gap_s"}, {"queue", "queue_s"},
	{"budget wait", "budget_wait_s"}, {"fetch", "fetch_s"}, {"processing", "process_s"},
}

func crawlerBoard() board {
	var avgs, cols, mins, names []string
	biggest := "CASE"
	for i, p := range parts {
		avgs = append(avgs, fmt.Sprintf("avg(%s) AS a%d", p.col, i))
		cols = append(cols, fmt.Sprintf("round(a%d, 1) AS y_axis_%d", i, i+5))
		mins = append(mins, fmt.Sprintf("round(avg(%s) / 60.0, 2) AS y_axis_%d", p.col, i+1))
		names = append(names, p.name)
		var conds []string
		for j := range parts {
			if j != i {
				conds = append(conds, fmt.Sprintf("a%d >= a%d", i, j))
			}
		}
		biggest += fmt.Sprintf(" WHEN %s THEN '%s'", strings.Join(conds, " AND "), p.name)
	}
	biggest += " END"
	partLabels := make([]string, len(names))
	for i, n := range names {
		partLabels[i] = n + " s"
	}
	split := "Each new article's time from its publish time to our report, split into parts that add up to it: " +
		"site lag (until it appeared on the feed or page we found it on; at least) + poll gap (our previous check of that page until the check that found it; at most) + " +
		"queue (found until its download started) + budget wait (the site's request limit) + fetch (download, redirects included) + processing (parsing). " +
		"The biggest part says where to work: site lag → a faster source; poll gap → more polls of the best source; queue or budget wait → more budget."

	b := board{Version: 8, Title: "Crawler", Refresh: 60,
		Description: "New articles found by the crawler: where their latency goes, how they compare with Google News, and the budget. Fields: README.md.",
		Duration:    map[string]string{"type": "relative", "relativeTimePeriod": "6h"},
		Variables:   map[string]any{"list": []any{}, "showDynamicFilters": false}}
	b.add(0, 0, 192, 18, sqlPanel("table", "Latency per site", split+" Averages per part (they add up to the average total); p50/p90 of the total. "+
		"dated % = share of fetched articles with a publish time: the share the latency covers.",
		`WITH l AS (SELECT site, count(*) AS n, approx_percentile_cont(report_delay_s, 0.5) AS p50,
  approx_percentile_cont(report_delay_s, 0.9) AS p90, avg(report_delay_s) AS tot, `+strings.Join(avgs, ", ")+`
  FROM "crawler_articles" WHERE class = 'new' GROUP BY site),
c AS (SELECT site, 100.0 * sum(CASE WHEN class IN ('new', 'old') THEN 1 ELSE 0 END) / count(*) AS dated
  FROM "crawler_articles" WHERE class <> 'failed' GROUP BY site)
SELECT l.site AS x_axis_1, `+biggest+` AS x_axis_2, n AS y_axis_1, round(p50 / 60.0, 1) AS y_axis_2,
  round(p90 / 60.0, 1) AS y_axis_3, round(tot / 60.0, 1) AS y_axis_4, `+strings.Join(cols, ", ")+`, round(dated, 0) AS y_axis_11
FROM l JOIN c ON l.site = c.site ORDER BY y_axis_4 DESC`,
		[]string{"site", "biggest part"}, append([]string{"new", "p50 min", "p90 min", "avg min"}, append(partLabels, "dated %")...)))
	bar := sqlPanel("custom_chart", "Where the latency goes (avg min)", split+" One bar per site, slowest on top.",
		`SELECT site AS x_axis_1, `+strings.Join(mins, ", ")+`
FROM "crawler_articles" WHERE class = 'new' GROUP BY x_axis_1 ORDER BY avg(report_delay_s) DESC`, []string{"site"}, names)
	labels, _ := json.Marshal(names)
	bar.CustomChart = fmt.Sprintf(stackedBarJS, labels)
	b.add(0, 18, 96, 18, bar)
	b.add(96, 18, 96, 18, sqlPanel("table", "Against Google News (newest snapshot)", refDesc,
		`WITH lt AS (SELECT site, max(_timestamp) AS ts FROM "crawler_ref" GROUP BY site)
SELECT s.site AS x_axis_1, `+fmt.Sprintf("CASE WHEN s.items >= %d THEN 'ready' ELSE 'collecting: needs %d articles' END", refMinItems, refMinItems)+` AS x_axis_2,
  `+refCols("s.", "")+`, s.items AS y_axis_3, s.found AS y_axis_4, s.pending AS y_axis_5
FROM "crawler_ref" s JOIN lt ON s.site = lt.site AND s._timestamp = lt.ts ORDER BY x_axis_2 DESC, y_axis_1, y_axis_3 + y_axis_5 DESC`,
		[]string{"site", "status"}, []string{"found %", "lead min", "Google News articles", "matched", "pending"}).decimals(0))
	b.add(0, 36, 192, 14, sqlPanel("table", "Budget per site",
		"Steady state only. max/min = the most requests in one minute: never above rpm. util % = requests ÷ (rpm × minutes with requests): the budget is a limit to use, not to save. "+
			"article % = share spent on article fetches; the rest polls sources and discovers them. ok % = answers 200.",
		`WITH m AS (SELECT site, histogram(_timestamp, '1 minute') AS mi, count(*) AS n, max(rpm) AS rpm
  FROM "crawler_requests" WHERE phase = 'steady' GROUP BY site, mi),
k AS (SELECT site, 100.0 * sum(CASE WHEN kind = 'article' THEN 1 ELSE 0 END) / count(*) AS art,
  100.0 * sum(CASE WHEN status = 200 THEN 1 ELSE 0 END) / count(*) AS ok
  FROM "crawler_requests" WHERE phase = 'steady' GROUP BY site)
SELECT m.site AS x_axis_1, max(m.rpm) AS y_axis_1, sum(m.n) AS y_axis_2, max(m.n) AS y_axis_3,
  round(100.0 * sum(m.n) / (max(m.rpm) * count(*)), 0) AS y_axis_4, round(max(k.art), 0) AS y_axis_5, round(max(k.ok), 0) AS y_axis_6
FROM m JOIN k ON m.site = k.site GROUP BY m.site ORDER BY m.site`,
		[]string{"site"}, []string{"rpm", "requests", "max/min", "util %", "article %", "ok %"}).decimals(0))
	return b
}

// siteBoard is one site in detail; the site is picked at the top.
func siteBoard() board {
	const site = `site = '$site'`
	b := board{Version: 8, Title: "Crawler · Site", Refresh: 60,
		Description: "One site in detail: pick it at the top. Fields: README.md.",
		Duration:    map[string]string{"type": "relative", "relativeTimePeriod": "6h"},
		Variables: map[string]any{"showDynamicFilters": false, "list": []any{map[string]any{
			"type": "query_values", "name": "site", "label": "Site", "value": nil, "options": []any{}, "multiSelect": false,
			"query_data": map[string]any{"stream_type": "logs", "stream": "crawler_requests", "field": "site", "max_record_size": 200, "filter": []any{}}}}}}
	var mins, names []string
	for i, p := range parts {
		mins = append(mins, fmt.Sprintf("round(avg(%s) / 60.0, 2) AS y_axis_%d", p.col, i+1))
		names = append(names, p.name)
	}
	b.add(0, 0, 96, 14, sqlPanel("line", "Report latency (min)", "Publish → report, new articles, per 10 min.",
		`SELECT histogram(_timestamp, '10 minute') AS x_axis_1, round(approx_percentile_cont(report_delay_s, 0.5) / 60.0, 1) AS y_axis_1,
  round(approx_percentile_cont(report_delay_s, 0.9) / 60.0, 1) AS y_axis_2
FROM "crawler_articles" WHERE `+site+` AND class = 'new' GROUP BY x_axis_1 ORDER BY x_axis_1`, []string{"time"}, []string{"p50", "p90"}))
	b.add(96, 0, 96, 14, sqlPanel("area-stacked", "Where the latency goes (avg min)", "The parts of the report latency (README.md), averaged per 10 min.",
		`SELECT histogram(_timestamp, '10 minute') AS x_axis_1, `+strings.Join(mins, ", ")+`
FROM "crawler_articles" WHERE `+site+` AND class = 'new' GROUP BY x_axis_1 ORDER BY x_axis_1`, []string{"time"}, names))
	b.add(0, 14, 192, 12, sqlPanel("table", "Sources that found the new articles",
		"Each new article counts for the source that listed it first. site lag high: the source itself is slow; poll gap high: poll it more often.",
		`SELECT source_kind AS x_axis_1, source AS x_axis_2, count(*) AS y_axis_1, round(approx_percentile_cont(report_delay_s, 0.5) / 60.0, 1) AS y_axis_2,
  round(avg(site_lag_s) / 60.0, 1) AS y_axis_3, round(avg(poll_gap_s) / 60.0, 1) AS y_axis_4
FROM "crawler_articles" WHERE `+site+` AND class = 'new' GROUP BY x_axis_1, x_axis_2 ORDER BY y_axis_1 DESC`,
		[]string{"kind", "source"}, []string{"new", "p50 min", "avg site lag min", "avg poll gap min"}))
	b.add(0, 26, 192, 10, sqlPanel("line", "Article queue: are we starving?",
		"New articles found but not fetched yet, and how long the oldest has waited (minutes), each minute. "+
			"Both rising = article fetches cannot keep up with discovery: the queue part of the latency follows. Fix: more budget, or fewer polls.",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1, max(queue) AS y_axis_1, round(max(oldest_s) / 60.0, 1) AS y_axis_2
FROM "crawler_sites" WHERE `+site+` GROUP BY x_axis_1 ORDER BY x_axis_1`, []string{"time"}, []string{"queued articles", "oldest wait min"}))
	b.add(0, 36, 96, 12, sqlPanel("line", "Requests per minute vs limit", "All requests, redirect hops included; limit = 60 in setup, else rpm.",
		`SELECT histogram(_timestamp, '1 minute') AS x_axis_1, count(*) AS y_axis_1, max(CASE WHEN phase = 'setup' THEN 60 ELSE rpm END) AS y_axis_2
FROM "crawler_requests" WHERE `+site+` GROUP BY x_axis_1 ORDER BY x_axis_1`, []string{"time"}, []string{"requests", "limit"}))
	b.add(96, 36, 96, 12, sqlPanel("bar", "Requests by kind", "Where the budget goes: polls (home, feed, sitemap), discovery, articles, redirect hops.",
		`SELECT histogram(_timestamp, '5 minute') AS x_axis_1, CASE WHEN hop > 0 THEN 'redirect' ELSE kind END AS breakdown_1, count(*) AS y_axis_1
FROM "crawler_requests" WHERE `+site+` GROUP BY x_axis_1, breakdown_1 ORDER BY x_axis_1`, []string{"time", "kind"}, []string{"requests"}))
	b.add(0, 48, 96, 12, sqlPanel("bar", "Responses by status", "0 = network error or timeout.",
		`SELECT histogram(_timestamp, '5 minute') AS x_axis_1, cast(coalesce(status, 0) AS VARCHAR) AS breakdown_1, count(*) AS y_axis_1
FROM "crawler_requests" WHERE `+site+` GROUP BY x_axis_1, breakdown_1 ORDER BY x_axis_1`, []string{"time", "status"}, []string{"responses"}))
	b.add(96, 48, 96, 12, sqlPanel("line", "Against Google News", refDesc,
		`SELECT histogram(_timestamp, '5 minute') AS x_axis_1, `+refCols("", "max")+`
FROM "crawler_ref" WHERE `+site+` GROUP BY x_axis_1 ORDER BY x_axis_1`, []string{"time"}, []string{"found %", "lead min"}))
	b.add(0, 60, 192, 11, textPanel(latestHelp))
	b.add(0, 71, 192, 16, sqlPanel("table", "Latest articles", "The last 200 fetched, newest first. Latency parts for new articles only.",
		`SELECT reported_at AS x_axis_1, class AS x_axis_2, title AS x_axis_3, source_kind AS x_axis_4, url AS x_axis_5,
  round(report_delay_s / 60.0, 1) AS y_axis_1, round(site_lag_s / 60.0, 1) AS y_axis_2, round(poll_gap_s / 60.0, 1) AS y_axis_3,
  round(queue_s) AS y_axis_4, round(budget_wait_s) AS y_axis_5, round(fetch_s, 1) AS y_axis_6
FROM "crawler_articles" WHERE `+site+` ORDER BY _timestamp DESC LIMIT 200`,
		[]string{"reported", "class", "title", "found on", "url"}, []string{"report min", "site lag min", "poll gap min", "queue s", "budget wait s", "fetch s"}))
	return b
}

const latestHelp = `**Latest articles: the columns.** Times are UTC. The latency columns are set for **new** articles only; with processing (under a second) they add up to *report min*.

- **reported**: when we wrote the article out, fetched and parsed.
- **class**: **new** = published during the run, the only class that counts · **old** = published before the run, resurfaced · **unknown** = no publish time with a time zone, on the page or in the feed · **failed** = the fetch did not answer 200.
- **found on**: the kind of source that listed it first: **home** (homepage), **feed** (RSS/Atom) or **sitemap**.
- **report min**: published → reported, the whole latency.
- **site lag min**: published → our previous read of that source, which did not list it yet: the least the site itself took to list it. High: find a faster source.
- **poll gap min**: → our read of the source that found it: the most our polling added. High: poll that source more often.
- **queue s**: found → its download started: waiting behind polls and other articles. High: starving, see the article queue above.
- **budget wait s**: its download waited this long for the site's request limit (rpm, robots.txt Crawl-delay, or a cool-off after a 429/503 answer).
- **fetch s**: the download, redirect hops included.`

var refDesc = fmt.Sprintf("found %%: of the articles Google News listed for the site, the share we reported too (from %d articles). "+
	"lead min: median of (Google News first listed it − we reported it), + = we were faster (from %d matches). "+
	"An article counts once Google News listed it %s ago (pending until then), so the first numbers come about 35 min after the start. "+
	"Each snapshot (every 5 min) covers the articles first listed in the %s before.", refMinItems, refMinLead, refMargin, refWindow)

// refCols are found % (y_axis_1) and lead (y_axis_2) of crawler_ref rows,
// blank below their minimum counts: p is the table alias, agg an aggregate.
func refCols(p, agg string) string {
	return fmt.Sprintf("%s(CASE WHEN %sitems >= %d THEN %sfound_pct END) AS y_axis_1, %s(CASE WHEN %slead_n >= %d THEN %slead_p50_min END) AS y_axis_2",
		agg, p, refMinItems, p, agg, p, refMinLead, p)
}

// stackedBarJS draws the rows as horizontal stacked bars, first row on top.
const stackedBarJS = `
var LABELS = %s;
var rows = (Array.isArray(data[0]) ? data[0] : []).slice().reverse();
option = {
  backgroundColor: "transparent", animation: false,
  legend: { bottom: 0, textStyle: { color: "#888" } },
  grid: { left: 150, right: 20, top: 20, bottom: 50 },
  tooltip: { trigger: "axis", axisPointer: { type: "shadow" }, confine: true },
  xAxis: { type: "value", name: "min", axisLabel: { color: "#888" } },
  yAxis: { type: "category", data: rows.map(function (r) { return String(r.x_axis_1); }), axisLabel: { color: "#888" } },
  series: LABELS.map(function (name, k) {
    return { name: name, type: "bar", stack: "total", data: rows.map(function (r) { return Number(r["y_axis_" + (k + 1)] || 0); }) };
  })
};
`

// The OpenObserve dashboard document (version 8), only the fields we set.
type board struct {
	Version     int               `json:"version"`
	DashboardID string            `json:"dashboardId,omitempty"`
	Title       string            `json:"title"`
	Description string            `json:"description"`
	Duration    map[string]string `json:"defaultDatetimeDuration"`
	Refresh     int               `json:"defaultRefreshInterval"` // seconds
	Variables   map[string]any    `json:"variables"`
	Tabs        []tab             `json:"tabs"`
}

type tab struct {
	ID     string  `json:"tabId"`
	Name   string  `json:"name"`
	Panels []panel `json:"panels"`
}

type panel struct {
	ID          string         `json:"id"`
	Type        string         `json:"type"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Config      map[string]any `json:"config"`
	QueryType   string         `json:"queryType"`
	Queries     []query        `json:"queries"`
	Layout      grid           `json:"layout"`
	CustomChart string         `json:"customChartContent,omitempty"` // JavaScript: reads data[0], sets option (ECharts)
	Markdown    string         `json:"markdownContent,omitempty"`    // a text panel's content
}

type query struct {
	Query       string         `json:"query"`
	CustomQuery bool           `json:"customQuery"`
	Fields      fields         `json:"fields"`
	Config      map[string]any `json:"config"`
}

type fields struct {
	Stream     string         `json:"stream"`
	StreamType string         `json:"stream_type"`
	X          []axis         `json:"x"`
	Y          []axis         `json:"y"`
	Z          []axis         `json:"z"`
	Breakdown  []axis         `json:"breakdown"`
	Filter     map[string]any `json:"filter"`
}

type axis struct {
	Label  string  `json:"label"`
	Alias  string  `json:"alias"`
	Column string  `json:"column"`
	Color  *string `json:"color"`
}

type grid struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
	I int `json:"i"`
}

// add places p at x, y with width w and height h (the grid is 192 wide).
func (b *board) add(x, y, w, h int, p panel) {
	if len(b.Tabs) == 0 {
		b.Tabs = []tab{{ID: "default", Name: "Default", Panels: []panel{}}}
	}
	i := len(b.Tabs[0].Panels) + 1
	p.ID, p.Layout = fmt.Sprintf("panel_%d", i), grid{X: x, Y: y, W: w, H: h, I: i}
	b.Tabs[0].Panels = append(b.Tabs[0].Panels, p)
}

// textPanel is a panel of text (markdown), such as help for the panel below.
func textPanel(md string) panel {
	return panel{Type: "markdown", QueryType: "sql", Config: map[string]any{"show_legends": false, "decimals": 0}, Markdown: md,
		Queries: []query{{Config: map[string]any{"promql_legend": "", "limit": 0}, Fields: fields{StreamType: "logs",
			X: []axis{}, Y: []axis{}, Z: []axis{}, Breakdown: []axis{},
			Filter: map[string]any{"filterType": "group", "logicalOperator": "AND", "conditions": []any{}}}}}}
}

// decimals sets the digits shown after the point for every number of p.
func (p panel) decimals(n int) panel {
	p.Config["decimals"] = n
	return p
}

var fromStream = regexp.MustCompile(`FROM "([a-z_]+)"`)

// sqlPanel is a panel over custom SQL whose columns are named x_axis_N and
// y_axis_N, labelled by xs and ys; a breakdown_1 column (series of a chart)
// is labelled by the last of xs.
func sqlPanel(typ, title, desc, sql string, xs, ys []string) panel {
	f := fields{Stream: fromStream.FindStringSubmatch(sql)[1], StreamType: "logs", Z: []axis{}, Breakdown: []axis{},
		Filter: map[string]any{"filterType": "group", "logicalOperator": "AND", "conditions": []any{}}}
	if strings.Contains(sql, "AS breakdown_1") {
		f.Breakdown = []axis{{Label: xs[len(xs)-1], Alias: "breakdown_1", Column: "breakdown_1"}}
		xs = xs[:len(xs)-1]
	}
	for i, l := range xs {
		a := fmt.Sprintf("x_axis_%d", i+1)
		f.X = append(f.X, axis{Label: l, Alias: a, Column: a})
	}
	for i, l := range ys {
		a := fmt.Sprintf("y_axis_%d", i+1)
		f.Y = append(f.Y, axis{Label: l, Alias: a, Column: a})
	}
	return panel{Type: typ, Title: title, Description: desc, QueryType: "sql",
		Config:  map[string]any{"show_legends": true, "decimals": 1, "wrap_table_cells": true},
		Queries: []query{{Query: sql, CustomQuery: true, Fields: f, Config: map[string]any{"promql_legend": "", "limit": 0}}}}
}

// provision upserts the dashboard by title once OpenObserve answers; it does
// nothing without OO_URL, OO_USER and OO_PASSWORD.
func provision(ctx context.Context) {
	base, user, pass := strings.TrimSuffix(os.Getenv("OO_URL"), "/"), os.Getenv("OO_USER"), os.Getenv("OO_PASSWORD")
	if base == "" || user == "" || pass == "" {
		return
	}
	api := base + "/api/" + envOr("OO_ORG", "default") + "/dashboards"
	call := func(method, u string, body any) ([]byte, error) {
		var rd io.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rd = bytes.NewReader(raw)
		}
		req, err := http.NewRequestWithContext(ctx, method, u, rd)
		if err != nil {
			return nil, err
		}
		req.SetBasicAuth(user, pass)
		req.Header.Set("Content-Type", "application/json")
		resp, err := ooClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		if resp.StatusCode >= 300 {
			return nil, fmt.Errorf("%s %s: %s: %.300s", method, u, resp.Status, out)
		}
		return out, nil
	}
	boards := []board{crawlerBoard(), siteBoard()}
	for try := 0; len(boards) > 0; try++ { // OpenObserve may still be starting
		err := upsert(call, api, boards[0])
		if err == nil {
			slog.Info("dashboard upserted", "title", boards[0].Title)
			boards = boards[1:]
			continue
		}
		if try == 20 {
			slog.Error("dashboard not upserted", "title", boards[0].Title, "err", err)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func upsert(call func(method, u string, body any) ([]byte, error), api string, b board) error {
	raw, err := call(http.MethodGet, api, nil)
	if err != nil {
		return err
	}
	var list struct {
		Dashboards []struct {
			ID     string `json:"dashboard_id"`
			Title  string `json:"title"`
			Hash   string `json:"hash"`
			Folder string `json:"folder_id"`
		} `json:"dashboards"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return err
	}
	for _, d := range list.Dashboards {
		if d.Title == b.Title {
			b.DashboardID = d.ID
			q := url.Values{"folder": {firstOf(d.Folder, "default")}, "hash": {d.Hash}}
			_, err := call(http.MethodPut, api+"/"+d.ID+"?"+q.Encode(), b)
			return err
		}
	}
	_, err = call(http.MethodPost, api, b)
	return err
}
