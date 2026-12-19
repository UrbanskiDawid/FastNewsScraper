package main

import (
	"context"
	"time"
)

const setupFor = 10 * time.Minute // the setup phase: 1 request a second

// budget is a site's request allowance: during setup one request a second,
// then one every 60/rpm seconds. Only the site's own loop uses it.
type budget struct {
	rpm        int
	setupUntil time.Time
	last       time.Time // the last grant
}

// earliest is when the next request may go out.
func (b *budget) earliest() time.Time {
	if b.last.IsZero() {
		return b.last
	}
	gap := time.Minute / time.Duration(b.rpm)
	if b.last.Before(b.setupUntil) {
		gap = time.Second
	}
	return b.last.Add(gap)
}

// wait blocks until the budget allows a request, and grants it.
func (b *budget) wait(ctx context.Context) (time.Time, error) {
	select {
	case <-ctx.Done():
		return time.Time{}, ctx.Err()
	case <-time.After(time.Until(b.earliest())):
	}
	b.last = time.Now()
	return b.last, nil
}
