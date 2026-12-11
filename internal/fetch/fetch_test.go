package fetch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestBudgetSpacing(t *testing.T) {
	b := NewBudget("x", 1200, time.Time{}) // steady: 50ms apart
	start := time.Now()
	for range 4 {
		if _, err := b.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if el := time.Since(start); el < 150*time.Millisecond {
		t.Fatalf("4 requests at 1200 rpm took %v, want >= 150ms", el)
	}
	if b.Used() != 4 {
		t.Fatalf("used = %d, want 4", b.Used())
	}
}

func TestBudgetSetupIsOnePerSecond(t *testing.T) {
	now := time.Now()
	b := NewBudget("x", 1200, now.Add(time.Hour))
	b.last = now
	if got := b.earliest(now); got.Sub(now) != time.Second {
		t.Fatalf("setup gap = %v, want 1s", got.Sub(now))
	}
}

func TestBudgetRollingWindow(t *testing.T) {
	now := time.Now()
	b := NewBudget("x", 3, time.Time{})
	// 3 requests in the last minute (e.g. left over from setup): the next
	// may only go once the oldest is a minute old.
	b.window = []time.Time{now.Add(-50 * time.Second), now.Add(-40 * time.Second), now.Add(-30 * time.Second)}
	b.last = b.window[2]
	want := b.window[0].Add(time.Minute)
	if got := b.earliest(now); !got.Equal(want) {
		t.Fatalf("earliest = %v after now, want %v", got.Sub(now), want.Sub(now))
	}
}

func TestRedirectHopsSpendBudget(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/b", http.StatusMovedPermanently) })
	mux.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/c", http.StatusFound) })
	mux.HandleFunc("/c", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/loop", http.StatusFound) })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	var logs []RequestLog
	h := NewHTTP()
	h.Log = func(l RequestLog) { logs = append(logs, l) }

	if _, err := h.Get(context.Background(), srv.URL+"/a"); !errors.Is(err, ErrNoBudget) {
		t.Fatalf("no budget: err = %v, want ErrNoBudget", err)
	}

	b := NewBudget("x", 60000, time.Time{})
	ctx := WithKind(WithBudget(context.Background(), b), "home")
	resp, err := h.Get(ctx, srv.URL+"/a")
	if err != nil {
		t.Fatal(err)
	}
	if resp.FinalURL != srv.URL+"/c" || string(resp.Body) != "ok" || resp.URL != srv.URL+"/a" {
		t.Fatalf("resp = %+v", resp)
	}
	if b.Used() != 3 {
		t.Fatalf("budget used = %d, want 3 (two redirects + final)", b.Used())
	}
	if resp.Hops != 2 {
		t.Fatalf("Hops = %d, want 2", resp.Hops)
	}
	var statuses []int
	for _, l := range logs {
		statuses = append(statuses, l.Status)
	}
	if len(statuses) != 3 || statuses[0] != 301 || statuses[1] != 302 || statuses[2] != 200 {
		t.Fatalf("logged statuses = %v, want [301 302 200]", statuses)
	}
	for i, l := range logs {
		if l.Hop != i || l.Kind != "home" || l.Phase != "steady" || l.RPMLimit != 60000 || l.Site != "x" {
			t.Fatalf("log[%d] = %+v", i, l)
		}
	}

	b2 := NewBudget("x", 60000, time.Time{})
	if _, err := h.Get(WithBudget(context.Background(), b2), srv.URL+"/loop"); err == nil {
		t.Fatal("redirect loop: want error")
	}
	if b2.Used() != maxRedirects {
		t.Fatalf("loop used = %d, want %d", b2.Used(), maxRedirects)
	}
}

func TestConditionalGet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Write([]byte("<rss/>"))
	}))
	defer srv.Close()
	h := NewHTTP()
	ctx := WithBudget(context.Background(), NewBudget("x", 6000, time.Time{}))
	r1, err := h.Get(ctx, srv.URL)
	if err != nil || r1.Status != 200 {
		t.Fatalf("first: %v %v", r1, err)
	}
	r2, err := h.Get(WithValidators(ctx, Validators{ETag: r1.Header.Get("ETag")}), srv.URL)
	if err != nil || r2.Status != 304 {
		t.Fatalf("second: %v %v, want 304", r2, err)
	}
}

func TestWireTimeExcludesBudgetWait(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "/new", http.StatusMovedPermanently)
			return
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	b := NewBudget("x", 120, time.Time{}) // steady: 500ms apart, so the hop waits
	ctx := WithBudget(context.Background(), b)
	h := NewHTTP()
	start := time.Now()
	resp, err := h.Get(ctx, srv.URL+"/old")
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	if elapsed < 400*time.Millisecond {
		t.Fatalf("the redirect hop should have waited on the budget: %v", elapsed)
	}
	if resp.WireMS >= 400 {
		t.Fatalf("WireMS = %d includes the budget wait (elapsed %v)", resp.WireMS, elapsed)
	}
	if resp.BudgetWaitMS < 400 {
		t.Fatalf("BudgetWaitMS = %d, want the hop's ~500 ms wait (elapsed %v)", resp.BudgetWaitMS, elapsed)
	}
	if resp.Hops != 1 {
		t.Fatalf("Hops = %d, want 1", resp.Hops)
	}
}
