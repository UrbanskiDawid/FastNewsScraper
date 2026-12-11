# News discovery crawler

Finds new articles on a list of news sites as soon as they are published,
within each site's request budget, and emits each one parsed: canonical URL
(the page's canonical, else `og:url`, else the final URL), discovery time,
publish and modify time, title, description, Open Graph (with `article:*`)
and Twitter tags, and main text. It starts from nothing but the domain names in
`sites.yaml`, and learns per site where new articles show up first and where
to spend each request. It measures its own delay and coverage while it runs.

- **Field reference and how every number is computed:** [METRICS.md](METRICS.md)
- **Task:** [task.md](task.md)

## Running it

```sh
deploy/deploy.sh                 # copy to the server, build, (re)start: continues from data/
```

Locally: `go run ./cmd/crawler -sites sites.yaml -data data`. The dashboards are in OpenObserve
(`127.0.0.1:5080` on the server, through an SSH tunnel): *Crawler · Workers*,
*Crawler · Overview*, *Crawler · Site*, and *Crawler · Reference* (each site against Google News). Every panel is shown in [METRICS.md](METRICS.md#dashboards).

![Crawler · Workers dashboard: 16 of 19 workers healthy, 2,469 new articles, 20,379 requests, report latency p50 6.4 min](docs/img/dash-workers.png)
*Crawler · Workers on the live run (11 Dec 2026, last 3 h): 16 of 19 sites healthy,
2,469 new articles, report latency p50 of 6.4 min (queue wait 42 s, polling delay
6 s), and every site at 100 % of its request budget. The three UNHEALTHY rows name
the failed check (here: no new article within the expected gap). The queue panels
and *Where the latency goes* show where the rest of the latency sits: bbc.com is
the outlier, with 340 articles queued, the oldest waiting 215 min.*

## Architecture

```
sites.yaml ──(reloaded every 5 s)──► one Worker per site ──► Transport (HTTP) ──► the site
                                       │  sources: home, feeds,       ▲
                                       │  sitemaps                    │ every round trip waits on
                                       │  scheduler: next request     │ the site's Budget first
                                       │  Learner: is it an article?  │ (redirects, errors included)
                                       ▼
            articles.jsonl · requests.jsonl · stats.jsonl · sources.jsonl · state/<site>.json
                                       │
                                       └──► OpenObserve streams ──► dashboards
```

| package | role |
|---|---|
| `cmd/crawler` | loads and watches `sites.yaml`, starts/stops/updates workers, continues from the data directory |
| `internal/crawl` | the per-site worker: discovery (`discover.go`), sources and scheduler (`source.go`), the article/not-article Learner (`learn.go`), persisted state (`state.go`) |
| `internal/fetch` | the only way out to the network: the budget (`budget.go`), redirects one hop at a time, the request log, challenge and rate-limit detection |
| `internal/page` | parsing: links, feeds and sitemaps, article metadata and dates, main text, URL templates, is-it-an-article |
| `internal/measure` | the measurement rules shared by the crawler and the dashboards: publish time, article class, late |
| `cmd/provision` | dashboards as code |
| `cmd/refwatch`, `internal/refsrc` | evaluation only: compares each site with Google News, never contacts a crawled site |

**One worker per site, one request at a time.** A site's budget is a few
requests a minute, so concurrency within a site buys nothing. What matters is
choosing *which* request to send next. Each worker owns its state, so nothing is
locked. Sites are independent of one another, which is what makes scaling out
simple (see below).

## What happens when a site is added

Add a line to `sites.yaml`: `{ domain, rpm, p10?, p90? }`. Within 5 s the
watcher starts a worker for it. Everything else is automatic:

1. **First request: the homepage.** Its article links become the baseline at
   once, so discovery starts in the first seconds. If the bare domain does not
   answer, `www.` and `http://` are tried. Redirects are followed and then polled
   directly.
   Before it, the very first request of a site is `robots.txt`: its
   `Crawl-delay` (for `User-agent: *`, capped at 600 s) becomes the site's
   minimum gap between requests in every phase, setup included, and is kept in
   the state so a restart applies it at once (zaobao: 10 s). Each discovery
   round re-reads it, so a changed value is followed.
2. **Discovery** takes one request in three while candidates wait (`discover.go`):
   - feeds in `<head>` and feed links on the page, including pages that list feeds
   - `robots.txt` → sitemaps → news and today's children of sitemap indexes
   - common feed and sitemap paths
   - the same on the site's other hosts the homepage links to (robots.txt and
     common paths of `biz.chosun.com`, `money.udn.com`, `jogja.antaranews.com`),
     three new hosts a round, most-linked first

   A candidate is kept if it lists fresh same-site articles. Discovery runs
   again every 30 min, so a new day's sitemap is picked up.
3. **Learning:** every source keeps how many new links it shows (`rate`), how
   often it shows them *first* (`first_share`) and by how much (`lead`). The
   scheduler moves polls to the source that shows articles first.
4. **Article pages** are fetched, parsed, classified, and emitted.
   - The **Learner** judges every page by properties every article has (JSON-LD
     or `og:type` article, headline title, dated byline, …).
   - Once 5 pages of a URL template were all non-articles, it stops fetching that
     template, but still probes 1 in 20 in case that changes.

Removing a site stops its worker. Changing `rpm` applies in place.

![Log: source found events with site, kind, origin, items and URL](docs/img/logs-sources-found.png)
*Sources the crawler found by itself in the first seconds of its first run (10 Dec
2026, 17:35), from nothing but the domain: feeds from `<link rel=alternate>` tags,
homepage links, feed directories and guessed paths, sitemaps from `robots.txt` and
sitemap indexes (`crawler_logs`, `msg = 'source found'`, oldest first; `origin` says
how each was found).*

![chosun.com sources: the news sitemap is BEST with 1,412 first finds and 74 % of the budget](docs/img/site-chosun-sources.png)
*What it learned on chosun.com: the news sitemap shows new articles first (1,412
first finds against 25 for the homepage), so the scheduler gives it 74 % of the
budget. The homepage and the category sitemaps keep only exploration polls
(2–5 % each).*

![chosun.com: budget share by source over 3 hours](docs/img/site-chosun-budget-share.png)
*The same split over time: the news sitemap holds roughly 45–85 % of chosun.com's
budget, every other source stays under 10 %.*

## Using the budget

- **Hard limit, enforced in one place.** Every round trip, including redirect
  hops, failures and robots.txt, calls `Budget.Wait` inside the transport. A
  request without a budget is refused (`ErrNoBudget`). The rules:
  - setup (the first 10 min of the run): ≥ 1 s between requests
  - after setup: ≥ 60/rpm s between requests, and at most rpm requests in any
    60 s window (setup traffic counts, so the first steady minute is throttled:
    conservative on purpose)
  - all subdomains share one budget
- **Always spent.** An unused request is time in which a new article could have
  been found. When nothing better is waiting, the request goes to the most
  promising source.
- **Where it goes**, per request:
  - one in three goes to discovery while candidates wait;
  - otherwise, while new articles wait to be fetched, polls and article fetches
    alternate (a poll sets the discovery time, a fetch only fills in the details);
  - polls go to the source with the highest
    `rate × time since its last poll × first_share × (1 + lead/10 min)`;
  - about 15% goes to exploration polls of the losing sources, so a source that
    starts winning is noticed.
- **Cheap requests:** feeds and sitemaps are polled with `If-None-Match` /
  `If-Modified-Since`.
- **Challenges** (429/503, WAF or Cloudflare pages) put the whole site in a
  cool-off: 30 s, doubling to 15 min, honouring `Retry-After`.
- **Proof:** `requests.jsonl` (and the `crawler_requests` stream) logs every
  request with its grant time, so spacing and the 60 s window can be re-checked.

![Budget and health per site: requests stay within rpm × 180 min, ok % 98–100](docs/img/overview-budget.png)
*Over 3 h every site stayed within its allowance of rpm × 180 min (3 rpm → 535
requests of 540, 10 rpm → 1,794 of 1,800, 30 rpm → 5,359 of 5,400) and never
went over, with 98–100 % of answers OK. The columns show where the budget went:
homepage, feeds and sitemaps, discovery, article fetches and redirect hops, then
the response time (p50, p95).*

![Log: challenged, backing off and challenge cleared events](docs/img/logs-backoff.png)
*Backoff in practice (last 24 h): cnnbrasil.com.br answered 403 on the homepage, the
site cooled off for 30 s, then 1 min on the second strike, and resumed on the first
good answer. udn.com and mediapart.fr hit a Cloudflare challenge, youm7.com a 503;
each cooled off for 30 s.*

## Measuring itself

| question | measure | where |
|---|---|---|
| how fast? | **report latency** = reported − published (article fetched and delivered), for articles published after the run started (p50/p90 per site); its discovery part **delay** = discovered − published, and **queue wait** = reported − discovered | `report_delay_s`, `delay_s`, `queue_wait_s`, dashboards; every part of it (site lag, poll gap, queue, budget wait, fetch, processing) in [LATENCY.md](LATENCY.md) |
| how fast *could* it be? | each new article's delay split into **poll gap** (time since the finding source's previous answer: the most our polling added) and **site lag** (the rest: the least the site took to list it). Poll gap ≈ delay: budget-bound; site lag ≫ poll gap: the source is slow, find a faster one | `poll_gap_s`, `site_lag_s`; `home_poll_interval_s`, sources `budget_share_pct` |
| how complete? | **late %** (found > 30 min after publication); for coverage, see the reference row below | `late` (`crawler_articles`) |
| against an outside reference? | per site against **Google News**: **found %** (of the articles it listed, the share we reported too) and **lead** (median minutes we reported them before it listed them) | `crawler_ref_stats`, *Crawler · Reference* |
| does it only count new articles? | each article is classed `new` / `resurfaced` / `startup` / `future` / `unknown` from a publish time resolved from JSON-LD, meta, `<time>`, URL and text, with the time zone inferred from the page, locale or TLD | `class`, `published_source`, `published_zone` |
| within budget? | every request logged with its grant time | `requests.jsonl`, `crawler_requests` |

