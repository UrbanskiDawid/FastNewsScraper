package crawl

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"time"

	"exa-crawler/internal/fetch"
	"exa-crawler/internal/page"
)

// Source kinds: where a site shows its new articles.
const (
	KindHome    = "home"    // the homepage
	KindFeed    = "feed"    // RSS or Atom
	KindSitemap = "sitemap" // a (news) sitemap
)

// Source states.
const (
	StateActive  = "active"  // scheduled by score
	StateDropped = "dropped" // failing: only re-checked now and then
	StateRetired = "retired" // never shows an article first: only re-checked now and then (retire.go)
)

// Learning constants.
const (
	rateTau   = time.Hour     // memory of a source's rate of new URLs
	shareTau  = 3 * time.Hour // memory of who shows articles first
	ewmaW     = 0.2           // weight of the newest lead / lag / cost sample
	dropAfter = 5             // consecutive failures that drop a source
	// oldSlack: an item dated this long before the run start is old, whatever
	// else it looks like (sitemaps list whole archives).
	oldSlack = time.Hour
)

// Source is one page the worker polls for new article links, and what it
// has learned about it. The worker owns it; nothing here is locked.
type Source struct {
	Kind, URL, Origin string // Origin: how it was found (homepage, link-alternate, robots, guess, …)
	State             string
	Added             time.Time

	Polls, OK, Errs, ErrsInRow, NotModified int
	LastErr                                 string
	Items                                   int // items on the last good response
	NewTotal                                int // URLs it showed before any other source (after its baseline)
	Seconds                                 int // URLs it showed after another source already had them
	Stale                                   int // URLs it showed for the first time that were dated before the run
	LeadS, LagS                             float64
	leadN, lagN                             int
	CostMS                                  float64
	LastPoll                                time.Time
	LastSeen                                time.Time // when its last good answer (links, or 304) arrived: what it lists then is known
	Baselined                               bool      // its first good response is the baseline: those URLs never count
	BaselinedAt                             time.Time // when that was (coverage counts only articles found after it)
	SiteNewAtBaseline                       int       // the site's new links (Worker.newLinks) at that time (retire.go)

	val      fetch.Validators
	known    map[string]bool // URL keys this source has ever shown
	newD     float64         // decayed count of URLs new to this source
	hoursD   float64         // decayed hours of polling those were counted over
	firstsD  float64         // decayed count of URLs it was first to show
	secondsD float64         // decayed count of URLs another source showed first
	recent   []time.Time     // poll times in the last 10 min
}

func newSource(kind, u, origin string, now time.Time) *Source {
	return &Source{Kind: kind, URL: u, Origin: origin, State: StateActive, Added: now, known: map[string]bool{}}
}

// Rate is new URLs per hour on this source (first or not), learned.
func (s *Source) Rate() float64 {
	if s.hoursD <= 0 {
		return 0
	}
	return s.newD / s.hoursD
}

// FirstShare is the smoothed share of the URLs new to this source that it
// showed before every other source: 0.5 with no data, towards 1 for a source
// that is always first, towards 0 for one that always trails.
func (s *Source) FirstShare() float64 {
	return (s.firstsD + 1) / (s.firstsD + s.secondsD + 2)
}

func ewma(old float64, n int, sample float64) float64 {
	if n == 0 {
		return sample
	}
	return (1-ewmaW)*old + ewmaW*sample
}

// begin records that a poll is going out at now and decays the learned
// counts by the time since the previous poll.
func (s *Source) begin(now time.Time) {
	if !s.LastPoll.IsZero() {
		dt := now.Sub(s.LastPoll)
		d := math.Exp(-float64(dt) / float64(rateTau))
		s.newD *= d
		s.hoursD = s.hoursD*d + dt.Hours()
		ds := math.Exp(-float64(dt) / float64(shareTau))
		s.firstsD *= ds
		s.secondsD *= ds
	}
	s.LastPoll = now
	s.Polls++
	s.recent = append(s.recent, now)
	cut := now.Add(-10 * time.Minute)
	i := 0
	for i < len(s.recent) && s.recent[i].Before(cut) {
		i++
	}
	s.recent = s.recent[i:]
}

func (s *Source) cost(ms float64) { s.CostMS = ewma(s.CostMS, s.OK+s.Errs, ms) }

