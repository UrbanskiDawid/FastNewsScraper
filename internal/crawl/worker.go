// Package crawl holds the per-site worker: it polls the site's homepage for
// article links, fetches each new article and emits it, spending no more
// than the site's request budget.
package crawl

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"exa-crawler/internal/fetch"
	"exa-crawler/internal/measure"
	"exa-crawler/internal/page"
	"exa-crawler/internal/sites"
)

// Record is one emitted article (stream crawler_articles, see METRICS.md).
type Record struct {
	RunID        string    `json:"run_id,omitempty"`
	Site         string    `json:"site"`
	URL          string    `json:"url"`
	Source       string    `json:"source"`   // page the link was found on
	Baseline     bool      `json:"baseline"` // on the first poll: existed before the run; reported (class startup), does not count
	DiscoveredAt time.Time `json:"discovered_at"`
	FetchedAt    time.Time `json:"fetched_at,omitzero"`
	Status       int       `json:"status,omitempty"`
	Error        string    `json:"error,omitempty"`
	page.Article
	// Derived (internal/measure): Class is new, resurfaced, future or
	// unknown; DelayS (discovered − published, seconds) is set for new only.
	// PublishedAt is always set: when the page and URL give no usable date
	// it is the fetch time and PublishedSource is "fetched" (logged as an
	// error). PublishedSource says where the time came from (METRICS.md).
	Class           string    `json:"class"`
	PublishedAt     time.Time `json:"published_at,omitzero"`
	PublishedSource string    `json:"published_source,omitempty"`
	PublishedDay    bool      `json:"published_day,omitempty"`  // only the day is known
	PublishedZone   string    `json:"published_zone,omitempty"` // the value had no zone: page, tz, locale or tld supplied it
	DelayS          *float64  `json:"delay_s,omitempty"`
	HasPublished    bool      `json:"has_published"`
	HasCanonical    bool      `json:"has_canonical"`
	HasOG           bool      `json:"has_og"`
	// Kind is page.Classify's verdict (article or not_article), Props the
	// article properties it found, Template the URL's page.Template.
	// Absent when the fetch failed.
	Kind     page.Kind `json:"kind,omitempty"`
	Props    []string  `json:"props,omitempty"`
	Template string    `json:"template,omitempty"`
}

// SiteStats is a periodic snapshot of one site's worker (stream
// crawler_site_stats, see METRICS.md): the state that per-request and
// per-article records cannot show.
type SiteStats struct {
	Time              time.Time `json:"time"`
	RunID             string    `json:"run_id,omitempty"`
	Site              string    `json:"site"`
	Phase             string    `json:"phase"`
	RPMLimit          int       `json:"rpm_limit"`
	BudgetUsed        int64     `json:"budget_used_total"`    // requests since the run started
	RequestsLastMin   int       `json:"requests_last_min"`    // requests in the last 60s
	BudgetUtilPct     float64   `json:"budget_util_pct"`      // requests_last_min / allowed per minute (60 in setup, rpm after)
	QueueLen          int       `json:"queue_len"`            // new articles found but not fetched yet
	BacklogLen        int       `json:"backlog_len"`          // startup articles not fetched yet
	SeenURLs          int       `json:"seen_urls"`            // article URLs known (baseline included)
	HomePolls         int       `json:"home_polls"`           // successful homepage polls
	NewLinks          int       `json:"new_links_total"`      // article links found after the baseline
	BlockedLinks      int       `json:"blocked_links_total"`  // article-looking links skipped by the blocklist
	SkippedLinks      int       `json:"skipped_links_total"`  // links not fetched: their URL template only ever showed non-articles (Learner)
	BlockedTemplates  int       `json:"blocked_templates"`    // URL templates blocked by the Learner now
	HomePollIntervalS float64   `json:"home_poll_interval_s"` // EWMA of seconds between homepage polls: the floor on discovery delay
	HomeErrorsInRow   int       `json:"home_errors_in_row"`   // consecutive failed homepage polls (0 = healthy)
	ChallengesInRow   int       `json:"challenges_in_row"`    // consecutive challenge / rate-limit answers (0 = none)
	BackoffS          float64   `json:"backoff_s"`            // seconds left in the current cool-off (0 = none)
	Healthy           bool      `json:"healthy"`              // health_state == ok
	HealthState       string    `json:"health_state"`         // ok, starting or unhealthy (see Worker.health)
	HealthReason      string    `json:"health_reason"`        // "ok", or why not
	HomeURL           string    `json:"home_url"`
	ArticlesNew       int       `json:"articles_new"`
	ArticlesResurf    int       `json:"articles_resurfaced"`
	ArticlesUnknown   int       `json:"articles_unknown"`
	ArticlesFuture    int       `json:"articles_future"`
	ArticlesStartup   int       `json:"articles_startup"` // class startup: on the homepage when the run began
}