The delay depends on the publish time the site itself writes, which can be
wrong. `future` catches times in the future (a time-zone bug or a scheduled
post) and keeps them out of the delay figures. `published_zone` shows which
zone guess was used. Both are explained in METRICS.md.

![Discovery per site: new articles and report latency p50/p90 per site](docs/img/overview-discovery.png)
*Discovery per site over 3 h: new articles and their report latency. The p50 is
1–10 min on most sites; bbc.com (868 min) and hurriyet.com.tr (154 min) are the slow
ones, and *Where the latency goes* shows which part. Nearly every article has a
publish time (80–100 %), so the latency can be measured.*

## Visibility

- **Per site, every 30 s:**
  - health: ok / starting / unhealthy, with the reason (challenged, homepage
    status, no article links, no new articles for N min)
  - budget utilisation, queue and backlog
  - best source
- **Per source:** state, first share, lead and lag, firsts and seconds, new per
  hour, budget share, 304 %. *Best source changed* is logged. This is the
  visible "moved to the faster source" event.
- **Per request and per article:** the full records, with errors.
- **Alarms (ERROR):**
  - no article links on a 200 homepage
  - no new article for 3× the expected gap at the site's p10 volume
  - no publish time on an article

![Log: live new article events with site, source and URL](docs/img/logs-new-articles.png)
*The live feed: one `new article` line per discovery, with the site, the source
(`source_url`) that showed it first and the article URL (last 15 min).*

