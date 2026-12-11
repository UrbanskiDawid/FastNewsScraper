package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// OpenObserve dashboard document, version 8 (only the fields we set).

type dashboard struct {
	Version     int       `json:"version"`
	DashboardID string    `json:"dashboardId,omitempty"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Duration    *duration `json:"defaultDatetimeDuration,omitempty"`
	Refresh     int       `json:"defaultRefreshInterval,omitempty"` // seconds
	Variables   variables `json:"variables"`
	Tabs        []tab     `json:"tabs"`
	nextID      int
}

type duration struct {
	Type     string `json:"type"`
	Relative string `json:"relativeTimePeriod"`
}

type variables struct {
	List        []variable `json:"list"`
	ShowDynamic bool       `json:"showDynamicFilters"`
}

type variable struct {
	Type        string     `json:"type"`
	Name        string     `json:"name"`
	Label       string     `json:"label"`
	QueryData   *queryData `json:"query_data,omitempty"`
	Value       *string    `json:"value"`
	Options     []any      `json:"options"`
	MultiSelect bool       `json:"multiSelect"`
}

type queryData struct {
	StreamType    string `json:"stream_type"`
	Stream        string `json:"stream"`
	Field         string `json:"field"`
	MaxRecordSize int    `json:"max_record_size"`
	Filter        []any  `json:"filter"`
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
	// CustomChart is the JavaScript of a custom_chart panel: it reads the
	// query rows from data[0] and sets option (an ECharts option).
	CustomChart string `json:"customChartContent,omitempty"`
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

func newDashboard(title, desc, last string, vars []variable) dashboard {
	if vars == nil {
		vars = []variable{}
	}
	return dashboard{
		Version:     8,
		Title:       title,
		Description: desc,
		Duration:    &duration{Type: "relative", Relative: last},
		Refresh:     60,
		Variables:   variables{List: vars},
		Tabs:        []tab{{ID: "default", Name: "Default", Panels: []panel{}}},
	}
}

func (d *dashboard) add(g grid, p panel) {
	d.nextID++
	p.ID = fmt.Sprintf("panel_%d", d.nextID)
	g.I = d.nextID
	p.Layout = g
	d.Tabs[0].Panels = append(d.Tabs[0].Panels, p)
}

// layout places panels left to right, wrapping into rows.
type layout struct{ x, y, rowH int }

func (l *layout) next(w, h int) grid {
	if l.x+w > gridCols {
		l.row()
	}
	g := grid{X: l.x, Y: l.y, W: w, H: h}
	l.x += w
	l.rowH = max(l.rowH, h)
	return g
}

func (l *layout) row() {
	l.y += l.rowH
	l.x, l.rowH = 0, 0
}

var fromStream = regexp.MustCompile(`FROM "([a-z_]+)"`)

// sqlPanel builds a panel from custom SQL whose columns are named
// x_axis_N, breakdown_1 and y_axis_N, labelled by xs, br and ys.
func sqlPanel(typ, title, desc, sql string, xs []string, br string, ys []string) panel {
	m := fromStream.FindStringSubmatch(sql)
	if m == nil {
		panic("no FROM \"stream\" in: " + sql)
	}
	f := fields{Stream: m[1], StreamType: "logs", X: []axis{}, Y: []axis{}, Z: []axis{}, Breakdown: []axis{},
		Filter: map[string]any{"filterType": "group", "logicalOperator": "AND", "conditions": []any{}}}
	for i, l := range xs {
		a := fmt.Sprintf("x_axis_%d", i+1)
		f.X = append(f.X, axis{Label: l, Alias: a, Column: a})
	}
	if br != "" {
		f.Breakdown = append(f.Breakdown, axis{Label: br, Alias: "breakdown_1", Column: "breakdown_1"})
	}
	for i, l := range ys {
		a := fmt.Sprintf("y_axis_%d", i+1)
		f.Y = append(f.Y, axis{Label: l, Alias: a, Column: a})
	}
	cfg := map[string]any{"show_legends": true, "decimals": 0}
	if typ == "table" {
		cfg["wrap_table_cells"] = true
	}
	return panel{
		Type: typ, Title: title, Description: desc, QueryType: "sql", Config: cfg,
		Queries: []query{{
			Query:       strings.TrimSpace(sql),
			CustomQuery: true,
			Fields:      f,
			Config:      map[string]any{"promql_legend": "", "limit": 0},
		}},
	}
}

func metric(title, desc, sql string) panel {
	return sqlPanel("metric", title, desc, sql, nil, "", []string{title})
}

func table(title, desc, sql string, xs, ys []string) panel {
	return sqlPanel("table", title, desc, sql, xs, "", ys)
}

// timeseries: x_axis_1 is the time bucket; br names breakdown_1 ("" for
// none); ys label y_axis_1..n.
func timeseries(typ, title, desc, sql, br string, ys ...string) panel {
	return sqlPanel(typ, title, desc, sql, []string{"time"}, br, ys)
}

// logLine is a line chart with a log-scale y axis, so minutes and hours stay
// readable together (OpenObserve's own line chart has no log axis). It is a
// custom_chart over the same SQL contract as timeseries: x_axis_1 is the time
// bucket, breakdown_1 the series name if br != "", y_axis_1..n are labelled ys.
// Values at or below 0.1 are drawn at 0.1 (a log axis has no 0); the tooltip
// shows the real value.
func logLine(title, desc, unit, sql, br string, ys ...string) panel {
	p := sqlPanel("custom_chart", title, desc, sql, []string{"time"}, br, ys)
	labels, _ := json.Marshal(ys)
	p.CustomChart = fmt.Sprintf(logLineJS, labels, br != "", unit)
	return p
}

const logLineJS = `
var LABELS = %s, BREAKDOWN = %t, UNIT = %q, FLOOR = 0.1;
var rows = Array.isArray(data[0]) ? data[0] : [];
var series = {}, order = [];
var toTime = function (v) {
  if (typeof v === "number") return v > 1e14 ? v / 1000 : v;
  var s = String(v);
  return Date.parse(/Z|[+-]\d\d:?\d\d$/.test(s) ? s : s + "Z");
};
for (var i = 0; i < rows.length; i++) {
  var r = rows[i], t = toTime(r.x_axis_1);
  for (var k = 0; k < LABELS.length; k++) {
    var v = r["y_axis_" + (k + 1)];
    if (v === null || v === undefined || v === "") continue;
    var name = BREAKDOWN ? String(r.breakdown_1) + (LABELS.length > 1 ? " " + LABELS[k] : "") : LABELS[k];
    if (!series[name]) { series[name] = []; order.push(name); }
    series[name].push([t, Math.max(Number(v), FLOOR), Number(v)]);
  }
}
option = {
  backgroundColor: "transparent",
  animation: false,
  legend: { type: "scroll", bottom: 0, textStyle: { color: "#888" } },
  grid: { left: 50, right: 20, top: 20, bottom: 50 },
  // No formatter: the option leaves a sandboxed iframe, functions are
  // dropped. encode.tooltip shows the real value (dimension 2) instead.
  tooltip: { trigger: "axis", confine: true },
  xAxis: { type: "time", axisLabel: { color: "#888" } },
  yAxis: { type: "log", logBase: 10, min: FLOOR, name: UNIT + " (log)", nameTextStyle: { color: "#888" },
    axisLabel: { color: "#888" }, splitLine: { lineStyle: { opacity: 0.3 } } },
  series: order.map(function (n) {
    return { name: n, type: "line", showSymbol: true, symbolSize: 5, connectNulls: false,
      dimensions: ["time", "plotted", UNIT], encode: { x: 0, y: 1, tooltip: [2] }, data: series[n] };
  })
};
`

// decimals sets how many decimals a panel shows (sqlPanel defaults to 0).
func decimals(n int, p panel) panel {
	p.Config["decimals"] = n
	return p
}

// stackedBar is a stacked bar chart (custom_chart, like logLine) of the
// columns y_axis_1..n, labelled ys, one stack per row of x_axis_1. With
// byTime x_axis_1 is a time bucket (vertical bars over time); otherwise it
// is a category such as the site, drawn as horizontal bars in query order,
// first row on top. Used for "where the latency goes": the segments are the
// parts of the latency, so their sum is the bar's total.
func stackedBar(title, desc, unit, sql string, byTime bool, ys ...string) panel {
	xs := []string{"site"}
	if byTime {
		xs = []string{"time"}
	}
	p := sqlPanel("custom_chart", title, desc, sql, xs, "", ys)
	labels, _ := json.Marshal(ys)
	p.CustomChart = fmt.Sprintf(stackedBarJS, labels, byTime, unit)
	return p
}

const stackedBarJS = `
var LABELS = %s, BY_TIME = %t, UNIT = %q;
var rows = Array.isArray(data[0]) ? data[0] : [];
var toTime = function (v) {
  if (typeof v === "number") return v > 1e14 ? v / 1000 : v;
  var s = String(v);
  return Date.parse(/Z|[+-]\d\d:?\d\d$/.test(s) ? s : s + "Z");
};
if (!BY_TIME) rows = rows.slice().reverse(); // horizontal bars draw bottom-up: keep the query's first row on top
var cats = rows.map(function (r) { return BY_TIME ? toTime(r.x_axis_1) : String(r.x_axis_1); });
var valueAxis = { type: "value", name: UNIT, nameTextStyle: { color: "#888" }, axisLabel: { color: "#888" }, splitLine: { lineStyle: { opacity: 0.3 } } };
var catAxis = BY_TIME ? { type: "time", axisLabel: { color: "#888" } } : { type: "category", data: cats, axisLabel: { color: "#888", width: 140, overflow: "truncate" } };
option = {
  backgroundColor: "transparent",
  animation: false,
  legend: { type: "scroll", bottom: 0, textStyle: { color: "#888" } },
  grid: { left: BY_TIME ? 50 : 150, right: 20, top: 20, bottom: 50 },
  tooltip: { trigger: "axis", axisPointer: { type: "shadow" }, confine: true },
  xAxis: BY_TIME ? catAxis : valueAxis,
  yAxis: BY_TIME ? valueAxis : catAxis,
  series: LABELS.map(function (name, k) {
    return { name: name, type: "bar", stack: "total", barMaxWidth: 28, emphasis: { focus: "series" },
      data: rows.map(function (r, i) {
        var v = r["y_axis_" + (k + 1)];
        v = (v === null || v === undefined || v === "") ? 0 : Number(v);
        return BY_TIME ? [cats[i], v] : v;
      }) };
  })
};
`