type pending struct {
	url, source  string
	anchor       string // the link's text on the homepage
	baseline     bool
	discoveredAt time.Time
	challenged   int // times the fetch hit a challenge; dropped after maxChallenged
}

// maxChallenged: an article that answered a challenge this often is skipped.
const maxChallenged = 2

// Config is what a worker needs besides its site.
type Config struct {
	Transport  fetch.Transport
	Emit       func(Record) // called from the worker's goroutine; must be safe for concurrent use across workers
	SetupUntil time.Time    // 1 req/s per site until then, the site's RPM after
	// Offline: the transport is the disk cache, which spends no budget, so
	// the worker idles 1s whenever it has no article waiting instead of
	// re-reading the homepage in a tight loop.
	Offline bool
	// Snapshot, if set, is called with a homepage response whenever it
	// shows article links not seen before (to record its history).
	Snapshot func(*fetch.Response) error
	// RunID and RunStart label the records; RunStart is the "new" cut-off.
	RunID    string
	RunStart time.Time
	// Blocklist, if set, holds URL patterns never to queue or fetch.
	Blocklist *sites.Blocklist
	// Stats, if set, gets a SiteStats snapshot at most every StatsEvery
	// (default 30s), from the worker's goroutine.
	Stats      func(SiteStats)
	StatsEvery time.Duration
}

// Worker crawls one site. Create with New, start with Run, change the site
// (e.g. its RPM) with Update.
type Worker struct {
	cfg    Config
	site   sites.Site
	update chan sites.Site
	budget *fetch.Budget
	home   string // homepage URL; becomes the redirect target after the first poll
	homeOK bool   // home has answered at least once
	tries  int    // homepage candidates tried while none answers

	seen     map[string]bool
	learn    *Learner
	queue    []pending // new article fetches; newest discovery last, taken first
	backlog  []pending // baseline article fetches: only with requests nothing new needs
	polls    int
	lastHome bool
	idle     int // requests since the last backlog fetch while nothing new waits

	// counters for SiteStats
	newLinks     int
	blocked      int
	skipped      int
	skipWarned   bool
	homeErrs     int
	lastPoll     time.Time
	pollInterval float64 // EWMA, seconds
	classes      map[string]int
	lastStats    time.Time

	// "no articles" alarms (see checkArticles)
	lastNewLink  time.Time // last time a poll found a new article link (baseline counts)
	lastEmptyErr time.Time // last "no article links on homepage" error
	lastStaleErr time.Time // last "no new articles" error

	strikes      int           // consecutive challenges; sets the cool-off length
	challengeWhy string        // the last challenge, for the health reason
	coolFor      time.Duration // length of the current cool-off

	// health (see health)
	homeProblem  string // what was wrong with the last homepage poll; "" = loaded and showed article links
	healthState  string
	healthReason string
}

// emptyErrEvery throttles the per-poll "no article links" error.
const emptyErrEvery = 10 * time.Minute

