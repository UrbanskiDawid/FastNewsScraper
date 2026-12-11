# Metrics

What the crawler measures, where each number comes from and how to read the
dashboards. The goal (see DESIGN.md) decides what matters: **find new articles
as fast as possible, miss as few as possible, and use each site's request budget
fully without ever going over it.**

Every record is written twice: to a JSONL file in the data directory
(`data/`) and to an OpenObserve stream (org `default`). The rules
that turn raw records into numbers live in one place, `internal/measure`, and
are shared by the crawler and the dashboards.

**A restart continues the run**: `start.json` keeps the start time, and each
worker reloads what it learned from `state/<site>.json` (see *Run continuity*
below). Only an empty data directory starts over with a new baseline. Dashboards
select data by their time range.

## Streams

### `crawler_requests` — one row per request on the wire (`requests.jsonl`)
Written by the HTTP transport for every round trip, **redirect hops included**.
This is the budget audit: each row is one request counted against the site.

| field | type | meaning |
|---|---|---|
| `time` | time | when the site's budget granted the request; spacing is measured from this |
| `site` | string | site (registrable domain; covers its subdomains) |
| `kind` | string | source polls: `home`, `feed`, `sitemap` (`section` in data from before section pages were dropped); `discover` (probing a candidate source: robots.txt, a feed or sitemap path); `article` (article fetch) |
| `hop` | int | 0 = the URL asked for; 1, 2… = redirect hops |
| `phase` | string | `setup` (first 10 min, 1 req/s) or `steady` (site's rpm) |
| `rpm_limit` | int | the site's steady-state limit at the time |
| `url` | string | URL of this hop |
| `status` | int | HTTP status; absent = network error or timeout (shown as 0). `304` = a feed or sitemap polled with `If-None-Match` / `If-Modified-Since` had not changed (counts as ok) |
| `bytes`, `ms` | int | body size; time from grant to body read |
| `error` | string | transport error |

### `crawler_articles` — one row per fetched article (`articles.jsonl`)
Written after a newly discovered article page has been fetched and parsed.
Startup articles (on the homepage at the first poll, `baseline: true`) are
fetched too, with requests nothing new needs, and reported with
`class: startup`: every site shows data within minutes, and they never count.

| field | type | meaning |
|---|---|---|
| `site`, `url` | string | |
| `source` | string | the source (homepage, feed or sitemap) that showed the link **first** |
| `source_kind` | string | its kind: `home`, `feed`, `sitemap` (`section` before section pages were dropped) |
| `source_title` | string | the title that source gave the link: link text, feed item title, sitemap `news:title` |
| `discovered_at` | time | **when the link was first seen**: the discovery time |
| `fetched_at`, `status`, `error` | | the article fetch |
| `final_url` | string | the article's address after redirects (status 200) |
| `canonical` | string | the article's canonical URL, **set on every parsed article** (see *Canonical URL* below) |
| `canonical_source` | string | where `canonical` came from: `link` (`<link rel="canonical">`), `og` (`og:url`), `jsonld` (JSON-LD `mainEntityOfPage`) or `final` (`final_url`, tracking parameters removed) |
| `title`, `description` | string | from `<head>` |
| `headline` | string | text of the page's first `<h1>` |
| `published`, `modified` | string | publish/modify time exactly as the page (or URL) writes it |
| `modified_at` | time | resolved last modification time (see *Modification time* below); absent when the page gives none |
| `modified_source`, `modified_zone` | string | where `modified_at` came from (`jsonld`, `meta`, `time`); where its zone came from when the value had none (`page`, `tz`, `locale`, `tld`) |
| `published_source` | string | where `published_at` came from (see *Publish time* below): `jsonld`, `meta`, `feed` (the time the feed or sitemap gave for the link, used when the page's own structured data has none), `time_pub`, `url`, `time`, `text`, `url_day`, `modified`, or `fetched` = fallback |
| `published_zone` | string | set when the value had no zone: where the zone came from (`page`, `tz`, `locale`, `tld`) |
| `social_*` | string | Open Graph (`og:*` and its `article:*` properties: `article:section`, `article:tag`, `article:author`, …) and Twitter card (`twitter:*`) tags, the first value of each (`social_og_title`, `social_article_section`, …) |
| `social_multi_*` | []string | every distinct value, in page order, of a tag the page gives more than once with different values (`social_multi_article_tag`, `social_multi_og_image`) |
| `class` | string | `new`, `resurfaced`, `unknown` or `future` (below) |
| `published_at` | time | resolved publish time; **always set**: the fetch time when nothing usable was found (`published_source: fetched`) |
| `delay_s` | float | `discovered_at − published_at` in seconds, **`new` only**: the discovery part of the report latency |
| `reported_at` | time | when the record was emitted: the article page fetched and parsed, the article delivered. Every record (added 2026-12-11) |
| `report_delay_s` | float | `reported_at − published_at` in seconds, **`new` only**: **the headline number**, publication → report. `= delay_s + queue_wait_s` |
| `queue_wait_s` | float | `reported_at − discovered_at`: waiting in the article fetch queue plus the fetch. `new` only |
| `dequeued_at` | time | when the worker took the article off the fetch queue (last attempt). Every record from 2026-12-11 on; see LATENCY.md for every part below |
| `queue_s` | float | `dequeued_at − discovered_at`: waiting for a turn (other articles, source polls, challenge cool-offs) |
| `budget_wait_s` | float | the article fetch held by the site's budget, every redirect hop summed |
| `fetch_s` | float | `fetched_at − dequeued_at − budget_wait_s`: on the wire, redirect hops included |
| `process_s` | float | `reported_at − fetched_at`: our processing. For new articles `queue_wait_s = queue_s + budget_wait_s + fetch_s + process_s` exactly |
| `parse_ms` | float | one HTML pass: title, description, canonical, social tags (Open Graph, Twitter) and every date candidate (one pass, so timed together) |
| `text_ms`, `classify_ms`, `published_ms`, `dedupe_ms` | float | main text extraction; article / not-article classification; choosing the publish time from the candidates (the timestamp); duplicate check |
| `hops` | int | redirect hops of the article fetch |
| `source_prev_seen` | time | the finding source's previous good answer (links, or 304 unchanged), which did not list the link yet: the link appeared after it. Absent for the first answer after the source's baseline (and for links found just after a deploy that predates this field) |
| `poll_gap_s` | float | `discovered_at − source_prev_seen`: **the most our polling can have added** to the delay (about half of it on average). `new` only, when `source_prev_seen` is set (see *Discovery delay*) |
| `site_lag_s` | float | `delay_s − poll_gap_s`, at least 0: **the least the site took** to list the article on that source after publishing it. Same conditions |
| `has_published` | bool | a real publish time was found, not the fallback |
| `text` | string | main article text, paragraphs separated by a blank line (see *Main text* below); absent when the page shows none |
| `late` | bool | `new` and found more than 30 min after publication (`measure.LateAfter`): a coverage signal |
| `kind` | string | `article` or `not_article`: the page judged by the article properties below; absent when the fetch failed |
| `duplicate_of` | string | class `duplicate` only: the URL the article was first fetched under |

**Where the latency goes.** For a new article
`report_delay_s = site_lag_s + poll_gap_s + queue_s + budget_wait_s + fetch_s + process_s` (articles found on a source's first read have no `poll_gap_s` and are not split).
Each part, how it is measured, whose it is and what lowers it: **LATENCY.md**. Dashboards: *Where the latency goes* (Overview, Workers, Site), *Latest new articles* (Site), *Our processing per stage* (Overview).

### `crawler_site_stats` — one snapshot per site every 30 s (`stats.jsonl`)
State that individual requests and articles cannot show.

| field | type | meaning |
|---|---|---|
| `time`, `site`, `phase`, `rpm_limit` | | |
| `budget_used_total` | int | requests granted since the run started |
| `budget_util_pct` | float | requests granted in the last 60 s ÷ allowed per minute × 100; allowed = 60 in setup, `rpm_limit` in steady state |
| `queue_len` | int | articles discovered but not fetched yet (backlog) |
| `queue_oldest_s` | float | seconds the oldest queued new article has waited since discovery (0 = empty). Rising with `queue_len` = starvation, an early warning before the latency shows it |
| `home_poll_interval_s` | float | seconds between homepage polls (moving average, weight 0.2 on the newest) |
| `healthy` | bool | `health_state == ok` |
| `health_state` | string | `ok`: last homepage poll answered **200**, that page had **≥ 1 article link**, and **new article links** are being found (at least one since the start, the latest within the `no new articles` window). `starting`: the page loads with article links but nothing new has appeared since the run began, so not proven yet (never counted healthy; becomes `unhealthy` after the window). `unhealthy`: a check failed |
| `health_reason` | string | `ok`; `homepage ok, waiting for the first new article` (starting); or the failed check: `challenged (status 202 challenge page), backing off 2m0s, 3 in a row` (checked first: any challenge on the homepage **or an article** makes the worker unhealthy until the site answers 200 again), `homepage unreachable`, `homepage status 202`, `no article links on homepage`, `no new articles for N min`, `no homepage poll yet` |
| `sources_active`, `sources_total` | int | sources the worker polls by score / has found (dropped ones are only re-checked now and then) |
| `best_source`, `best_source_kind` | string | the source it counts on now: highest `rate_per_h × first_share` among those polled ≥ 3 times; empty while learning |
| `discover_probes` | int | requests spent probing candidate sources since the start |

### `crawler_source_stats` — one snapshot per source every 30 s (`sources.jsonl`)
What the worker has learned about each of a site's sources: the numbers its
scheduler acts on (see *Sources and the scheduler* below).

| field | type | meaning |
|---|---|---|
| `time`, `site` | | |
| `kind`, `url` | string | `home`, `feed` or `sitemap`; its address (after redirects) |
| `origin` | string | how it was found: `domain`, `link-alternate` (`<head>` of the homepage), `homepage-link`, `feed-directory`, `robots`, `sitemap-index`, `guess` |
| `state` | string | `active` (scheduled by score); `dropped` (5 failures in a row; re-checked at 6× the exploration interval, back on the first good answer); `retired` (no first find in 3 h while the site's other sources found ≥ 10 new articles, or its slot given to a sitemap; re-checked at 6× the exploration interval, back only when it shows an article first; not counted against the 8 feed/sitemap slots) |
| `best` | bool | it is the site's `best_source` now |
| `polls` | int | polls since it was found |
| `budget_share_pct` | float | its polls ÷ all the site's requests in the last 10 min |
| `errors`, `errors_in_row` | int | failed polls: in total / in a row |
| `not_modified_pct` | float | polls answered 304 |
| `items` | int | links on its last good response |
| `new_total` | int | links it showed **before any other source** (after its baseline) |
| `seconds` | int | links it showed **after** another source already had them |
| `first_share` | float | `(firsts + 1) / (firsts + seconds + 2)` over decayed counts (3 h memory): 0.5 = no data, → 1 always first, → 0 always trailing |
| `rate_per_h` | float | links new to this source per hour, first or not (decayed, 1 h memory) |
| `lead_s` | float | when first: seconds until the runner-up showed it (moving average) |
| `lag_s` | float | when not first: seconds after the first source (moving average) |

`lead_s` and `lag_s` are gaps between **sightings**, so they include the
slower source's poll interval: a homepage polled every 5 min trails a feed
polled every 15 s by up to 5 min even if the site updates both at once. That
is the point: they measure how much later *we* would see an article through
that source at the polls the budget allows.

### `crawler_ref_stats` — Google News comparison, one row per site every 5 min (`data/ref/stats.jsonl`)
Written by **refwatch** (see *Reference comparison* below). Every field is set on every row.

| field | type | meaning |
|---|---|---|
| `time`, `site` | | snapshot time; the site |
| `items` | int | Google News articles first listed in the window (6 h to 30 min ago), published during the run |
| `found` | int | of those, the ones we reported too |
| `found_pct` | float | `found ÷ items × 100` |
| `lead_n` | int | found articles whose Google News listing time is known (not on a first poll) |
| `lead_p50_min` | float | median of (Google News first listed it − we reported it), minutes; **positive = we were faster**. 0 when `lead_n` < 10 (shown blank) |

A site with fewer than 10 Google News articles in the window gets no row.
`data/ref/gnews.jsonl` keeps every Google News item with its first sighting
(`site`, `url`, `title`, `seen_at`, `published_at`, `baseline`).
`data/ref/missed.jsonl` (rewritten every snapshot) lists the window's Google
News items we have no match for, same fields: where to look when found % is low.
`refwatch_logs`: refwatch's log.

### `crawler_logs` — every log line
`level`, `msg` and one field per log attribute (`site`, `err`, `status`, `url`, …).
Shown in the *Warnings, errors and health changes* panel (Crawler · Site).

Sources are logged as `source found` (INFO: `kind`, `url`, `origin`, `items`), `source retired` (INFO, with `reason`), `source dropped` /
`source back` (INFO, with `reason`), `robots.txt crawl delay` (INFO: `seconds`, `applied=true`; logged on the first read and on every change) and
`best source changed` (INFO: `from`, `to`, `kind`, `first_share`, `rate_per_h`, `lead_s`): the
visible "switched to the faster source" event. `new article` lines carry `source` (kind) and `source_url`.

Health changes are logged as `worker starting` (INFO, page ok but nothing new yet), `worker healthy` (INFO) and `worker unhealthy` (WARN, with `reason`).

![Log: source found events](docs/img/logs-sources-found.png)
*`source found`: the sources each worker found on its own (kind, `origin` = how it was found, items on the first read). Shown: the first ones of the first run, oldest first.*

![Log: new article events](docs/img/logs-new-articles.png)
*`new article`: one line per discovery (last 15 min), with `source_url` = the source that showed it first.*

Backoff: a response is a **challenge** when it is 429 or 503, carries
`cf-mitigated: challenge` or `x-amzn-waf-action`, or is a 202/403 that is a
challenge page (AWS WAF / Cloudflare / captcha markers) or comes from the
homepage. The whole site then **cools off**: no request for 30 s, doubling per
consecutive challenge up to 15 min (a longer `Retry-After` is honoured, up to
30 min); the first 200 ends it. Logged as `challenged, backing off` (WARN:
`why`, `strikes`, `for`) and `challenge cleared` (INFO). An article that hits a
challenge twice is skipped. A site's robots.txt `Crawl-delay`
(read as its first request, re-read each discovery round, kept in the state) is a
minimum gap between requests in every phase, setup included. There is no
hand-set delay in sites.yaml.

![Log: challenged, backing off and challenge cleared](docs/img/logs-backoff.png)
*Challenges over 24 h (35 events): each one cools the site off (30 s, then 1 min on the second strike, as for cnnbrasil.com.br) and the first 200 clears it. `why` names the trigger: a Cloudflare challenge, a 403 on the homepage or a 503.*

"No articles" alarms (`level=ERROR`), both meaning a site is being missed:
- `no article links on homepage`: a 200 homepage had no link that looks like an article
  (fields `url`, `bytes`, `links` = all links on the page). At most every 10 min per site.
- `no new articles`: no new article link for 3× the expected gap at the site's p10 volume
  (min 30 min; 3 h when p10 is 0), counting failed polls too. Fields `since`, `minutes`,
  `p10_per_hour`, `seen_urls`. Repeats at that interval while it lasts.

## Derived metrics

### Article class (`internal/measure.Classify`)
Only articles **published while the run is going** count (task rule).

| class | rule | counts? |
|---|---|---|
| `new` | `published_at ≥ run start` | yes |
| `resurfaced` | `published_at < run start` — an old article that appeared on the homepage after our baseline (homepages rotate older stories in and out) | no |
| `future` | `published_at > discovered_at + 10 min` — impossible; the page's time is wrong (time-zone bug or scheduled post). The 10 min tolerate clock skew | no, excluded from delay |
| `startup` | on the homepage at the first poll of the run (`baseline: true`), whatever its date | **no**: reported only so each site shows data from the start |
| `duplicate` | an article already fetched under another URL: a redirect alias, a query variant or an edited slug (see *One article, one record*) | **no** |
| `unknown` | no real publish time (`published_source: fetched`), only today's date, or only a `modified` time after the run start | can't tell |

### Publish time (`internal/measure.ResolvePublished`)
The page parser (`internal/page`) collects every date the page offers; the
first candidate that yields a sane time wins, in this order:

1. `jsonld`: schema.org `datePublished` / `uploadDate` / `dateCreated` (anywhere in the page)
2. `meta`: any `<meta>` whose name says publish (`article:published_time`, `og:published_time`,
   `pubdate`, `publishdate`, `ownpage:published_date`, `cXenseParse:publishtime`, `dc.date`, …)
3. `time_pub`: `<time itemprop="datePublished">` / `<time pubdate>`
4. `url`: a full `yyyymmddhhmmss` stamp in the URL (eastmoney `caifuhao`)
5. `time`: any other `<time datetime>`
6. `text`: a date with a time of day in the page text, first 5: numeric (`2026年12月10日 16:30`,
   `2026-12-10 16:21`) or English (`Dec 10, 2026, 12:01 IST`, `10 December 2026 4:05 PM GMT+8`).
   Zone abbreviations are checked against the site's zone first, so IST / CST mean the site's
   own zone (India or Ireland, China or US Central); otherwise a table of common abbreviations
7. `url_day`: a day in the URL (`/2026/12/10/`, `/2026/Dec/10/`, `t20261210`): only used when at least a day old
8. `modified`: a last-modified time (an upper bound)

Formats: RFC 3339 / ISO 8601 with a zone, RFC 1123, Unix seconds/ms, and
zoneless `YYYY-MM-DD hh:mm[:ss]` (also `/`, `.` and `年月日`). **Zoneless
times get their zone from, in order** (`published_zone` records which):
`page` = the offset of another zoned time on the same page; `tz` = sites.yaml
override; `locale` = the region of `og:locale` / `<html lang>` (`zh_CN` →
Asia/Shanghai, `pt-BR` → America/Sao_Paulo, or a one-country language like
`ko`); `tld` = the country-code TLD. With none of these the value is skipped. A candidate later than fetch time + 10 min is a zone bug
(youm7 labels Cairo time `Z`) and is skipped.

When nothing is usable, `published_at` is the fetch time, `published_source`
is `fetched`, the class is `unknown`, and an ERROR is logged:
`no publish time, using fetch time` (fields `site`, `url`, `why`: how many
dates the page had and which were rejected and why).

### Sources and the scheduler (`internal/crawl/source.go`, `discover.go`)
A site is watched through several **sources**, found by the worker itself from
nothing but the domain:
0. `robots.txt` (first request of the run): its `Crawl-delay` paces the site, its
   `Sitemap:` lines are queued as candidates.
1. The homepage (next request; its links are the startup baseline).
2. Candidates, probed one request in three while any wait (request `kind:
   discover`), in this order: feeds in the homepage `<head>` (`link rel=alternate`);
   `robots.txt` (its `Sitemap:` lines); feed links in the page (and the feeds
   listed on a page of feeds); the sitemaps named in robots.txt (an index is
   expanded to at most 3 children: news ones, then those named after today,
   then the most recently modified); common paths (`/rss`, `/feed`, `/rss.xml`,
   `/feed.xml`, `/sitemap.xml`, `/news-sitemap.xml`, `/sitemap_news.xml`).
3. A candidate is kept when it lists same-site articles: a feed or sitemap
   with at least one item dated in the last 48 h (or undated; an undated
   sitemap over 2000 URLs is an archive and is refused). Caps: 8 feeds and
   sitemaps; 40 probes in the first round, 8 in each later round.
4. Every 30 min in steady state a new round re-reads robots.txt, the sitemap
   indexes and the homepage's links, so a new day's sitemap is picked up.
5. Other hosts of the site: each round also queues the robots.txt and common
   paths of up to 3 not yet tried hosts the homepage links to (most article
   links first, then most links), so news kept on subdomains (`biz.chosun.com`,
   `money.udn.com`, regional `*.antaranews.com`) is found too. Their sitemaps
   and feeds take the same 8 slots; their `Crawl-delay` is not applied.

A source's first good response is its **baseline**: those links existed
before we watched it and are only marked seen (a feed item dated after the run
start is still new). After that, every link is attributed: the first source to
show it gets a *first* (and, when the runner-up shows it, its `lead_s`); later
sources get a *second* and a `lag_s`. Links are compared by `page.Key`: no
scheme, no `www.`, no tracking parameters (`utm_*`, `at_*`, …), so the feed's
`…?at_medium=RSS` and the homepage's plain link are the same article.

**Which source gets the next poll** (`Worker.pick`): a source whose
exploration interval has passed goes first (`max(5 min, sources ÷ (0.15 ×
rpm) min)`, about 15 % of the budget; new sources are polled 3 times early to
learn); otherwise the active source with the highest

`rate_per_h × hours since its last poll × first_share × (1 + min(lead_s, 600)/600)`,

× 1.2 when it mostly answers 304. `rate_per_h` is the site's p10 volume shared
out evenly until a source has 6 polls. So polls go where new articles are most
likely waiting *and* show up first; a source that always trails keeps only its
exploration polls, and wins polls back if the site changes. Article fetches
and the startup backlog share the budget with polls as before.

### Report latency
What counts is how soon after the site publishes an article the crawler
delivers it: `report_delay_s = reported_at − published_at`, `new` articles
only, added 2026-12-11. It has three parts, each with its own fix:

    report_delay_s = site lag + poll gap + queue wait
                     └──── delay_s ────┘
    site lag     the site lists the article late        → a faster source
    poll gap     time since the source's previous poll  → more budget on it
    queue wait   URL found → article reported            → fetch queue order / budget

Records written before 2026-12-11 ~03:00 UTC have no `report_delay_s`.

### Discovery delay
`delay_s = discovered_at − published_at`, for `new` articles only, reported as
p50 / p90 (`approx_percentile_cont`). Small negatives (a few seconds) are clock
skew between the site and us.

Its floor is the **poll interval of the best source**: we cannot see an
article sooner than the next poll after it appears. If a site's delay p50 is
close to the interval between polls of its `best_source` (60 ÷ rpm ÷ its
`budget_share_pct`), the site is budget-bound and more budget would lower the
delay. That is the case to make when asking for more budget. Delay per source
kind: *New articles by source kind*.

**Our part and the site's part.** Every `new` article carries the split
(`poll_gap_s`, `site_lag_s`, added 2026-12-11). Poll N of a source lists a
link that its previous good answer (N−1, `source_prev_seen`) did not, so the
link appeared between the two:

    delay_s = poll_gap_s + site_lag_s
    poll_gap_s = discovered_at − source_prev_seen   ← at most this is ours
    site_lag_s = the rest (≥ 0)                      ← at least this is the site's

The previous answer is the previous *good* one: a failed poll shows nothing,
so it does not narrow the window; a 304 does (the source was unchanged then).
When the article was published inside the gap, `site_lag_s` is 0 and the
whole delay is attributed to polling, an upper bound.

How to read it, per site (*Report latency per site*, p50 of each):
- **site lag ≫ poll gap**: the source lists articles late. More budget will
  not help; a faster source will.
- **poll gap ≈ delay**: the site is budget-bound; more budget, or more of it
  on the best source, lowers the delay.

### Budget
- **Utilisation** = `budget_util_pct` (above). In steady state it should stay
  close to 100 %: the budget is a limit, not something to save, and every unused
  request is time a new article could have been found. Persistently below ~90 %
  means wasted budget.
- **Compliance**: the transport enforces it (≥ 1 s between requests in setup;
  ≥ 60/rpm s and at most `rpm` requests in any 60 s window after). Every grant
  is in `requests.jsonl`, so it can be re-checked independently.
- **Where it goes**: requests by `kind` and `hop > 0`. Redirect hops are pure
  waste; the worker polls the redirect target after the first poll, so they
  should stop after the first minute.

### Health
- **ok %** = share of requests with status 200. Low values mean blocked
  (403), challenged (202 + bot page) or timing out (status 0).
- **Latency** p50 / p95 of `ms`.
- **Backlog** `queue_len`: growing means article fetches cannot keep up with
  discoveries; the discovery time is unaffected, only the parsed fields arrive
  later.

### Coverage
How many of a site's new articles do we find at all? Two signals:

1. **Against Google News**: see *Reference
   comparison* below. This is the coverage measure.
2. **Late finds** (`late`, *late %*). A new article found more than 30 min after
   its publish time (`measure.LateAfter`) was either shown late by every
   source we watch or missed on the one that showed it. It depends on the
   page's publish time being right.

### Reference comparison (`cmd/refwatch`, `internal/refsrc`)
Everything above measures the crawler against itself and the site's own
timestamps. **refwatch** compares it with **Google News**, which lists each
site's articles independently of our sources, on two values per site:

- **found %**: of the articles Google News listed for the site, the share we
  reported too. Low = we miss articles it has, or it covers parts of the site
  we do not crawl (indiatimes: Times of India, Economic Times).
- **lead**: median of (Google News first listed it − we reported it), in
  minutes, on those shared articles. Positive = we were faster.

How:
- **Polling:** `site:<site> when:1h` in the site's own edition (`zh-TW` for
  udn, …), each site every 5 min, 3 s between requests. The time an item was
  first listed is the first poll that showed it (±5 min). Items on a site's
  first poll after a (re)start were listed at an unknown time: they count for
  found %, not for the lead.
- **It never touches a crawled site.** The HTTP client lets requests through
  to `news.google.com` only (a test checks every site in sites.yaml is
  refused). It reads `articles.jsonl` and writes only `data/ref/`. Nothing
  goes back to the crawler.
- **Cleaning Google News:** items of other sites, titles repeated within one
  answer (sina's comment pages) and titles that are not headlines
  (`page.Headline`: topic pages such as "FRANJA DE GAZA") are dropped; the
  ` - Publisher` suffix is cut. Templated pages are left out of the window:
  titles ending in the same 3 words as ≥ 5 of the site's items in it ("X vs
  Y: League One stats & head-to-head", "… - Saat Kaçta Başlıyor? - TV
  Rehberi", "Gold Price Today in …"). Not applied to titles in scripts
  written without spaces (Chinese, Japanese, Thai): there the shared words
  are section names of real articles (`| 政治 | 要聞` on udn).
- **Matching** by title: NFKC, lower case, letters and digits only, tried
  whole and cut at the first and the last separator (` - BBC News`,
  `标题|标签_新浪新闻`), at least 8 characters. Our side is indexed under its
  `<title>`, `og:title`, `twitter:title`, `headline` (`<h1>`), `source_title`
  (sitemap `news:title`, feed title) and URL: Google News often shows the
  `<h1>` or the headline as first published while the page's `<title>` has
  been edited (bbc, udn).
- **Window:** Google News items first listed between 6 h and 30 min ago,
  published after the run start. The 30 min give us time to report an
  article Google News had first. Each snapshot is recomputed from scratch, so
  a late match counts in the next one. Sites with < 10 items are left out;
  the lead needs ≥ 10 matched articles.

Limits: Google News returns at most 100 items per search, so on the busiest
sites (sina, udn, antaranews) it lists a sample, not everything. Titles that
the site and Google News write differently do not match (found % is then a
lower bound).

### Metadata coverage
Share of fetched articles with a real publish time (`has_published`).
Articles without a zoned publish time cannot be measured for delay.

### Main text (`internal/page/text.go`)
No rule is specific to a site. Page chrome is removed first: nav, header,
footer, aside, forms, and elements whose class or id names comments, related
links, sharing, ads and so on. The container is then chosen in this order: the
`itemprop="articleBody"` element; else the `<article>` with the most paragraph
text; else the element that collects the most paragraph text (readability
scoring: each paragraph scores its parent fully and its grandparent half,
discounted by link density). Each block of text in the container becomes a
paragraph, and blocks that are mostly link text are dropped. Pages rendered in
the browser (chosun.com: Arc XP) carry their text only in a JSON blob; when
the HTML gives too little, the long prose strings under
`articleBody`/`content`/`text`/`body` keys in the page's scripts are used.

### Run continuity
The task judges one continuous run that is improved in place. A restart
(deploy, crash) therefore continues the run:
- `data/start.json` holds the start time. The setup phase stays the first 10 min **of the run**: a restart
  never gets a new 1 req/s phase.
- Each worker writes `state/<site>.json` every 30 s and when it stops: the URLs
  seen (with which sources showed them), every source and what was learned
  about it (rates, first share, lead, validators), the Learner's verdicts,
  discovery progress, the article queue and backlog, and the cool-off. A
  restarted worker does not baseline again: links that appeared while it was
  down are new.
- Budget: the restarted process reads the last minute of
  `requests.jsonl` and seeds each site's rolling window with it, then waits a
  full interval (60/rpm s) before the first request, which covers a request
  in flight when the old process died.
- Logged as `run continued` and `state restored` (per site: `seen`, `sources`,
  `queue`, `backlog`). An unreadable state file is logged
  (`state not loaded, starting fresh`) and that site starts over.

## Dashboards

Defined in `cmd/provision/dashboards.go`, created or updated by title on every
deploy (the `provision` service in `docker-compose.yml`). Edits made in the UI
are overwritten on the next deploy; put changes in the code. Default range: the
last 3 hours; refresh every 60 s.

**Latency is the headline metric.** On the dashboards, *report latency* means
publication → report (`report_delay_s`, `new` articles; see *Report latency*),
always shown in **minutes** with one decimal. Every board opens with it: as
tiles (p50, and the crawler's own parts: *Queue wait p50 (s)*, the median
`queue_wait_s`, and *Polling delay p50 (s)*, the median `poll_gap_s`), as a
per-site number with the full split (*Report latency per site*) and as a
per-site plot (*Report latency p50 per site*, 5-min buckets, log scale).
p90 and late % are in the per-site tables: a few articles a site lists hours
late (old stories moved onto the homepage, a sitemap found late) dominate them,
while the median and the polling delay show how fast the crawler is.
HTTP round-trip time is called *response time* (`ms`) so the two are not confused.

**Crawler · Workers** (newest run only, refresh 30 s): start here
- Tiles: healthy workers · workers running · new articles discovered · startup
  articles (not new) · requests sent · report latency p50 (min) · queue wait p50 (s) · polling delay p50 (s).
- *Report latency per site*: new articles, report latency p50 / p90 (min), late %, poll gap p50, site lag p50 and queue wait p50 (min, see *Report latency*);
  worst site first · *Report latency p50 per site (min)*: one line per site, log scale.
- *Articles queued now* · *Oldest queued article now (min)*: new articles found but not fetched yet,
  and how long the longest one has waited. A steady climb = fetches falling behind.
- *Where the latency goes, per site (avg min)* (stacked bars) and *Where the latency goes, per site* (table with
  the share of each part and the biggest part): see LATENCY.md.
- *Workers*: one row per site: health (OK / STARTING / UNHEALTHY / STOPPED) and reason, phase,
  rpm limit, requests sent, budget % (last 2 min), new articles, report latency p50 (min),
  polling delay p50 (s), startup (not new), queue now, oldest queued (min).
- *Article queue per site* · *Oldest queued article per site (min)*: the same queue numbers over time, one line per site.
- *Articles reported, by class* (10-min buckets) · *Requests sent per minute*.

![Crawler · Workers](docs/img/dash-workers.png)

Screenshots in this section are from the live run on 11 Dec 2026, last 3 h, in
OpenObserve's dark theme (times are Asia/Singapore). Tables are shown in the panel's
full-screen view so that every row is visible.

**Crawler · Overview** (all sites)
- Health: tile *Healthy workers (now)*, table *Worker health (now)* (health + reason per site), chart *Healthy workers over time*.
- Tiles: new articles · report latency p50 (min) · queue wait p50 (s) · polling delay p50 (s) · requests · non-200 %.
- *Report latency per site* and *Report latency p50 per site (min)*: as on Workers.
- *Discovery per site*: new / resurfaced / unknown / future, report latency p50/p90 (min), % with
  publish time. Read: lots of `resurfaced` and few `new` = the homepage rotates
  old stories; that is not discovery.
- *Where the latency goes, per site* (bars and table) and *Our processing per stage (ms)*: as described in LATENCY.md.
- *Best source per site (now)*: the source each site counts on, sources active / found, discovery requests.
- *Budget and health per site*: rpm limit, requests (homepage / feed, sitemap
  / discovery / article / redirect hops), ok % (200 or 304), response time. Sorted by ok %, worst first.
- *New articles per site* over time; *Budget utilisation %*; *Requests per
  minute*; *Non-200 responses* per site.

![Discovery per site](docs/img/overview-discovery.png)
![Best source per site (now)](docs/img/overview-best-source.png)
![Budget and health per site](docs/img/overview-budget.png)
![Healthy workers over time](docs/img/overview-health-over-time.png)

**Crawler · Site** (pick the site at the top)
- Tiles: report latency p50 (min) · polling delay p50 (s) · queue wait p50 (s) · new articles · report latency p90 (min).
- *Report latency (min)*: p50 / p90, 5-min buckets, log scale, full width.
- Health: *Health (now)* (OK / STARTING / UNHEALTHY / STOPPED + reason), *Healthy (1 = ok)* per minute; health changes are listed in *Warnings, errors and health changes*.
- *Sources (now)*: every source with kind, state, how it was found, first share, lead, lag,
  first / later finds, new/h, budget %, polls, 304 %; BEST marks the one it counts on.
- *New articles by source kind* (which kind found each first) · *Budget share by source* (the scheduler moving polls).
- *Requests per minute vs limit*: requests should sit on the limit line.
- *Requests by kind*, *Status codes*, *HTTP response time (ms)*.
- *Articles by class*.
- *Article backlog*, *Homepage poll interval*, *Budget utilisation %*.
- *Latest new articles* (report latency, discovery and queue wait in min) and *Warnings, errors and health changes*.

Shown for chosun.com:

![chosun.com: Sources (now)](docs/img/site-chosun-sources.png)
![chosun.com: New articles by source kind](docs/img/site-chosun-by-kind.png)
![chosun.com: Budget share by source](docs/img/site-chosun-budget-share.png)
![chosun.com: Report latency (min), p50/p90](docs/img/site-chosun-delay.png)

**Crawler · Reference**: one table, *Crawler vs Google News*: per site, found %, lead (min, + = we faster), and the counts behind them (Google News articles, matched). Newest snapshot per site inside the selected range, so the range does **not** set the period: every snapshot covers the articles Google News first listed 6 h to 30 min before it. Any range ≥ 5 min shows the current state; a range ending in the past shows the state at its end. The panel title and description say so.

![Crawler vs Google News](docs/img/reference-google-news.png)

## Known limits
- Zoneless publish times are read in a zone taken from the page, `tz`, the
  locale or the TLD (one zone per country); a wrong guess shifts that site's
  delays by the zone difference. Check `published_zone` when a site's delays look off.
- Discovery is measured on fetched articles. Links discovered but not fetched yet
  (`queue_len`) or never fetched (shutdown) are not in `crawler_articles`.
- Coverage is only as good as the reference: an article that neither we nor
  Google News list is invisible; late % partly covers it.
- State files grow with the URLs seen (every source's known links); nothing
  is expired yet. Expect a few MB per busy site per day.
- A link that appears on a source *during* its baseline fetch, and on no other
  source first, is taken as old unless the feed dates it after the run start.
- Starting over (an empty data directory) gives a new baseline, so its first minutes show
  `resurfaced` articles that the previous run had already seen.
- OpenObserve stamps rows with ingestion time (`_timestamp`), normally within
  1 s of the event; after an OpenObserve outage, retried rows carry the time they
  were finally delivered. The JSONL files keep the exact times.

## Is it an article?

A URL that looks like an article (`page.LooksLikeArticle`) is fetched, and the
page is then judged by properties every article has. No rule is specific to
a site (`internal/page/kind.go`):

| property | name | holds when |
|---|---|---|
| P1 declares itself an article | `declared` | JSON-LD `@type` is an article, video or audio type, `og:type` is `article*`/`video*`/`news`, or a publish time is given in JSON-LD, `<meta>` or `<time pubdate>` |
| P2 headline title | `title` | the `<title>` part not shared with other pages of the site reads as a headline: ≥ 4 words or ≥ 8 CJK characters |
| P3 headline `<h1>` | `h1` | the first `<h1>` reads as a headline |
| P4 dated | `dated` | a date in the byline just under the `<h1>`, or in the URL |
| P5 linked as a headline | `linked` | the link to it on the homepage reads as a headline |
| P6 body text | `text` | a block of ≥ 60 characters of text outside links (recorded only: nearly every page has one) |
| N1 a listing | `listing` | JSON-LD `CollectionPage`/`ProfilePage`/`ItemList`/`Person`/`Product`…, or `og:type` `profile`/`article:section`/… |

`kind` is `article` with P1, else with at least 2 of P2–P5 and no N1;
otherwise `not_article`.

The worker learns from verdicts per URL template. Once 5 fetched pages of a
template were all `not_article`, its other links are no longer fetched
(logged at debug level). The exceptions are links shown with a headline, and
one link in 20, which is fetched as a probe; a single `article` verdict
unblocks the template. Skipping more than 15% of a site's links logs a warning.
On the runs of 10 Dec 2026 it skipped 2% of links, all of them eastmoney quote and
app pages, and no article.

### Canonical URL (`page.PickCanonical`)
Every parsed article gets one. The first candidate that, resolved against the
page's final URL (relative and `//host/…` hrefs included), is an http(s) URL
other than a bare site root (a homepage canonical on an article is a site bug)
wins, fragment dropped:

1. `link`: `<link rel="canonical">` (`rel` may hold more tokens)
2. `og`: `og:url` (sina.com.cn and biobiochile.cl have no canonical tag)
3. `jsonld`: JSON-LD `mainEntityOfPage` (string or `{"@id": …}`; not `url`, which often names a logo)
4. `final`: the final URL itself, tracking parameters removed (eastmoney.com and ce.cn give none of the above)

A canonical on another site is kept: it is what the page declares. Only a
`link` canonical on the same site counts for *One article, one record*.

### Modification time (`internal/measure.ResolveModified`)
Every modified time on the page is a candidate: JSON-LD `dateModified`, a
`<meta>` whose name says modified (`article:modified_time`,
`og:updated_time`, `lastmod`, …) and `<time itemprop="dateModified">`. They
are tried in that order (structured data first, as for the publish time;
chosun, antaranews, indiatimes, cnnbrasil, newindianexpress and zaobao give
it only in JSON-LD), read like publish times (zoneless values in the same
zone, `modified_zone`), and skipped when only a day, later than fetch time +
10 min (youm7's meta labels Cairo time `Z`; its JSON-LD has the zone) or
earlier than the publish time − 10 min. The first that holds is
`modified_at`, written as found in `modified`. A modified time never counts as
a publish time unless nothing else is on the page (step 8 above, and the
class is then `unknown`).

## One article, one record

A site can show one article under several URLs: a redirect alias
(antaranews `/berita/<id>` → `/video/<id>`), a query the site adds for its own
tracking (udn `?from=…`, elmundo `?activate-overlay=true`) or a slug edited after
publication. After each fetch the worker records the article's identities (the
URL asked for, the redirect target, its same-site `<link rel="canonical">`). A later fetch that
lands on one of them is reported with class `duplicate` and never counted; a
canonical only merges when the titles agree too, so a site that gives every
page one canonical cannot fold articles together. A link whose key is already an
identity is skipped without a request, and so is a query variant on a URL
template where two variants have already proved to be their query-less article.
The identities are kept in the worker state, so this holds across restarts
(`internal/crawl/dedupe.go`).

## Discovery rules

- Candidates go in priority order: `<link rel=alternate>` feeds; robots.txt and
  sitemaps whose URL says `news` or `today`; feed links; other sitemaps and
  other hosts' robots.txt; common paths.
- A link counts as a feed link when a path segment names a feed (`/rss`,
  `/feeds/`, `SectionRss`, `top-stories-rss.xml`) or the query does
  (`?format=rss`); a word inside a hyphenated article slug does not.
- At most 8 feeds and sitemaps are kept, at most 5 of them feeds. A sitemap
  rejected because every slot is taken is offered again in a later round.
- Each later round re-reads at most 3 sitemap indexes: those that gave a kept
  source, then news ones, then the rest in turn.
- Every rejected candidate is logged at INFO: `candidate source failed`
  (status, error) or `candidate source rejected` (`reason`).
