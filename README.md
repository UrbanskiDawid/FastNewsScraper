# newscrawler

Finds new articles on the sites in `sites.txt` as soon as they are published,
within each site's request budget, and writes each one parsed. It also shows,
live, where each article's latency goes and how the crawler compares with
Google News.

One Go binary (`package main`, about 2,400 lines without tests) and OpenObserve
for the dashboard. A rewrite of the FastNewsScraper draft (v1): its design, at a
third of the size. v1 is deprecated and removed from `main`; it stays at the git
tag `v1`.

## Run

```sh
./deploy.sh              # here: creates .env once, then docker compose up -d --build
./deploy.sh user@host    # copies to ~/newscrawler on the host and starts it there
go run . -sites sites.txt -data data   # without Docker or OpenObserve: files only
go test ./...
```

- OpenObserve UI: `http://127.0.0.1:5081`. Port 5081, not v1's 5080, so it does not
  clash with a leftover v1 stack. Use an SSH tunnel to reach a server. The login is
  `OO_USER` / `OO_PASSWORD` in `.env`.
- **One run:** a restart continues the run kept in `data/`: the same start time, and
  each site's sources, seen links and queue. To start over, stop and empty `data/`.
- **Budget:** stop any v1 crawler on the same sites before starting this one. Each
  would spend the full budget.

## How it works

The setup phase is the first 10 minutes of a run. Then each site runs on its own,
in one goroutine, one request at a time (`worker.go`):

1. **Discovery** (`discover.go`), from the domain alone. The worker probes:
   - the homepage's `<link rel=alternate>` feeds;
   - robots.txt and its sitemaps, news and "today" first, plus up to 3 children of
     each sitemap index;
   - feed links in `<a>` tags, and feed directories;
   - common feed paths;
   - the robots.txt of the 3 other hosts the homepage links to most (subdomains).

   A candidate is kept if it lists same-site items and at least one is from the
   last 48 h. At most 8 sources (5 feeds), plus the homepage. Every hour, robots.txt
   and the sitemap indexes are read again, to catch tomorrow's sitemap. A source
   with no first find for 6 h gives its slot to a new one.
2. **Polling.** The worker polls the source with the most first finds probably
   waiting: its recent rate of first finds (decayed over 1 h) × hours since its last
   poll. Every 10th poll goes to the stalest source instead, so a quiet source can
   recover.
3. **Discovery = the first sighting** of a URL on any source. The article is fetched
   later. Each source's first read is its baseline, and nothing in it counts, except
   items dated after the run start. An item dated more than 1 h before the start
   is old and is skipped.
4. **Article fetch.** Polls and article fetches alternate, newest first (`article.go`).
   One HTML parse reads:
   - the canonical URL, title, description and `<h1>`;
   - every `og:*`, `article:*` and `twitter:*` tag;
   - the publish and modified times;
   - the main text.

   Times are read from JSON-LD first, then meta tags, then the feed, then `<time>`.
   Only times with a zone count. A time later than the fetch + 10 min is rejected.

**Budget** (`budget.go`). Every round trip waits on its site's budget: redirect
hops, robots.txt and failures included. `Get` cannot be called without a budget.
- Setup: at most 1 request/s.
- Steady: at least 60/rpm s apart, and at most rpm requests in any 60 s window.
- robots.txt `Crawl-delay` is a minimum gap.
- A 429 or 503 pauses the site for 30 s, doubling up to 15 min (`Retry-After`
  is honoured).
- A restart pauses each site 60 s, so a window can't overflow across it.
- Subdomains share their site's budget.

## Output (`data/`)

