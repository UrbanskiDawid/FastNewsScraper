package crawl

import (
	"context"
	"log/slog"
	"time"

	"exa-crawler/internal/fetch"
	"exa-crawler/internal/page"
)

// maxRobotsDelay caps a robots.txt Crawl-delay: a broken value must not
// stall a site for good.
const maxRobotsDelay = 600.0

// robotsTriesMax is how many challenged first reads of robots.txt are tried
// before the worker goes on without it (a later discovery round reads it
// again).
const robotsTriesMax = 3

// readRobots is the worker's first request: robots.txt, so its Crawl-delay
// paces everything after it, setup included. The result is kept in the
// state, so a restarted process applies it without asking again.
func (w *Worker) readRobots(ctx context.Context) {
	u := "https://" + w.site.Domain + "/robots.txt"
	resp, err := w.cfg.Transport.Get(fetch.WithKind(ctx, "discover"), u)
	if ctx.Err() != nil {
		return
	}
	now := time.Now()
	if _, challenged := w.observe(resp, err, false, now); challenged {
		w.updateHealth(now)
		w.robotsTries++
		if w.robotsTries < robotsTriesMax {
			return // retried after the cool-off
		}
	}
	w.robotsRead = true
	if d := w.disc; d != nil {
		d.robots = u
		d.tried[page.Key(u)] = true
		if resp != nil && resp.FinalURL != "" {
			d.tried[page.Key(resp.FinalURL)] = true
		}
	}
	if err != nil || resp.Status != 200 {
		status := 0
		if resp != nil {
			status = resp.Status
		}
		slog.Info("robots.txt not read, no crawl delay", "site", w.site.Domain, "url", u, "status", status, "err", err)
		return
	}
	w.handleRobots(resp.Body, true)
}

// handleRobots applies a robots.txt body: its Sitemap lines become
// discovery candidates and, with applyDelay (the site's own robots.txt, not
// a subdomain's), its Crawl-delay goes to the budget.
func (w *Worker) handleRobots(body []byte, applyDelay bool) {
	maps, delay := page.ParseRobots(body)
	if d := w.disc; d != nil {
		for _, m := range maps {
			if w.onSite(m) {
				d.add(candidate{url: m, kind: candSitemap, origin: "robots", prio: sitemapPrio(m)})
			}
		}
	}
	if !applyDelay {
		return
	}
	if delay > maxRobotsDelay {
		slog.Warn("robots.txt crawl delay capped", "site", w.site.Domain, "seconds", delay, "cap", maxRobotsDelay)
		delay = maxRobotsDelay
	}
	if delay < 0 {
		delay = 0
	}
	old := w.robotsDelay
	w.setRobotsDelay(delay)
	if w.robotsDelay != old || !w.robotsLogged {
		w.robotsLogged = true
		slog.Info("robots.txt crawl delay", "site", w.site.Domain, "seconds", delay, "applied", true)
	}
}

// setRobotsDelay sets the Crawl-delay (seconds) and the budget's minimum gap.
func (w *Worker) setRobotsDelay(seconds float64) {
	w.robotsDelay = time.Duration(seconds * float64(time.Second))
	w.budget.SetCrawlDelay(w.robotsDelay)
}