// costMS is a poll's cost: its time on the wire, without the wait for the
// budget (which is 60/rpm seconds whatever the source). A failed poll has
// no wire time: then the whole elapsed time.
func costMS(resp *fetch.Response, elapsed time.Duration) float64 {
	if resp != nil {
		return float64(resp.WireMS)
	}
	return float64(elapsed.Milliseconds())
}

// fail counts a failed poll; enough in a row drop the source. The homepage
// is never dropped: health reporting covers it.
func (s *Source) fail(site, why string) {
	s.Errs++
	s.ErrsInRow++
	s.LastErr = why
	if s.Kind != KindHome && s.State == StateActive && s.ErrsInRow >= dropAfter {
		s.State = StateDropped
		slog.Info("source dropped", "site", site, "kind", s.Kind, "url", s.URL, "reason", fmt.Sprintf("%d failures in a row: %s", s.ErrsInRow, why))
	}
}

func (s *Source) ok(site string) {
	s.OK++
	s.ErrsInRow = 0
	s.LastErr = ""
	if s.State == StateDropped {
		s.State = StateActive
		slog.Info("source back", "site", site, "kind", s.Kind, "url", s.URL)
	}
}

// sighting is the first time any source showed a URL.
type sighting struct {
	src      *Source
	at       time.Time
	baseline bool // shown on a source's baseline: its real first appearance is unknown
	sources  int  // how many sources have shown it
	counted  bool // a new article (queued as new): the population coverage is measured on
}

// found is one link a poll turned up.
type found struct {
	url, title string
	published  time.Time // from a feed or sitemap: zoned
	modified   time.Time
}

// ingest records what one good poll of s showed: it attributes URLs other
// sources showed earlier (lead / lag), queues the URLs nobody has shown
// before, and updates the source's rate. The source's first good response
// is its baseline: those URLs existed before we watched it, so they are
// only marked seen (the homepage's go to the startup backlog). A URL on a
// baseline that a feed dates after the run start is still new.
func (w *Worker) ingest(s *Source, items []found, now time.Time) (queued int) {
	baseline := !s.Baselined
	prevSeen := s.LastSeen // the link was not there then: it appeared after this
	newHere := 0
	cut := w.cfg.RunStart.Add(-oldSlack)
	// Items near the top of a page or feed tend to be newest; queue them
	// last so they are fetched first.
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		k := page.Key(it.url)
		shownBefore := s.known[k]
		s.known[k] = true
		if sg := w.seen[k]; sg != nil {
			if shownBefore || baseline || sg.src == s {
				continue
			}
			// New on this source, but another source had it first.
			newHere++
			sg.sources++
			if sg.baseline {
				continue // the first sighting's time is not a real discovery time
			}
			gap := now.Sub(sg.at).Seconds()
			s.Seconds++
			s.secondsD++
			s.LagS = ewma(s.LagS, s.lagN, gap)
			s.lagN++
			if sg.sources == 2 { // the lead is measured against the runner-up only
				sg.src.LeadS = ewma(sg.src.LeadS, sg.src.leadN, gap)
				sg.src.leadN++
			}
			continue
		}
		u := page.Clean(it.url)
		datedNew := !it.published.IsZero() && !it.published.Before(w.cfg.RunStart)
		startup := baseline && s.Kind == KindHome
		sg := &sighting{src: s, at: now, baseline: baseline && !datedNew, sources: 1}
		w.seen[k] = sg
		if w.learn.Skip(u, it.title) {
			w.skip(u)
			continue
		}
		p := pending{url: u, anchor: it.title, source: s.URL, sourceKind: s.Kind, discoveredAt: now, prevSeen: prevSeen, firstRead: baseline}
		if !it.published.IsZero() {
			p.feedPublished = it.published.Format(time.RFC3339)
		}
		switch {
		case startup:
			p.baseline = true
			w.backlog = append(w.backlog, p)
			queued++
			continue
		case baseline && !datedNew:
			continue // was there before we watched this source
		case !baseline && ((!it.published.IsZero() && it.published.Before(cut)) ||
			(it.published.IsZero() && !it.modified.IsZero() && it.modified.Before(cut))):
			s.Stale++ // an old item that has just appeared on this source
			continue
		}
		newHere++
		s.NewTotal++
		s.firstsD++
		if s.State == StateRetired {
			s.State = StateActive
			slog.Info("source back", "site", w.site.Domain, "kind", s.Kind, "url", s.URL, "reason", "showed an article first")
		}
		sg.counted = true
		w.queue = append(w.queue, p)
		w.newLinks++
		queued++
		slog.Info("new article", "site", w.site.Domain, "url", u, "source", s.Kind, "source_url", s.URL)
	}
	if !baseline {
		s.newD += float64(newHere)
	}
	if !s.Baselined {
		s.BaselinedAt = now
		s.SiteNewAtBaseline = w.newLinks
	}
	s.Baselined = true
	s.LastSeen = now
	s.Items = len(items)
	if queued > 0 {
		w.lastNewLink = now
	}
	return queued
}