// staleAfter is how long a site may go without a new article link before
// it is reported: three times the expected gap at its p10 volume, at least
// 30 minutes; 3 hours for sites that may publish nothing in an hour (p10 0).
func staleAfter(p10 int) time.Duration {
	if p10 <= 0 {
		return 3 * time.Hour
	}
	return max(30*time.Minute, 3*time.Hour/time.Duration(p10))
}

// Cool-off after a challenge: backoffMin, doubling per consecutive challenge
// up to backoffMax. A longer Retry-After is honoured up to retryAfterMax.
const (
	backoffMin    = 30 * time.Second
	backoffMax    = 15 * time.Minute
	retryAfterMax = 30 * time.Minute
)

func backoff(strikes int) time.Duration {
	d := backoffMin
	for i := 1; i < strikes && d < backoffMax; i++ {
		d *= 2
	}
	return min(d, backoffMax)
}

func New(s sites.Site, cfg Config) *Worker {
	w := newWorker(s, cfg)
	w.budget.SetCrawlDelay(crawlDelay(s))
	return w
}

func crawlDelay(s sites.Site) time.Duration {
	return time.Duration(s.CrawlDelay * float64(time.Second))
}

func newWorker(s sites.Site, cfg Config) *Worker {
	return &Worker{
		cfg:     cfg,
		site:    s,
		update:  make(chan sites.Site, 1),
		budget:  fetch.NewBudget(s.Domain, s.RPM, cfg.SetupUntil),
		home:    "https://" + s.Domain + "/",
		seen:    map[string]bool{},
		learn:   NewLearner(),
		classes: map[string]int{},

		homeProblem:  "no homepage poll yet",
		healthState:  HealthUnhealthy,
		healthReason: "no homepage poll yet",
	}
}

// Update hands the worker a changed site entry. Only the latest one is kept.
// Call it from one goroutine only.
func (w *Worker) Update(s sites.Site) {
	select {
	case <-w.update:
	default:
	}
	w.update <- s
}

// Budget is the site's request allowance, shared by every request the
// worker makes.
func (w *Worker) Budget() *fetch.Budget { return w.budget }

