package crawl

import (
	"fmt"
	"log/slog"
	"time"
)

// A source that never shows an article first only costs budget: every
// article it lists, another source listed earlier. Only errors drop a
// source, so such a source used to keep its exploration polls for the
// whole run (bbc: four sitemaps, 14% of the budget, no first find in 15 h).
//
// After retireAfter, a source with no first find while the site's other
// sources found at least retireMinNew new articles is retired: it no longer
// counts against maxXMLSources, is polled only at the dropped sources' slow
// re-check rate, and comes back only when a re-check shows an article
// first. A plain good answer, which brings a dropped source back, is not
// enough.

const (
	retireAfter  = 3 * time.Hour
	retireMinNew = 10
)

// retireIdle retires the sources that have never led (see above).
func (w *Worker) retireIdle(now time.Time) {
	for _, s := range w.srcs {
		if s.Kind == KindHome || s.State != StateActive || !s.Baselined || s.NewTotal > 0 {
			continue
		}
		others := w.newLinks - s.SiteNewAtBaseline
		if now.Sub(s.BaselinedAt) < retireAfter || others < retireMinNew {
			continue
		}
		w.retire(s, fmt.Sprintf("no first find in %s while the site found %d new articles", now.Sub(s.BaselinedAt).Round(time.Minute), others))
	}
}

func (w *Worker) retire(s *Source, why string) {
	s.State = StateRetired
	slog.Info("source retired", "site", w.site.Domain, "kind", s.Kind, "url", s.URL, "reason", why,
		"polls", s.Polls, "later_finds", s.Seconds)
}

// weakestFeed is the active or dropped feed with the fewest first finds.
func (w *Worker) weakestFeed() *Source {
	var weak *Source
	for _, s := range w.srcs {
		if s.Kind != KindFeed || s.State == StateRetired {
			continue
		}
		if weak == nil || s.NewTotal < weak.NewTotal {
			weak = s
		}
	}
	return weak
}