// pick chooses the source to poll next.
//
// A source whose exploration interval has passed goes first (the most
// overdue one), so a source that is losing is still checked and can win
// back if the site changes; new sources are polled a few times early to
// learn their rate. Otherwise the source with the best expected gain wins:
//
//	gain = rate × hours since its last poll   (new URLs probably waiting)
//	     × first share                        (how often it shows them first)
//	     × (1 + lead/10 min, capped at 2)     (how far ahead it is)
//	     × 1.2 if it mostly answers 304       (cheap to re-poll)
//
// rate is the learned one, or the site's expected volume shared out evenly
// while it is still being learned.
func (w *Worker) pick(now time.Time) *Source {
	var active []*Source
	for _, s := range w.srcs {
		if s.State == StateActive {
			active = append(active, s)
		}
	}
	if len(active) == 0 {
		return w.homeSrc
	}
	rpm := float64(max(w.budget.RPM(), 1))
	setup := w.budget.Phase(now) == "setup"
	// About 15% of the steady budget goes to exploration polls.
	explore := max(5*time.Minute, time.Duration(float64(len(w.srcs))/(0.15*rpm)*float64(time.Minute)))
	warm := 2 * time.Minute / time.Duration(rpm)
	if setup {
		warm = 20 * time.Second
	}
	var due *Source
	dueBy := 0.0
	for _, s := range w.srcs {
		every := explore
		switch {
		case s.State == StateDropped || s.State == StateRetired:
			every = 6 * explore
		case s.Polls < 3:
			every = warm
		}
		if r := float64(now.Sub(s.LastPoll)) / float64(every); r >= 1 && r > dueBy {
			due, dueBy = s, r
		}
	}
	if due != nil {
		return due
	}
	prior := float64(max(w.site.P10, 1)) / float64(len(active))
	var best *Source
	bestGain := -1.0
	for _, s := range active {
		rate := s.Rate()
		if s.Polls < 6 {
			rate = max(rate, prior)
		}
		g := max(rate, 0.01) * now.Sub(s.LastPoll).Hours() * s.FirstShare() * (1 + min(s.LeadS, 600)/600)
		if s.Polls > 0 && float64(s.NotModified)/float64(s.Polls) > 0.3 {
			g *= 1.2
		}
		if g > bestGain {
			best, bestGain = s, g
		}
	}
	return best
}

// bestSource is the source that finds articles first most often among
// those polled enough to tell: rate × first share.
func (w *Worker) bestSource() *Source {
	var best *Source
	score := -1.0
	for _, s := range w.srcs {
		if s.State != StateActive || s.Polls < 3 {
			continue
		}
		if v := s.Rate() * s.FirstShare(); v > score {
			best, score = s, v
		}
	}
	return best
}

// pollSource polls a source that is not the homepage (pollHome keeps the
// homepage's own address fallbacks and health checks).
func (w *Worker) pollSource(ctx context.Context, s *Source) {
	start := time.Now()
	s.begin(start)
	resp, err := w.cfg.Transport.Get(fetch.WithValidators(fetch.WithKind(ctx, s.Kind), s.val), s.URL)
	if ctx.Err() != nil {
		return
	}
	now := time.Now()
	s.cost(costMS(resp, now.Sub(start)))
	defer func() { w.checkStale(now); w.updateHealth(now) }()
	if why, challenged := w.observe(resp, err, false, now); challenged {
		s.fail(w.site.Domain, "challenged: "+why)
		return
	}
	if err != nil {
		s.fail(w.site.Domain, err.Error())
		return
	}
	if resp.FinalURL != s.URL {
		if u, err := url.Parse(resp.FinalURL); err == nil && (page.SameSite(u, w.site.Domain) || sameHost(u, s.URL)) {
			s.URL = resp.FinalURL
		}
	}
	if resp.Status == 304 {
		s.NotModified++
		s.LastSeen = now // unchanged: still nothing new on it at this time
		s.ok(w.site.Domain)
		return
	}
	if resp.Status != 200 {
		s.fail(w.site.Domain, fmt.Sprintf("status %d", resp.Status))
		return
	}
	s.val = fetch.Validators{ETag: resp.Header.Get("ETag"), LastModified: resp.Header.Get("Last-Modified")}
	items := w.extract(s.Kind, resp)
	if len(items) == 0 {
		s.fail(w.site.Domain, "no article links")
		return
	}
	s.ok(w.site.Domain)
	w.ingest(s, items, now)
}

