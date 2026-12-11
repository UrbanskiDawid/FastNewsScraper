package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestReport(t *testing.T) {
	in := strings.Join([]string{
		`{"site":"a.com","class":"new","report_delay_s":200,"delay_s":150,"site_lag_s":120,"poll_gap_s":30,"queue_s":40,"budget_wait_s":9,"fetch_s":0.9,"process_s":0.1,"parse_ms":3,"text_ms":5,"classify_ms":0.1,"published_ms":0.1,"dedupe_ms":0.1}`,
		`{"site":"a.com","class":"new","report_delay_s":100,"delay_s":10}`,                                                                  // before the stage fields
		`{"site":"b.com","class":"new","report_delay_s":3010,"delay_s":3000,"queue_s":9,"budget_wait_s":0.5,"fetch_s":0.4,"process_s":0.1}`, // first read: not split
		`{"site":"b.com","class":"new","report_delay_s":600,"delay_s":590,"site_lag_s":100,"poll_gap_s":490,"queue_s":9,"budget_wait_s":0.5,"fetch_s":0.4,"process_s":0.1}`,
		`{"site":"b.com","class":"startup","report_delay_s":5}`,
	}, "\n")
	sites, err := read(strings.NewReader(in), "", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(sites) != 2 || sites[0].name != "b.com" || sites[0].old != 1 || sites[1].old != 1 || len(sites[1].totals) != 1 {
		t.Fatalf("sites = %+v %+v", sites[0], sites[1])
	}
	var out bytes.Buffer
	report(&out, sites, true)
	s := out.String()
	for _, want := range []string{"**b.com**: 10.0 min average, 82% of it poll gap", "**a.com**: 3.3 min average, 60% of it site lag", "## a.com"} {
		if !strings.Contains(s, want) {
			t.Errorf("report lacks %q:\n%s", want, s)
		}
	}
}
