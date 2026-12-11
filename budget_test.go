package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestEarliest(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	secs := func(s ...int) []time.Time {
		var out []time.Time
		for _, v := range s {
			out = append(out, t0.Add(time.Duration(v)*time.Second))
		}
		return out
	}
	for _, c := range []struct {
		name   string
		b      *Budget
		now    int // seconds after t0
		wantAt float64
	}{
		{"setup: 1 s apart", &Budget{rpm: 2, setupUntil: t0.Add(time.Hour), last: t0}, 0, 1},
		{"steady: 60/rpm apart", &Budget{rpm: 2, last: t0}, 0, 30},
		{"steady: rpm per 60 s window", &Budget{rpm: 2, last: t0.Add(40 * time.Second), window: secs(10, 40)}, 45, 70.1},
		{"setup traffic counts in the first steady minute", &Budget{rpm: 3, setupUntil: t0.Add(30 * time.Second), last: t0.Add(29 * time.Second), window: secs(27, 28, 29)}, 30, 87.1},
		{"crawl delay", &Budget{rpm: 30, last: t0, minGap: 10 * time.Second}, 0, 10},
		{"cool-off", &Budget{rpm: 30, last: t0, notBefore: t0.Add(5 * time.Minute)}, 0, 300},
	} {
		if got := c.b.earliest(t0.Add(time.Duration(c.now) * time.Second)); !got.Equal(t0.Add(time.Duration(c.wantAt * float64(time.Second)))) {
			t.Errorf("%s: earliest = +%s, want +%gs", c.name, got.Sub(t0), c.wantAt)
		}
	}
}

func TestPushBack(t *testing.T) {
	b := newBudget("x", 1, time.Time{})
	if d := b.pushBack(0); d != 30*time.Second {
		t.Errorf("first push back = %s, want 30s", d)
	}
	if d := b.pushBack(0); d != time.Minute {
		t.Errorf("second push back = %s, want 1m", d)
	}
	if d := b.pushBack(20 * time.Minute); d != 20*time.Minute {
		t.Errorf("Retry-After 20m = %s, want 20m", d)
	}
	b.answered()
	if d := b.pushBack(0); d != 30*time.Second {
		t.Errorf("after an answer = %s, want 30s", d)
	}
}

// Every redirect hop waits on the budget and is logged as a request.
func TestGetCountsEveryHop(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a":
			http.Redirect(w, r, "/b", http.StatusMovedPermanently)
		case "/b":
			w.Write([]byte("ok"))
		case "/busy":
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}))
	defer srv.Close()
	var logs []RequestLog
	f := newFetcher(func(l RequestLog) { logs = append(logs, l) })
	b := newBudget("x", 600, time.Time{}) // steady, 100 ms apart
	r, err := f.Get(context.Background(), b, "home", srv.URL+"/a")
	if err != nil || r.Status != 200 || string(r.Body) != "ok" || r.Hops != 1 || r.FinalURL != srv.URL+"/b" {
		t.Fatalf("Get = %+v, %v", r, err)
	}
	if len(logs) != 2 || logs[0].Hop != 0 || logs[1].Hop != 1 || logs[1].Time.Sub(logs[0].Time) < 100*time.Millisecond {
		t.Errorf("hops not logged or not spaced: %+v", logs)
	}
	if r.WaitMS < 90 {
		t.Errorf("WaitMS = %v, want the second hop's budget wait", r.WaitMS)
	}
	f.Get(context.Background(), b, "home", srv.URL+"/busy")
	if until := b.notBefore; time.Until(until) < 110*time.Second {
		t.Errorf("429 with Retry-After 120: cool-off until %s", until)
	}
}
