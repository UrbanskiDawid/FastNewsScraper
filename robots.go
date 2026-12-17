package main

import (
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/temoto/robotstxt"
)

const (
	robotsTTL   = 24 * time.Hour
	robotsRetry = 10 * time.Minute // after a robots.txt answered 5xx or not at all
)

// robotsFile is one host's robots.txt (RFC 9309): until it has answered,
// nothing else goes to the host; a 4xx allows everything, a 5xx or no
// answer disallows everything until it is asked again.
type robotsFile struct {
	Asked    time.Time `json:"asked"`
	Answered time.Time `json:"answered,omitzero"`
	Status   int       `json:"status"` // 0: no answer
	Body     []byte    `json:"body,omitempty"`
	data     *robotstxt.RobotsData
}

func (r *robotsFile) due(now time.Time) bool {
	switch {
	case r.Answered.IsZero():
		return now.Sub(r.Asked) > time.Minute // asked, the answer lost
	case r.Status/100 == 2 || r.Status/100 == 4:
		return now.Sub(r.Answered) > robotsTTL
	default:
		return now.Sub(r.Answered) > robotsRetry
	}
}

func (r *robotsFile) allows(u string) bool {
	if r.Answered.IsZero() {
		return false
	}
	if r.data == nil {
		status := r.Status
		if status == 0 {
			status = 500 // unreachable counts as a server error: disallow
		}
		r.data, _ = robotstxt.FromStatusAndBytes(status, r.Body)
		if r.data == nil {
			r.data, _ = robotstxt.FromStatusAndBytes(500, nil)
		}
	}
	p, err := url.Parse(u)
	return err == nil && r.data.TestAgent(p.RequestURI(), "*")
}

// robotsDue returns the robots.txt request for u's host when it is due.
func (s *site) robotsDue(u string, now time.Time) (Task, bool) {
	p, err := url.Parse(u)
	if err != nil {
		return Task{}, false
	}
	h := strings.ToLower(p.Host)
	if r := s.Robots[h]; r != nil && !r.due(now) {
		return Task{}, false
	}
	s.Robots[h] = &robotsFile{Asked: now}
	ru := p.Scheme + "://" + p.Host + "/robots.txt"
	return Task{Site: s.Domain, Kind: kindRobots, URL: ru, Of: ru, Reason: "robots.txt first"}, true
}

// gate passes t if its host's robots.txt allows it. A host not asked yet
// gets its robots.txt asked instead, and t waits; a disallowed t is dropped.
func (s *site) gate(t Task, now time.Time) (Task, bool) {
	if t.Kind == kindRobots {
		return t, true
	}
	if r, ok := s.robotsDue(t.URL, now); ok {
		s.putBack(t)
		return r, true
	}
	r := s.Robots[hostOf(t.URL)]
	if r.Answered.IsZero() {
		s.putBack(t)
		return Task{}, false
	}
	if !r.allows(t.URL) {
		slog.Warn("disallowed by robots.txt, dropped", "site", s.Domain, "kind", t.Kind, "url", t.URL)
		return Task{}, false
	}
	return t, true
}

// robotsRead stores a host's robots.txt; the homepage host's sets the
// Crawl-delay (at most 10 minutes). Its sitemaps become candidates.
func (s *site) robotsRead(p Parsed, now time.Time) {
	host := hostOf(p.Of)
	r := &robotsFile{Asked: now, Answered: now, Status: p.Status, Body: p.Robots}
	s.Robots[host] = r
	r.allows(p.Of) // parses it
	if host == hostOf(s.Sources[0].URL) {
		if g := r.data.FindGroup("*"); g != nil {
			s.minGap = min(g.CrawlDelay, 10*time.Minute)
			s.MinGapS = s.minGap.Seconds()
		}
	}
	for _, m := range r.data.Sitemaps {
		if onSite(m, s.Domain) {
			s.addCand(candidate{URL: m, Kind: kindProbe, Origin: "robots"})
		}
	}
	slog.Info("robots.txt read", "site", s.Domain, "host", host, "status", p.Status, "crawl_delay_s", s.MinGapS, "sitemaps", len(r.data.Sitemaps))
}
