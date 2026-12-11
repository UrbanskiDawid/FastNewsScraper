package main

import (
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

// decimals sets how many decimals a panel shows (sqlPanel defaults to 0).
func decimals(n int, p panel) panel {
	p.Config["decimals"] = n
	return p
}

// symbols draws a marker at every point of a line chart, so a window with a
// single bucket (or isolated buckets of a low-volume site) still shows data
// instead of an empty chart.
func symbols(p panel) panel {
	p.Config["show_symbol"] = true
	return p
}
