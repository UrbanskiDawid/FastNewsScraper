package main

import (
	"context"
	"testing"
	"time"
)

func init() { resultsMaxBytes = 64 << 20 } // tests: don't reserve 20 GB of disk

// A message published on the embedded bus reaches its consumer, and stays
// in RESULTS after it is handled (the recording).
func TestBusRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	b, err := openBus(ctx, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	now := time.Now().Truncate(time.Millisecond)
	if _, resumed, err := b.runStart(ctx, now); resumed || err != nil {
		t.Fatalf("a new bus resumed a run: %v", err)
	}
	if start, resumed, _ := b.runStart(ctx, now.Add(time.Hour)); !resumed || !start.Equal(now) {
		t.Fatalf("run start %v resumed=%v, want %v", start, resumed, now)
	}
	type msg struct{ N int }
	got := make(chan string, 1)
	cctx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- consume(cctx, b, streamResults, "test", 4, func(_ context.Context, site string, m msg) {
			if m.N == 7 {
				got <- site
			}
		})
	}()
	if err := b.publish(ctx, "result", "bbc.com", msg{7}); err != nil {
		t.Fatal(err)
	}
	select {
	case site := <-got:
		if site != "bbc.com" {
			t.Fatalf("site %q", site)
		}
	case <-ctx.Done():
		t.Fatal("message not delivered")
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s, _ := b.js.Stream(ctx, streamResults)
	if i, _ := s.Info(ctx); i.State.Msgs != 1 {
		t.Fatalf("RESULTS holds %d messages, want 1: the recording", i.State.Msgs)
	}
}