## A continuous run

The task judges one continuous run that is improved in place. A deploy
restarts the process but not the run:
- `data/start.json` keeps its start; an empty `data/` starts over.
- Each worker reloads `state/<site>.json`. That file holds everything it
  learned: seen URLs and which sources showed them, sources and their
  statistics, Learner verdicts, discovery progress, and queues.
- The budget's last minute is rebuilt from `requests.jsonl`, so a restart can
  neither re-baseline nor get a second 1 req/s setup phase, nor burst past the
  limit.

State comes only from the run's own requests, as the rules require.

## Direction and trade-offs

**Chosen**
- **Go, standard library first.** The work is many long-lived, I/O-bound loops
  with careful timing: goroutines and `time` fit that. The result is a single
  static binary, and the only dependencies are `x/net/html` and `yaml`.
- **The budget inside the transport, not in the caller.** No code path can send
  an uncounted request, redirects included.
- **Discovery = first sighting of the URL.** Fetching the article comes after
  and does not change the discovery time, so article fetches never delay polls.
- **A learned scheduler over fixed intervals.** Rate × staleness × first share
  spends polls where new articles are waiting *and* appear first.
- **OpenObserve plus JSONL.** Every record is in a file in the data directory
  (the source of truth, replayable offline) and in OpenObserve for SQL
  dashboards. Dashboards are code (`cmd/provision`), so they survive redeploys.

**Tried and dropped**
- *Homepage-only polling at a fixed interval* was the first version that
  discovered anything. Multi-source discovery replaced it: feeds and sitemaps
  carry publish times and often show articles before the homepage.