// Run makes one request at a time until ctx ends. Pacing is not done here:
// every request (and every redirect hop) waits on the site's Budget inside
// the transport.
func (w *Worker) Run(ctx context.Context) {
	ctx = fetch.WithBudget(ctx, w.budget)
	for ctx.Err() == nil {
		select {
		case u := <-w.update:
			if u.RPM != w.site.RPM {
				slog.Info("site rpm changed", "site", w.site.Domain, "old", w.site.RPM, "new", u.RPM)
				w.budget.SetRPM(u.RPM)
			}
			if u.CrawlDelay != w.site.CrawlDelay {
				slog.Info("site crawl delay changed", "site", w.site.Domain, "old", w.site.CrawlDelay, "new", u.CrawlDelay)
				w.budget.SetCrawlDelay(crawlDelay(u))
			}
			w.site = u
		default:
		}
		// Cooling off after a challenge: send nothing, keep reporting stats
		// (the budget would block a request until the cool-off ends anyway).
		if until := w.budget.CoolingUntil(); time.Until(until) > 0 {
			w.maybeStats()
			select {
			case <-ctx.Done():
			case <-time.After(min(time.Until(until), 5*time.Second)):
			}
			continue
		}
		w.step(ctx)
		w.maybeStats()
		if w.cfg.Offline && len(w.queue) == 0 && len(w.backlog) == 0 {
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}
}

// step spends exactly one request. The homepage gets every other request
// while new articles wait: finding a link is what sets the discovery time,
// fetching the article only fills in the details. With nothing new waiting,
// the baseline backlog (articles already on the homepage at the start, so
// the run reports something at once) gets the requests the homepage can
// spare: every other one in setup, every third in steady state.
func (w *Worker) step(ctx context.Context) {
	if len(w.queue) > 0 {
		w.idle = 0
		if !w.lastHome {
			w.lastHome = true
			w.pollHome(ctx)
			return
		}
		w.lastHome = false
		w.fetchArticle(ctx, pop(&w.queue))
		return
	}
	every := 3
	if w.budget.Phase(time.Now()) == "setup" {
		every = 2
	}
	if w.idle++; len(w.backlog) > 0 && w.idle >= every {
		w.idle = 0
		w.lastHome = false
		w.fetchArticle(ctx, pop(&w.backlog))
		return
	}
	w.lastHome = true
	w.pollHome(ctx)
}

// pop takes the last item: the one nearest the top of the homepage.
func pop(q *[]pending) pending {
	p := (*q)[len(*q)-1]
	*q = (*q)[:len(*q)-1]
	return p
}

func (w *Worker) pollHome(ctx context.Context) {
	home := w.home
	resp, err := w.cfg.Transport.Get(fetch.WithKind(ctx, "home"), home)
	if ctx.Err() != nil {
		return
	}
	now := time.Now()
	if !w.lastPoll.IsZero() {
		gap := now.Sub(w.lastPoll).Seconds()
		if w.pollInterval == 0 {
			w.pollInterval = gap
		} else {
			w.pollInterval = 0.8*w.pollInterval + 0.2*gap
		}
	}
	w.lastPoll = now
	// Also on failed polls: a site stuck behind a bot wall finds nothing either.
	defer func() { w.checkStale(now); w.updateHealth(now) }()
	if _, challenged := w.observe(resp, err, true, now); challenged {
		w.homeErrs++
		w.homeProblem = "challenged" // the health reason comes from the streak (see health)
		return
	}
	if err != nil || resp.Status != 200 {
		w.homeErrs++
	}
	if err != nil {
		if !w.homeOK {
			w.tries++
			c := homeCandidates(w.site.Domain)
			w.home = c[w.tries%len(c)]
			w.homeProblem = "homepage unreachable"
			slog.Warn("homepage unreachable, trying next address", "site", w.site.Domain, "failed", home, "err", err, "next", w.home)
			return
		}
		w.homeProblem = "homepage unreachable"
		slog.Warn("homepage", "site", w.site.Domain, "err", err)
		return
	}
	// Poll the redirect target from now on, whatever it answered: every hop
	// costs budget (zaobao: 301, then a 202 bot challenge, on every poll).
	if resp.FinalURL != home {
		if u, err := url.Parse(resp.FinalURL); err == nil && page.SameSite(u, w.site.Domain) {
			slog.Info("homepage redirects, polling target", "site", w.site.Domain, "from", home, "to", resp.FinalURL)
			w.home = resp.FinalURL
		}
	}
	if resp.Status != 200 {
		w.homeProblem = fmt.Sprintf("homepage status %d", resp.Status)
		slog.Warn("homepage", "site", w.site.Domain, "status", resp.Status)
		return
	}
	w.homeOK = true
	w.homeErrs = 0
	baseline := w.polls == 0
	w.polls++
	links := page.ArticleLinks(resp.FinalURL, w.site.Domain, resp.Body, resp.Header.Get("Content-Type"))
	w.homeProblem = ""
	if len(links) == 0 {
		w.homeProblem = "no article links on homepage"
	}
	if len(links) == 0 && now.Sub(w.lastEmptyErr) >= emptyErrEvery {
		w.lastEmptyErr = now
		slog.Error("no article links on homepage", "site", w.site.Domain, "url", resp.FinalURL,
			"bytes", len(resp.Body), "links", len(page.Links(resp.FinalURL, resp.Body, resp.Header.Get("Content-Type"))))
	}
	found := 0
	// Links near the top of a homepage tend to be newest; queue them last
	// so they are fetched first.
	for i := len(links) - 1; i >= 0; i-- {
		u := links[i].URL
		if w.seen[u] {
			continue
		}
		w.seen[u] = true
		if w.cfg.Blocklist.Blocked(u) {
			w.blocked++
			continue
		}
		if w.learn.Skip(u, links[i].Text) {
			w.skip(u)
			continue
		}
		found++
		p := pending{url: u, anchor: links[i].Text, source: home, baseline: baseline, discoveredAt: now}
		if baseline {
			w.backlog = append(w.backlog, p)
			continue
		}
		w.queue = append(w.queue, p)
		w.newLinks++
		slog.Info("new article", "site", w.site.Domain, "url", u)
	}
	if found > 0 && w.cfg.Snapshot != nil {
		if err := w.cfg.Snapshot(resp); err != nil {
			slog.Warn("snapshot", "site", w.site.Domain, "err", err)
		}
	}
	if found > 0 {
		w.lastNewLink = now
	}
	if baseline {
		slog.Info("baseline", "site", w.site.Domain, "links", len(links), "articles", found)
	}
}

// checkStale logs an error when homepage polls (failed ones included) have
// shown no new article link for longer than staleAfter: either the site is quiet or,
// far more likely, links are being missed (classifier, JS-only page, bot
// wall). Repeats every staleAfter while it lasts.
func (w *Worker) checkStale(now time.Time) {
	if w.lastNewLink.IsZero() {
		w.lastNewLink = now // baseline found nothing: the empty-homepage error covers it; start the clock
	}
	limit := staleAfter(w.site.P10)
	if now.Sub(w.lastNewLink) < limit || now.Sub(w.lastStaleErr) < limit {
		return
	}
	w.lastStaleErr = now
	slog.Error("no new articles", "site", w.site.Domain, "url", w.home,
		"since", w.lastNewLink.UTC().Format(time.RFC3339), "minutes", int(now.Sub(w.lastNewLink).Minutes()),
		"p10_per_hour", w.site.P10, "seen_urls", len(w.seen))
}

func (w *Worker) fetchArticle(ctx context.Context, p pending) {
	r := Record{RunID: w.cfg.RunID, Site: w.site.Domain, URL: p.url, Source: p.source, Baseline: p.baseline, DiscoveredAt: p.discoveredAt}
	if w.cfg.Blocklist.Blocked(p.url) {
		return // queued before the blocklist changed: spend nothing on it
	}
	if w.learn.Skip(p.url, p.anchor) {
		w.skip(p.url) // queued before its template was learned
		return
	}
	resp, err := w.cfg.Transport.Get(fetch.WithKind(ctx, "article"), p.url)
	if errors.Is(err, fetch.ErrNotCached) || ctx.Err() != nil {
		return // offline run: never prefetched; or shutting down
	}
	if why, challenged := w.observe(resp, err, false, time.Now()); challenged {
		w.updateHealth(time.Now()) // a challenged article fetch puts the whole site on hold
		// The page was a wall, not the article: try again after the cool-off,
		// unless it keeps happening for this URL.
		if p.challenged++; p.challenged < maxChallenged {
			w.queue = append([]pending{p}, w.queue...)
		} else {
			slog.Warn("article skipped after repeated challenges", "site", w.site.Domain, "url", p.url, "why", why)
		}
		return
	}
	if err != nil {
		r.Error = err.Error()
	} else {
		r.FetchedAt, r.Status = resp.FetchedAt, resp.Status
		if resp.Status == 200 {
			r.Article = page.ParseArticle(resp.Body, resp.Header.Get("Content-Type"))
			r.Template = page.Template(p.url)
			r.Kind, r.Props = w.learn.Classify(p.url, r.Article, page.Evidence{Anchor: p.anchor, URLDated: measure.URLDated(p.url)})
		}
	}
	w.resolvePublished(&r)
	w.derive(&r)
	w.classes[r.Class]++
	w.cfg.Emit(r)
}

// skipWarnShare is the share of a site's links that, once skipped by the
// Learner, is worth a warning: skipping is meant to stay rare.
const skipWarnShare = 0.15

// skip counts a link the Learner chose not to fetch.
func (w *Worker) skip(u string) {
	w.skipped++
	slog.Debug("link skipped: its URL template shows no articles", "site", w.site.Domain, "url", u, "template", page.Template(u))
	if share := float64(w.skipped) / float64(len(w.seen)); !w.skipWarned && w.skipped >= 20 && share > skipWarnShare {
		w.skipWarned = true
		slog.Warn("many links skipped as non-articles", "site", w.site.Domain, "skipped", w.skipped, "seen", len(w.seen),
			"blocked_templates", w.learn.BlockedTemplates())
	}
}

// resolvePublished sets r's publish time from the page's dates and URL
// (rules: measure.ResolvePublished). There is always one: without a usable
// date it is the fetch time, and that is logged as an error.
func (w *Worker) resolvePublished(r *Record) {
	fetched := r.FetchedAt
	if fetched.IsZero() {
		fetched = time.Now() // the fetch failed: the attempt's time
	}
	p, why := measure.ResolvePublished(r.Dates, r.Locale, r.URL, fetched, w.site)
	r.Published, r.PublishedAt, r.PublishedSource, r.PublishedDay, r.PublishedZone = p.Raw, p.At, p.Source, p.Day, p.Zone
	if !p.Real() {
		if r.Error != "" || r.Status != 200 {
			why = fmt.Sprintf("fetch failed (status %d %s)", r.Status, r.Error)
		}
		slog.Error("no publish time, using fetch time", "site", w.site.Domain, "url", r.URL, "why", why)
	}
}

// derive fills in the measured fields of r (rules: internal/measure).
func (w *Worker) derive(r *Record) {
	class, delay := measure.Classify(measure.Published{At: r.PublishedAt, Source: r.PublishedSource, Day: r.PublishedDay}, r.DiscoveredAt, w.cfg.RunStart)
	if r.Baseline {
		class = measure.ClassStartup // old by definition, whatever its date says
	}
	r.Class = class
	if class == measure.ClassNew {
		d := delay.Seconds()
		r.DelayS = &d
	}
	r.HasPublished = r.PublishedSource != "" && r.PublishedSource != measure.SrcFetched
	r.HasCanonical = r.Canonical != ""
	for k := range r.Social {
		if strings.HasPrefix(k, "og:") {
			r.HasOG = true
			break
		}
	}
}

// Health states (SiteStats.HealthState).
const (
	HealthOK        = "ok"        // proven: loads, shows article links, finds new ones
	HealthStarting  = "starting"  // loads and shows article links, but no new article yet: unproven
	HealthUnhealthy = "unhealthy" // a check failed; the reason says which
)

// observe checks a response for a challenge (bot wall, rate limit). On one
// it puts the whole site in a cool-off (exponential per consecutive
// challenge, Retry-After honoured); a good answer ends the streak.
func (w *Worker) observe(resp *fetch.Response, err error, home bool, now time.Time) (string, bool) {
	if err != nil {
		return "", false
	}
	why, challenged := fetch.Challenge(resp, home)
	if !challenged {
		if w.strikes > 0 && resp.Status == 200 {
			slog.Info("challenge cleared", "site", w.site.Domain, "after", w.strikes)
			w.strikes = 0
		}
		return "", false
	}
	w.strikes++
	d := backoff(w.strikes)
	if ra := min(fetch.RetryAfter(resp, now), retryAfterMax); ra > d {
		d = ra
	}
	w.budget.CoolOff(now.Add(d))
	w.challengeWhy, w.coolFor = why, d
	slog.Warn("challenged, backing off", "site", w.site.Domain, "url", resp.URL, "why", why,
		"strikes", w.strikes, "for", d.String())
	return why, true
}

// health is the worker's verdict. A site that is challenging us (bot wall,
// rate limit: see observe) is unhealthy until it answers 200 again, whatever
// else holds. Otherwise OK means all of:
//   - the last homepage poll answered 200 (not an error, block or challenge),
//   - that page showed at least one article link,
//   - a new article link (one not there at the start) has been found, the
//     latest within staleAfter, so a page that loads but never changes, or
//     whose links we fail to recognise, is never ok.
//
// Before the first new link the worker is only starting; past staleAfter
// without one it is unhealthy. Only OK counts as healthy.
func (w *Worker) health(now time.Time) (state, reason string) {
	if w.strikes > 0 {
		return HealthUnhealthy, fmt.Sprintf("challenged (%s), backing off %s, %d in a row", w.challengeWhy, w.coolFor, w.strikes)
	}
	if w.homeProblem != "" {
		return HealthUnhealthy, w.homeProblem
	}
	if since := now.Sub(w.lastNewLink); !w.lastNewLink.IsZero() && since >= staleAfter(w.site.P10) {
		return HealthUnhealthy, fmt.Sprintf("no new articles for %d min", int(since.Minutes()))
	}
	if w.newLinks == 0 {
		return HealthStarting, "homepage ok, waiting for the first new article"
	}
	return HealthOK, "ok"
}

// updateHealth recomputes health and logs when the verdict changes.
func (w *Worker) updateHealth(now time.Time) {
	state, reason := w.health(now)
	changed := state != w.healthState || stripDigits(reason) != stripDigits(w.healthReason) // "for 31 min" → "for 32 min" is no change
	w.healthState, w.healthReason = state, reason
	if !changed {
		return
	}
	switch state {
	case HealthOK:
		slog.Info("worker healthy", "site", w.site.Domain)
	case HealthStarting:
		slog.Info("worker starting", "site", w.site.Domain, "reason", reason)
	default:
		slog.Warn("worker unhealthy", "site", w.site.Domain, "reason", reason)
	}
}

func stripDigits(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return -1
		}
		return r
	}, s)
}

