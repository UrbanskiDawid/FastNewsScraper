// Package measure holds the rules that turn raw records into the numbers we
// judge the crawler by. The crawler, the report and the dashboards all use
// the same definitions (see METRICS.md).
package measure

import (
	"strings"
	"time"
)

// Article classes. Only ClassNew counts as a discovery.
const (
	ClassNew        = "new"        // published at or after the run start
	ClassResurfaced = "resurfaced" // published before the run start: an old article that rotated onto a page after our baseline
	ClassFuture     = "future"     // published more than FutureSlack after we found it: the page's time is wrong
	ClassUnknown    = "unknown"    // no publish time, or one without a time zone
	ClassStartup    = "startup"    // already on the homepage at the first poll: reported, never counted
)

// FutureSlack tolerates small clock differences before a publish time is
// called impossible.
const FutureSlack = 10 * time.Minute

// ParseTime accepts ISO 8601 / RFC 1123 with a zone. Times without a zone
// are refused: guessing the site's zone would make the delay figures up.
func ParseTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, l := range []string{time.RFC3339Nano, "2006-01-02T15:04:05Z0700", "2006-01-02T15:04Z07:00", time.RFC1123Z, time.RFC1123} {
		if t, err := time.Parse(l, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// Classify sorts an article by its publish time. delay (discovered −
// published) is set for ClassNew only.
func Classify(published string, discovered, runStart time.Time) (class string, pub time.Time, delay time.Duration) {
	pub, ok := ParseTime(published)
	switch {
	case !ok:
		return ClassUnknown, time.Time{}, 0
	case pub.After(discovered.Add(FutureSlack)):
		return ClassFuture, pub, 0
	case pub.Before(runStart):
		return ClassResurfaced, pub, 0
	default:
		return ClassNew, pub, discovered.Sub(pub)
	}
}