- *Section pages as sources* (up to 4 menu links per site that showed links
  the homepage did not). They were kept in menu order, so the slots went to
  sub-sections, live-TV and seasonal pages (haberturk kept `/ekonomi`,
  `/ekonomi/altin`, `/ekonomi/borsa`, `/canliyayin`, never `/gundem`). They took
  up to 83 % of a site's budget for 10 % of first finds. An article on a section
  also appears in the site's feed or sitemap, so dropping sections costs a little
  speed, not coverage, on every site that has one.
  **Decision: dropped for lack of time.** Picking sections well (rank them by
  links the homepage lacks, skip sub-sections, replace ones that stop finding
  articles, keep them only for sites with no feed or sitemap) is the better
  design, but it did not fit the time available. Sites with neither (ce.cn,
  hurriyet.com.tr, eastmoney.com at the time) can now miss articles that never
  reach their homepage.
- *Speeding up or slowing down per source (×0.7 / ×1.3)* was replaced by the
  expected-gain scheduler, which always uses the full budget.
- *A hand-written URL blocklist* (eastmoney quote and data pages) came first.
  It was removed: the Learner learns the same thing from fetched pages, with
  no site rules.
- *A Prometheus `/metrics` and `/status` page* were planned. They were replaced by
  OpenObserve streams, so logs, requests, articles and stats live in one queryable
  place.

**Next, with more time**
- **Stop fetching startup articles in steady state.** They never count, yet in
  steady state they take one request in three until the backlog is drained.
  They should be fetched in setup only, or capped.
- **Write a `discovered` record at discovery time.** Links still queued at
  shutdown then still count toward delay and coverage.
- **Count hidden retries.** Go's HTTP client silently retries a GET when a
  reused connection drops. An `httptrace` hook would count those attempts
  against the budget.
- **Learn per-hour rates** (time of day), and expire old URLs from the state
  files.

## From 20 sites to 100,000

- Sites share nothing, so they shard by hash of the domain across crawler
  nodes. Each node runs its workers, budgets and state for its shard.
- A goroutine per site is cheap: about 100k parked goroutines fit on one large
  machine. The limits are sockets and parse CPU, so article fetching and parsing
  move to a stateless pool behind a queue. Polling and scheduling stay with the
  site's owner node, because the budget and the learned state must have one
  writer.
- State moves from JSON files to a key-value store, with seen sets as Bloom
  filters plus a recent exact window. JSONL plus OpenObserve becomes a log
  pipeline (Kafka → columnar store).
- Discovery is already automatic per domain. What does not scale is a person
  looking at dashboards, so health becomes alerts on `unhealthy`, coverage
  drops and budget-bound sites.

## The site list and the budget

> TODO: fill in from the dashboards on the live run: per site, the measured
> delay p50/p90, the best source's poll interval, coverage, and late %.

**Budget asks.** Article fetches share the poll budget, because the parsed
article is required output. At the appendix's p90 volumes, fetching every
article takes this share of each site's limit (p90 ÷ 60 ÷ rpm):

| site | rpm | p90/h | share for article fetches |
|---|---|---|---|
| chosun.com | 10 | 237 | 40% |
| sina.com.cn | 30 | 625 | 35% |
| indiatimes.com | 15 | 271 | 30% |
| cnnbrasil.com.br | 2 | 35 | 29% |
| udn.com, eastmoney.com | 5, 3 | 79, 47 | 26% |

On busy hours, that share comes straight out of polling, which raises the
delay floor. The proposal is either a separate allowance for article fetches,
for example 1× the expected article rate, or more rpm for the sites where the
measured delay p50 sits at the poll-interval floor.
> TODO: name those sites, with measured numbers.

**Site list.**
- *ce.cn, newindianexpress.com, zaobao.com.sg* have a p10 of 0 articles/hour.
  In a short window they give too few new articles to measure delay or
  coverage. Keep them for breadth, but don't judge on them.
- *zaobao.com.sg* sits behind an AWS WAF that challenges bursts. It is a good
  test of backoff, a poor one of speed.
- *eastmoney.com* is mostly market-data pages that look like articles. It is a
  good test of the article classifier.
- *chosun.com* renders article text in the browser (Arc XP JSON). It is a good
  test of text extraction.
- **Missing:** a site that publishes mainly through a news sitemap or WebSub
  (push) would test sources other than polling.

## What I'd change in the exercise

- **Give a ground truth for a sample** (the true publish times and the full
  article list of a few sites). Delay and coverage could then be checked
  against something other than the site's own, sometimes wrong, timestamps.
- **Budget polling and article fetching separately**, or say explicitly that
  they share one budget. They have different purposes, and sharing makes busy
  sites slower to discover.
- **Allow a run to be restarted** for code changes, with its state and budget
  window carried over (as built here). Then "one continuous run" and "improve
  in place" do not pull against each other.