| file | what |
|---|---|
| `articles.jsonl` | one line per fetched article (below); stream `crawler_articles` |
| `requests.jsonl` | one line per request: time, site, kind, hop, phase, rpm, url, status, bytes, ms; stream `crawler_requests` |
| `sites.jsonl` | each site's article queue once a minute: `queue` (found, not fetched yet) and `oldest_s` (its longest wait); stream `crawler_sites` |
| `gnews.jsonl` | Google News items with their first sighting (the comparison's memory) |
| `state/<site>.json`, `run.json`, `crawler.log` | the run |

An article line has these fields:
- `url`, `canonical`, `title`, `description`, `h1`, `social{}`, `text`;
- `published_at`, `published_from` (jsonld, meta, feed or time), `modified_at`;
- `source`, `source_kind`, `source_title`, `status`, `error`;
- `class`: `new` (published during the run), `old` (resurfaced), `unknown` (no zoned
  time) or `failed` (not 200);
- the stage times: `source_prev_at`, `discovered_at`, `dequeued_at`, `fetched_at`,
  `reported_at`, plus `wait_ms`, `wire_ms` and `hops`.

New articles also carry their **latency split** (`latency.go`). The parts add up
to the total exactly:

```
report_delay_s = site_lag_s + poll_gap_s + queue_s + budget_wait_s + fetch_s + process_s
```

| part | from → to | if it is the biggest |
|---|---|---|
| site_lag | published → the source's previous good read, which did not list it yet (a lower bound) | find a faster source |
| poll_gap | → our poll that found it (an upper bound) | poll the best source more often |
| queue | → its fetch started | more budget, or fewer polls |
| budget_wait | the fetch waited for the rate limit | more budget |
| fetch | on the wire, redirects included | slow server or redirect chains |
| process | parsing, until written | — |

## Dashboards (refreshed every 60 s)

The dashboards are defined in `dashboards.go` and upserted at every start, or
without a restart with `go run . -dashboards` (with the `OO_*` settings of `.env`
and `OO_URL=http://127.0.0.1:5081`). UI edits are overwritten.

**Crawler** (all sites):
1. **Latency per site:** new articles, p50/p90/average report latency, the average
   of each part, the biggest part, and dated % (the share of articles the latency
   covers).
2. **Where the latency goes:** each site's average parts as a stacked bar.
3. **Against Google News:** each site's newest snapshot: found %, lead and matches.
4. **Budget per site:** requests, the most in one minute against rpm, utilisation,
   the share spent on articles, and ok %.

**Crawler · Site** (pick the site at the top):
- report latency p50/p90 over time, and its parts over time;
- the sources that found the new articles;
- **article queue: are we starving?** Queued articles and the oldest one's wait,
  per minute. Both rising means article fetches can't keep up with discovery;
- requests per minute against the limit, requests by kind, responses by status;
- Google News over time;
- the latest 200 articles with their latency parts.

## Google News comparison (`gnews.go`, live, evaluation only)

- Every 5 minutes, 3 s apart, it asks Google News RSS for `site:<domain> when:1h` in
  the site's edition.
- Its HTTP client refuses every host but news.google.com, so it never spends a
  crawled site's budget. Nothing flows back into the crawler.
- Items are matched with our articles by normalised title keys: the whole title,
  and the title cut at its first and last separator. Our side uses title, og:title,
  twitter:title, h1 and the feed title. Items of other sites, repeated titles,
  non-headlines and templated titles are left out.
- Every 5 min, per site, it reports on the items Google News first listed 6 h to
  30 min ago, published during the run:
  - **found %**: the share we reported too;
  - **lead**: the median of Google's first listing − our report, in minutes;
    positive means we were faster. Needs 10 matches. Items from a search's first
    answer count for found % only.

## Kept from the draft, and dropped

Kept:
- the in-fetcher budget;
- first-sighting discovery and per-source baselines;
- expected-gain polling with exploration;
- auto-discovery;
- persisted state;
- JSONL plus OpenObserve;
- the guarded Google News client.

Dropped:

| | |
|---|---|
| `provision` and `refwatch` binaries | both run in the crawler process |
| 4 dashboards with about 40 panels; 6 streams | 2 dashboards with 13 panels; 4 streams. Logs stay in `crawler.log` |
| article-URL learner, canonical dedupe, retire and health states | the URL heuristic and per-source stats |
| zone inference from text and URL dates | zoned times only. Sites that print zoneless times show a low dated % |
| startup article fetches, conditional GET, WAF markers, hot reload | they spend budget, or a restart already keeps all state |

## Known gaps and next steps

- **Dedupe:** by URL only. The same story under two URLs is reported twice; `canonical`
  is there to dedupe downstream.
- **Discovery:** article links found only on section pages (no feed or sitemap)
  are not polled. A next step is adding section pages that show first finds as
  sources.
- **Polling:** the poll rate is one source at a time. A site with many fast sources
  could use a global "next poll due" schedule.
- **Text:** extraction is a heuristic (JSON-LD `articleBody`, else the densest `<p>`
  block).
