package measure

import (
	"testing"
	"time"
)

func TestClassify(t *testing.T) {
	start := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	found := start.Add(time.Hour)
	cases := []struct {
		pub, class string
		delay      time.Duration
	}{
		{"2026-12-10T12:30:00+08:00", ClassNew, 30 * time.Minute}, // 04:30Z
		{"2026-12-10T04:59:00Z", ClassNew, time.Minute},
		{"2026-12-10T04:58:00.319Z", ClassNew, 2*time.Minute - 319*time.Millisecond},
		{"2026-12-10T03:00:00+0000", ClassResurfaced, 0},     // before run start
		{"2026-12-10T06:00:00Z", ClassFuture, 0},             // 1h after discovery
		{"2026-12-10T05:05:00Z", ClassNew, -5 * time.Minute}, // within slack: clock skew
		{"2026-12-10 11:45:09", ClassUnknown, 0},             // no zone (sina)
		{"", ClassUnknown, 0},
		{"Thu, 10 Dec 2026 04:30:00 +0000", ClassNew, 30 * time.Minute},
	}
	for _, c := range cases {
		class, _, delay := Classify(c.pub, found, start)
		if class != c.class || delay != c.delay {
			t.Errorf("%q: got %s %v, want %s %v", c.pub, class, delay, c.class, c.delay)
		}
	}
}