func sameHost(u *url.URL, other string) bool {
	o, err := url.Parse(other)
	return err == nil && o.Host == u.Host
}

// extract reads the article links of a source's response: links that look
// like articles on HTML pages, every same-site item of a feed or sitemap.
func (w *Worker) extract(kind string, resp *fetch.Response) []found {
	ct := resp.Header.Get("Content-Type")
	var out []found
	switch kind {
	case KindHome:
		for _, l := range page.ArticleLinks(resp.FinalURL, w.site.Domain, resp.Body, ct) {
			out = append(out, found{url: l.URL, title: l.Text})
		}
	default:
		doc := page.ParseXML(resp.FinalURL, resp.Body)
		if doc.Kind != page.DocFeed && doc.Kind != page.DocSitemap {
			return nil
		}
		for _, it := range doc.Items {
			if u, err := url.Parse(it.URL); err == nil && page.SameSite(u, w.site.Domain) {
				out = append(out, found{url: it.URL, title: it.Title, published: it.Published, modified: it.Modified})
			}
		}
	}
	return out
}

// SourceStats is a periodic snapshot of one source (stream
// crawler_source_stats, see METRICS.md).
type SourceStats struct {
	Time           time.Time `json:"time"`
	Site           string    `json:"site"`
	Kind           string    `json:"kind"`
	URL            string    `json:"url"`
	Origin         string    `json:"origin"`
	State          string    `json:"state"`
	Best           bool      `json:"best"`             // the site's best source now (bestSource)
	Polls          int       `json:"polls"`            // polls since it was found
	PollsLast10m   int       `json:"polls_last_10m"`   // polls in the last 10 min
	BudgetSharePct float64   `json:"budget_share_pct"` // its polls ÷ all the site's requests, last 10 min
	Errors         int       `json:"errors"`
	ErrorsInRow    int       `json:"errors_in_row"`
	LastError      string    `json:"last_error,omitempty"`
	NotModifiedPct float64   `json:"not_modified_pct"` // polls answered 304
	Items          int       `json:"items"`            // items on the last good response
	NewTotal       int       `json:"new_total"`        // URLs it showed before any other source
	Seconds        int       `json:"seconds"`          // URLs it showed after another source
	Stale          int       `json:"stale"`            // URLs new to us but dated before the run
	FirstShare     float64   `json:"first_share"`      // smoothed share shown first (recent weighted)
	RatePerH       float64   `json:"rate_per_h"`       // URLs new to this source per hour (learned)
	LeadS          float64   `json:"lead_s"`           // how far ahead of the runner-up when first (EWMA)
	LagS           float64   `json:"lag_s"`            // how far behind the first source when not first (EWMA)
	CostMS         float64   `json:"cost_ms"`          // request time (EWMA)
}

func (w *Worker) sourceStats(now time.Time, best *Source) {
	if w.cfg.SourceStats == nil {
		return
	}
	cut := now.Add(-10 * time.Minute)
	total := 0
	for _, t := range w.recent {
		if t.After(cut) {
			total++
		}
	}
	for _, s := range w.srcs {
		n := 0
		for _, t := range s.recent {
			if t.After(cut) {
				n++
			}
		}
		st := SourceStats{
			Time: now, Site: w.site.Domain, Kind: s.Kind, URL: s.URL, Origin: s.Origin,
			State: s.State, Best: s == best, Polls: s.Polls, PollsLast10m: n,
			Errors: s.Errs, ErrorsInRow: s.ErrsInRow, LastError: s.LastErr, Items: s.Items,
			NewTotal: s.NewTotal, Seconds: s.Seconds, Stale: s.Stale, FirstShare: s.FirstShare(),
			RatePerH: s.Rate(), LeadS: s.LeadS, LagS: s.LagS, CostMS: s.CostMS,
		}
		if total > 0 {
			st.BudgetSharePct = 100 * float64(n) / float64(total)
		}
		if s.Polls > 0 {
			st.NotModifiedPct = 100 * float64(s.NotModified) / float64(s.Polls)
		}
		w.cfg.SourceStats(st)
	}
}
