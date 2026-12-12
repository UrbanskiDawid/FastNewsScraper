package main

import (
	"encoding/json"
	"log/slog"
	"os"
)

// state is everything a worker has learned. It is written to
// state/<site>.json every saveEvery and on exit, and read back when the
// worker starts, so a restart continues the run instead of starting over:
// nothing is baselined twice and no source is lost. It holds only what the
// run's own requests found.
type state struct {
	Sources     []*Source        `json:"sources"` // [0] is the homepage
	Seen        map[string]int64 `json:"seen"`    // URL key → unix time any source first showed it
	Queue       []pending        `json:"queue"`   // new articles to fetch, newest last
	Disc        discovery        `json:"discovery"`
	RobotsRead  bool             `json:"robots_read"`
	CrawlDelayS float64          `json:"crawl_delay_s"` // robots.txt Crawl-delay
}

// save writes the state atomically: a crash mid-write keeps the last one.
func (w *Worker) save() {
	b, err := json.Marshal(w.state)
	if err == nil {
		if err = os.WriteFile(w.file+".tmp", b, 0o644); err == nil {
			err = os.Rename(w.file+".tmp", w.file)
		}
	}
	if err != nil {
		slog.Error("save state", "site", w.site.Domain, "err", err)
	}
}

// load reads the state an earlier process of this run saved; false if none.
func (w *Worker) load() bool {
	b, err := os.ReadFile(w.file)
	if err != nil {
		return false
	}
	var s state
	if err := json.Unmarshal(b, &s); err != nil || len(s.Sources) == 0 {
		slog.Error("state unreadable, starting the site over", "site", w.site.Domain, "file", w.file, "err", err)
		return false
	}
	if s.Seen == nil {
		s.Seen = map[string]int64{}
	}
	if s.Disc.Tried == nil {
		s.Disc.Tried = map[string]bool{}
	}
	w.state = s
	slog.Info("state restored", "site", w.site.Domain, "sources", len(s.Sources), "seen", len(s.Seen), "queued", len(s.Queue))
	return true
}
