package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"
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
		done <- consume(cctx, b, streamResults, "test", 4, func(_ context.Context, site string, m msg) error {
			if m.N == 7 {
				got <- site
			}
			return nil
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

// A message whose handler fails comes again; once handled, it doesn't.
func TestBusRedeliversOnFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	nakDelay = 50 * time.Millisecond
	b, err := openBus(ctx, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	tries := make(chan int, 8)
	n := 0
	cctx, stop := context.WithCancel(ctx)
	defer stop()
	go consume(cctx, b, streamParsed, "test", 1, func(context.Context, string, struct{}) error {
		n++
		tries <- n
		if n < 3 {
			return errors.New("not yet")
		}
		return nil
	})
	if err := b.publish(ctx, "parsed", "x.com", struct{}{}); err != nil {
		t.Fatal(err)
	}
	for want := 1; want <= 3; want++ {
		select {
		case got := <-tries:
			if got != want {
				t.Fatalf("try %d, want %d", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("try %d never came", want)
		}
	}
	select {
	case <-tries:
		t.Fatal("handled, yet delivered again")
	case <-time.After(300 * time.Millisecond):
	}
}

// One holder at a time: a second waits, and gets in, knowing it took over,
// once the first lets go.
func TestLease(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	leaseTTL = 600 * time.Millisecond
	b, err := openBus(ctx, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	var holders atomic.Int32
	hold := func(d time.Duration, waited *bool) func() error {
		return func() error {
			return b.lease(ctx, "x", func(_ context.Context, w bool) error {
				if holders.Add(1) > 1 {
					t.Error("two holders at once")
				}
				*waited = w
				time.Sleep(d) // through several renewals
				holders.Add(-1)
				return nil
			})
		}
	}
	var first, second bool
	var g errgroup.Group
	g.Go(hold(time.Second, &first))
	time.Sleep(100 * time.Millisecond)
	g.Go(hold(10*time.Millisecond, &second))
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	if first || !second {
		t.Errorf("waited: first %v, second %v; want false, true", first, second)
	}
}

// Going from one scheduler to shards of 2 removes the unsharded consumer,
// whose filter would overlap theirs, and keeps the other shard's.
func TestDropStale(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	b, err := openBus(ctx, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for _, name := range []string{"schedule", "schedule-1-of-2", "schedule-0-of-3", "fetch"} {
		if _, err := b.js.CreateOrUpdateConsumer(ctx, streamParsed, jetstream.ConsumerConfig{Durable: name, FilterSubject: "parsed." + name}); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.dropStale(ctx, streamParsed, "schedule", shard{0, 2}); err != nil {
		t.Fatal(err)
	}
	s, _ := b.js.Stream(ctx, streamParsed)
	var left []string
	for name := range s.ConsumerNames(ctx).Name() {
		left = append(left, name)
	}
	slices.Sort(left)
	if !slices.Equal(left, []string{"fetch", "schedule-1-of-2"}) {
		t.Errorf("consumers left %v", left)
	}
}

// A result's body travels as the raw payload, not base64 in JSON: a 5 MB
// body arrives whole with its fields, and the stream holds about 5 MB.
func TestBusResultBody(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	b, err := openBus(ctx, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	body := make([]byte, 5<<20)
	rand.Read(body) // incompressible
	if err := b.publish(ctx, "result", "x.com", Result{Task: Task{URL: "https://x.com/big"}, Status: 200, Body: body}); err != nil {
		t.Fatal(err)
	}
	got := make(chan Result, 1)
	cctx, stop := context.WithCancel(ctx)
	defer stop()
	go consume(cctx, b, streamResults, "test", 1, func(_ context.Context, _ string, r Result) error { got <- r; return nil })
	select {
	case r := <-got:
		if r.URL != "https://x.com/big" || r.Status != 200 || !bytes.Equal(r.Body, body) {
			t.Fatalf("got %s %d, %d bytes", r.URL, r.Status, len(r.Body))
		}
	case <-ctx.Done():
		t.Fatal("not delivered")
	}
	s, _ := b.js.Stream(ctx, streamResults)
	if i, _ := s.Info(ctx); i.State.Bytes > 5<<20+5<<20/10 {
		t.Errorf("stream holds %d bytes for a 5 MB body", i.State.Bytes)
	}
}
