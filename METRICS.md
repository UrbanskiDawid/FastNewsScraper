# Metrics

What the crawler measures, where each number comes from and how to read the
dashboards. The goal (see DESIGN.md) decides what matters: **find new articles
as fast as possible, miss as few as possible, and use each site's request budget
fully without ever going over it.**

Every record is written twice: to a JSONL file in the run directory
(`data/runs/<run_id>/`) and to an OpenObserve stream (org `default`). The rules
that turn raw records into numbers live in one place, `internal/measure`, and
are shared by the crawler, `cmd/report` and the dashboards.

`run_id` is the UTC start time of the run (`20261210-042550`), which is also the
run directory's name. Every restart is a new run with a new baseline; runs never
overlap in time, so a dashboard's time range also selects the run.

## Streams

### `crawler_requests` — one row per request on the wire (`requests.jsonl`)
Written by the HTTP transport for every round trip, **redirect hops included**.
This is the budget audit: each row is one request counted against the site.

| field | type | meaning |
|---|---|---|
| `time` | time | when the site's budget granted the request; spacing is measured from this |
| `run_id` | string | run |
| `site` | string | site (registrable domain; covers its subdomains) |
| `kind` | string | `home` (homepage poll) or `article` (article fetch) |
| `hop` | int | 0 = the URL asked for; 1, 2… = redirect hops |
| `phase` | string | `setup` (first 10 min, 1 req/s) or `steady` (site's rpm) |
| `rpm_limit` | int | the site's steady-state limit at the time |
| `url` | string | URL of this hop |
| `status` | int | HTTP status; absent = network error or timeout (shown as 0) |
| `bytes`, `ms` | int | body size; time from grant to body read |
| `error` | string | transport error |

### `crawler_articles` — one row per fetched article (`articles.jsonl`)
Written after a newly discovered article page has been fetched and parsed.
Startup articles (on the homepage at the first poll, `baseline: true`) are
fetched too, with requests nothing new needs, and reported with
`class: startup`: every site shows data within minutes, and they never count.

| field | type | meaning |
|---|---|---|
| `run_id`, `site`, `url` | string | |
| `source` | string | page the link was found on (homepage today) |
| `discovered_at` | time | **when the link was first seen**: the discovery time |
| `fetched_at`, `status`, `error` | | the article fetch |
| `canonical`, `title`, `description` | string | from `<head>` |
| `published`, `modified` | string | publish/modify time exactly as the page (or URL) writes it |
| `published_source` | string | where `published_at` came from (see *Publish time* below): `jsonld`, `meta`, `time_pub`, `url`, `time`, `text`, `url_day`, `modified`, or `fetched` = fallback |
| `published_zone` | string | set when the value had no zone: where the zone came from (`page`, `tz`, `locale`, `tld`) |
| `published_day` | bool | only the day is known (`url_day`, or a bare date); `published_at` is that day's start |
| `social_*` | string | Open Graph and Twitter card tags (`social_og_title`, …) |
| `class` | string | `new`, `resurfaced`, `unknown` or `future` (below) |
| `published_at` | time | resolved publish time; **always set**: the fetch time when nothing usable was found (`published_source: fetched`) |
| `delay_s` | float | `discovered_at − published_at` in seconds, **`new` only** |
| `has_published`, `has_canonical`, `has_og` | bool | metadata coverage (`has_published` = a real publish time, not the fallback) |
| `kind` | string | `article` or `not_article`: the page judged by the article properties below; absent when the fetch failed |
| `props` | []string | the article properties the page has (below) |
| `template` | string | the URL's shape: host and path, digit tokens as `#`, a word slug as `{slug}` (`quote.eastmoney.com/unify/r/#.#`) |

### `crawler_site_stats` — one snapshot per site every 30 s (`stats.jsonl`)
State that individual requests and articles cannot show.

| field | type | meaning |
|---|---|---|
| `time`, `run_id`, `site`, `phase`, `rpm_limit` | | |
| `budget_used_total` | int | requests granted since the run started |
| `requests_last_min` | int | requests granted in the last 60 s |
| `budget_util_pct` | float | `requests_last_min ÷ allowed per minute × 100`; allowed = 60 in setup, `rpm_limit` in steady state |
| `queue_len` | int | articles discovered but not fetched yet (backlog) |
| `seen_urls` | int | article URLs known, baseline included |
| `backlog_len` | int | startup articles not fetched yet |
| `home_polls` | int | successful homepage polls |
| `new_links_total` | int | article links found after the baseline |
| `blocked_links_total` | int | article-looking links skipped because they match `blocklist.txt` |
| `skipped_links_total` | int | article-looking links not fetched because every fetched page of their URL template was `not_article` (see "Is it an article?") |
| `blocked_templates` | int | URL templates currently blocked that way |
| `home_poll_interval_s` | float | seconds between homepage polls (moving average, weight 0.2 on the newest) |
| `home_errors_in_row` | int | consecutive failed homepage polls; 0 = healthy |
| `challenges_in_row` | int | consecutive challenge / rate-limit answers (see Backoff below); 0 = none |
| `backoff_s` | float | seconds left in the current cool-off; 0 = sending normally |
| `healthy` | bool | `health_state == ok` |
| `health_state` | string | `ok`: last homepage poll answered **200**, that page had **≥ 1 article link**, and **new article links** are being found (at least one since the start, the latest within the `no new articles` window). `starting`: the page loads with article links but nothing new has appeared since the run began, so not proven yet (never counted healthy; becomes `unhealthy` after the window). `unhealthy`: a check failed |
| `health_reason` | string | `ok`; `homepage ok, waiting for the first new article` (starting); or the failed check: `challenged (status 202 challenge page), backing off 2m0s, 3 in a row` (checked first: any challenge on the homepage **or an article** makes the worker unhealthy until the site answers 200 again), `homepage unreachable`, `homepage status 202`, `no article links on homepage`, `no new articles for N min`, `no homepage poll yet` |
| `home_url` | string | address being polled (after redirects / fallbacks) |
| `articles_new`, `articles_resurfaced`, `articles_unknown`, `articles_future`, `articles_startup` | int | running totals by class |

### `crawler_logs` — every log line
`level`, `msg` and one field per log attribute (`site`, `err`, `status`, `url`, …).
Shown in the "Warnings and errors" panel.

Health changes are logged as `worker starting` (INFO, page ok but nothing new yet), `worker healthy` (INFO) and `worker unhealthy` (WARN, with `reason`).

Backoff: a response is a **challenge** when it is 429 or 503, carries
`cf-mitigated: challenge` or `x-amzn-waf-action`, or is a 202/403 that is a
challenge page (AWS WAF / Cloudflare / captcha markers) or comes from the
homepage. The whole site then **cools off**: no request for 30 s, doubling per
consecutive challenge up to 15 min (a longer `Retry-After` is honoured, up to
30 min); the first 200 ends it. Logged as `challenged, backing off` (WARN:
`why`, `strikes`, `for`) and `challenge cleared` (INFO). An article that hits a
challenge twice is skipped. Per-site `crawl_delay` (sites.yaml, seconds) is a
minimum gap between requests in every phase, setup included.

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

### Discovery delay
`delay_s = discovered_at − published_at`, for `new` articles only, reported as
p50 / p90 (`approx_percentile_cont`). Small negatives (a few seconds) are clock
skew between the site and us.

Its floor is the **homepage poll interval**: we cannot see an article sooner
than the next poll after it appears. If a site's delay p50 is close to its
`home_poll_interval_s`, the site is budget-bound — more budget (or a faster
source such as a feed) would lower the delay. That is the case to make when
asking for more budget.

### Budget
- **Utilisation** = `budget_util_pct` (above). In steady state it should stay
  close to 100 %: the budget is a limit, not something to save, and every unused
  request is time a new article could have been found. Persistently below ~90 %
  means wasted budget.
- **Compliance**: the transport enforces it (≥ 1 s between requests in setup;
  ≥ 60/rpm s and at most `rpm` requests in any 60 s window after). `cmd/report`
  re-checks `requests.jsonl` independently (`budget` column).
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

### Metadata coverage
Share of fetched articles with a publish time (`has_published`), a canonical URL
and Open Graph tags. Articles without a zoned publish time cannot be measured
for delay.

## Dashboards

Defined in `cmd/provision/dashboards.go`, created or updated by title on every
deploy (the `provision` service in `docker-compose.yml`). Edits made in the UI
are overwritten on the next deploy; put changes in the code. Default range: the
last 3 hours; refresh every 60 s.

**Crawler · Workers** (newest run only, refresh 30 s): start here
- Tiles: healthy workers · workers running · new articles discovered · startup
  articles (not new) · requests sent · delay p50 (min).
- *Workers*: one row per site: health (OK / STARTING / UNHEALTHY / STOPPED) and reason, phase,
  rpm limit, requests sent, budget % (last 2 min), new articles, delay p50 (min),
  startup (not new).
- *Articles reported, by class* (10-min buckets) · *Requests sent per minute*.

**Crawler · Overview** (all sites)
- Health: tile *Healthy workers (now)*, table *Worker health (now)* (health + reason per site), chart *Healthy workers over time*.
- Tiles: new articles · delay p50 · requests · non-200 %.
- *Discovery per site*: new / resurfaced / unknown / future, delay p50/p90, % with
  publish time. Read: lots of `resurfaced` and few `new` = the homepage rotates
  old stories; that is not discovery.
- *Budget and health per site*: rpm limit, requests (homepage / article /
  redirect hops), ok %, latency. Sorted by ok %, worst first.
- *New articles per site* over time; *Budget utilisation %*; *Requests per
  minute*; *Non-200 responses* per site.

**Crawler · Site** (pick the site at the top)
- Health: *Health (now)* (OK / STARTING / UNHEALTHY / STOPPED + reason), *Healthy (1 = ok)* per minute; health changes are listed in *Warnings, errors and health changes*.
- *Requests per minute vs limit*: requests should sit on the limit line.
- *Requests by kind*, *Status codes*, *Latency*.
- *Articles by class*, *Discovery delay* p50/p90.
- *Article backlog*, *Homepage poll interval*, *Budget utilisation %*.
- *Latest new articles* (with delay) and *Warnings and errors*.

## Known limits
- Zoneless publish times are read in a zone taken from the page, `tz`, the
  locale or the TLD (one zone per country); a wrong guess shifts that site's
  delays by the zone difference. Check `published_zone` when a site's delays look off.
- Discovery is measured on fetched articles. Links discovered but not fetched yet
  (`queue_len`) or never fetched (shutdown) are not in `crawler_articles`.
- Coverage (articles we missed) is not measured yet: that needs a second,
  slower source (sitemaps, section pages) to compare against (DESIGN.md §7).
- A restart starts a new baseline, so its first minutes show `resurfaced`
  articles that the previous run had already seen.
- OpenObserve stamps rows with ingestion time (`_timestamp`), normally within
  1 s of the event; after an OpenObserve outage, retried rows carry the time they
  were finally delivered. The JSONL files keep the exact times.

## Is it an article?

A URL that looks like an article (`page.LooksLikeArticle`) is fetched, and the
page is then judged by properties every article has. No rule is specific to
a site (`internal/page/kind.go`):

| property | `props` | holds when |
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
(`skipped_links_total`). The exceptions are links shown with a headline, and
one link in 20, which is fetched as a probe; a single `article` verdict
unblocks the template. Skipping more than 15% of a site's links logs a warning.
`cmd/classeval` replays recorded runs through all of this offline. On the
runs of 10 Dec 2026 it skipped 2% of links, all of them eastmoney quote and
app pages, and no article.
