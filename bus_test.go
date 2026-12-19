package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A message published on the embedded bus reaches its consumer with its
// site; one whose handler fails comes again, and once handled it doesn't.
func TestBus(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	nakDelay = 50 * time.Millisecond
	b, err := openBus(ctx, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	tries := make(chan string, 8)
	n := 0
	go consume(ctx, b, streamParsed, "test", 1, func(_ context.Context, site string, _ struct{}) error {
		n++
		tries <- site
		if n < 3 {
			return errors.New("not yet")
		}
		return nil
	})
	if err := b.publish(ctx, "parsed", "bbc.com", struct{}{}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		select {
		case site := <-tries:
			if site != "bbc.com" {
				t.Fatalf("site %q", site)
			}
		case <-ctx.Done():
			t.Fatal("a try never came")
		}
	}
	select {
	case <-tries:
		t.Fatal("handled, yet delivered again")
	case <-time.After(300 * time.Millisecond):
	}
}