// maybeStats sends a SiteStats snapshot if StatsEvery has passed.
func (w *Worker) maybeStats() {
	every := w.cfg.StatsEvery
	if every == 0 {
		every = 30 * time.Second
	}
	if w.cfg.Stats == nil || time.Since(w.lastStats) < every {
		return
	}
	now := time.Now()
	w.lastStats = now
	s := SiteStats{
		Time:              now,
		RunID:             w.cfg.RunID,
		Site:              w.site.Domain,
		Phase:             w.budget.Phase(now),
		RPMLimit:          w.budget.RPM(),
		BudgetUsed:        w.budget.Used(),
		RequestsLastMin:   w.budget.LastMinute(now),
		QueueLen:          len(w.queue),
		BacklogLen:        len(w.backlog),
		SeenURLs:          len(w.seen),
		HomePolls:         w.polls,
		NewLinks:          w.newLinks,
		BlockedLinks:      w.blocked,
		SkippedLinks:      w.skipped,
		BlockedTemplates:  w.learn.BlockedTemplates(),
		HomePollIntervalS: w.pollInterval,
		HomeErrorsInRow:   w.homeErrs,
		ChallengesInRow:   w.strikes,
		BackoffS:          max(0, w.budget.CoolingUntil().Sub(now).Seconds()),
		Healthy:           w.healthState == HealthOK,
		HealthState:       w.healthState,
		HealthReason:      w.healthReason,
		HomeURL:           w.home,
		ArticlesNew:       w.classes[measure.ClassNew],
		ArticlesResurf:    w.classes[measure.ClassResurfaced],
		ArticlesUnknown:   w.classes[measure.ClassUnknown],
		ArticlesFuture:    w.classes[measure.ClassFuture],
		ArticlesStartup:   w.classes[measure.ClassStartup],
	}
	allowed := float64(s.RPMLimit)
	if s.Phase == "setup" {
		allowed = 60
	}
	if allowed > 0 {
		s.BudgetUtilPct = 100 * float64(s.RequestsLastMin) / allowed
	}
	w.cfg.Stats(s)
}

// homeCandidates are the addresses tried, in order, until one answers. Some
// sites only serve on www, or only over plain HTTP (ce.cn: the bare host
// times out, https://www. redirects to http://www.).
func homeCandidates(domain string) []string {
	return []string{
		"https://" + domain + "/",
		"https://www." + domain + "/",
		"http://www." + domain + "/",
		"http://" + domain + "/",
	}
}
