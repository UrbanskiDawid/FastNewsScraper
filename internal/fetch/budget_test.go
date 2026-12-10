package fetch

import (
	"testing"
	"time"
)

// A restarted process seeded with the run's last minute of requests may not
// go over the limit, and waits a full interval after the restart.
func TestBudgetSeed(t *testing.T) {
	now := time.Now()
	b := NewBudget("example.com", 3, now.Add(-time.Hour)) // steady state, 3 rpm
	b.Seed([]time.Time{now.Add(-50 * time.Second), now.Add(-30 * time.Second), now.Add(-10 * time.Second), now.Add(-2 * time.Minute)}, now)
	b.mu.Lock()
	at := b.earliest(now)
	n := len(b.window)
	b.mu.Unlock()
	if n != 3 {
		t.Fatalf("window has %d grants, want the 3 within the last minute", n)
	}
	// 3 in the last minute: the next one waits until the oldest ages out (+10s)
	// and at least 20s (60/rpm) after the restart.
	if want := now.Add(20 * time.Second); at.Before(want) {
		t.Fatalf("next grant at %v after now, want ≥ 20s", at.Sub(now))
	}
	b2 := NewBudget("example.com", 3, now.Add(-time.Hour))
	b2.Seed(nil, now)
	b2.mu.Lock()
	at2 := b2.earliest(now)
	b2.mu.Unlock()
	if at2.Sub(now) < 20*time.Second {
		t.Fatalf("no spacing after restart: %v", at2.Sub(now))
	}
}
