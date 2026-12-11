# Where an article's latency goes

For every new article the crawler reports, this document lists each part of the time between **the site publishing it** and **the crawler delivering it**. For each part it gives:

- what happens in that part and where in the code;
- how it is measured;
- whose time it is: the site's or ours;
- how big it is in the live run;
- what would lower it, and at what cost;
- where the dashboards show it.

The fields are in `crawler_articles` (`articles.jsonl`); METRICS.md lists all of them.
To answer *"for this domain, what is the latency, where does it go, and what would lower it?"*:

- **Crawler · Site** (pick the site): *Where the latency goes, over time* and *Latency parts*. *Latest new articles* shows every part of every article.
- **Crawler · Overview / Workers**: *Where the latency goes, per site*. One stacked bar per site, plus a table with the share of each part and the biggest part.
- From a terminal: `latencyreport -data /data [-site udn.com] [-since 6h]`. Inside the container: `docker compose exec crawler latencyreport -data /data -site udn.com`. Locally: `go run ./cmd/latencyreport -data data/`.

## The identity

```
 published        URL found                  taken off      fetch         body         reported
 (site's stamp)   (a source lists it)        the queue      granted       read
     │── site lag ──┬── poll gap ──│── queue ──────│─ budget wait ─│─ fetch ─│─ processing ─│
     │      (or discovery, unsplit)│               │               │         │              │
     └──────────── delay_s ────────┴──────────────────── queue_wait_s ─────────────────────┘
     └──────────────────────────────────── report_delay_s ─────────────────────────────────┘
```

```
report_delay_s = site_lag_s + poll_gap_s                 discovery, split (the source had answered before)
               | delay_s                                 discovery, unsplit (already on a feed or sitemap we had only just found)
               + queue_s + budget_wait_s + fetch_s + process_s      = queue_wait_s, all ours
process_s      ≈ parse_ms + text_ms + classify_ms + published_ms + dedupe_ms   (/1000, plus a small rest)
```

The second line holds **exactly**. Each term is the difference between two timestamps on the same record (`discovered_at`, `dequeued_at`, `fetched_at`, `reported_at`) or a measured wait inside one of them, so nothing is left unaccounted for. `TestReportedStagesAddUp` (internal/crawl/report_test.go) pins this.

The parts are defined once, in `internal/measure/latency.go` (`Parts`, `Bottleneck`, `Advice`). The dashboards (`cmd/provision/latency.go`) and `cmd/latencyreport` both use them.

## The parts, in pipeline order

### 1. Site lag: the site's own delay

| | |
|---|---|
| what | The time between the publish time the site stamps on the article and the moment the article appears on the source we found it on (homepage, feed, sitemap). Examples: homepages that promote stories minutes after publishing; sitemaps regenerated every few minutes; CDN caches. |
| measured | `site_lag_s = delay_s − poll_gap_s`, at least 0. This is a **lower bound**: the article appeared somewhere between the source's previous answer and the poll that found it, and we count all of that gap as ours. Code: `internal/crawl/worker.go` `derive`. |
| whose | The site's. Our only lever is **which source** we read. |
| typical (live, 2026-12-11) | Dominant on most sites. Average per new article: sina.com.cn 11.2 min, udn.com 18.6 min, chosun.com 6.5 min, ce.cn 7.2 min, eastmoney.com 12.9 min. sina's homepage is polled every ~3 s and still lists stories 3–7 min after their stamp (LATENCY_FINDINGS.md). |
| lowers it | Find a faster source: a "latest news" list, a news or Google News sitemap, a JSON endpoint behind the homepage. The scheduler (`source.go`) already moves polls to the source that shows articles first; it can only choose among the sources discovery found. |
| trade-off | Every probe for new sources spends the same per-site budget that polling and article fetches need. |
| dashboard | *site lag* segment and column everywhere; per-source `lead_s` / `lag_s` in **Crawler · Site → Sources**. |

The site lag also absorbs the **precision of the publish time**. A page that only gives the day (`published_day`), or a time read from text (`published_source: text`), makes this part noisier. *Latest new articles* shows `published via` so such rows can be discounted.

### 2. Poll gap: our polling

| | |
|---|---|
| what | The time between the finding source's previous good answer (which did not list the link yet) and the poll that did. It includes the scheduler's choice of the other sources in between, and the budget spacing of those polls. |
| measured | `poll_gap_s = discovered_at − source_prev_seen`. It is **the most** our polling can have added; on average the article appeared halfway through it. Code: `source.go` `ingest` stores `prevSeen`; `worker.go` `derive` computes it. |
| whose | Ours, limited by the rpm budget. |
| typical | Usually small: p50 3 s (sina) to 60–105 s (newindianexpress, cnnbrasil, zaobao at 2 rpm). Its average share is below 1 min everywhere except zaobao (1.9) and youm7 (1.6). |
| lowers it | Poll the best source more often: a larger scheduler share, fewer polls on trailing sources. Or more rpm; budget utilisation is already ~100%. |
| trade-off | More source polls leave fewer requests for article fetches, which grows the **queue** part (part 4). |
| dashboard | *poll gap* segment and column; *Polling delay p50* tiles; *Budget share by source* (Site). |

### 3. Discovery, unsplit: a source found late

| | |
|---|---|
| what | An article listed on a source's **first read**: discovery found the source after the run started, and its first answer already lists articles dated after the start. They count as `new` (no age cutoff: slow sites really can be this slow), but with no earlier answer of that source the poll gap is unknown. |
| measured | `delay_s` when `poll_gap_s` is absent. The record has `source_first_read: true` (since this change). Older records cannot tell the difference: there it can also mean a link found just after a restart that predates `source_prev_seen`. |
| whose | Ours (discovery found the source late) and the site's (it listed the article late), in unknown proportions. |
| typical | bbc.com: 662 of its 704 min average, from sitemaps found ~20 h into the run. eastmoney.com: 40 of 95 min. Zero on most sites. |
| lowers it | Discover sources sooner: probe the likely feed and sitemap paths first, during the 1 req/s setup phase. |
| trade-off | Setup requests are limited too (10 min at 1 req/s). |
| dashboard | *discovery (unsplit)* segment; *discovery (unsplit) min* column in *Latest new articles*. |

### 4. Queue: waiting for a turn

| | |
|---|---|
| what | The time from the URL being found to the worker taking it off the article queue. A worker sends one request at a time. While articles wait, every other request still goes to a source poll (`worker.go` `step`), and discovery probes take every third request. The queue is LIFO, so a burst (a newly found sitemap) leaves its oldest items waiting longest. A challenged fetch goes back to the front of the queue and waits out the cool-off; `attempts` counts these retries. |
| measured | `queue_s = dequeued_at − discovered_at` (on the final attempt). |
| whose | Ours. |
| typical | Most of the old `queue_wait_s`. p50 30–60 s on 2–3 rpm sites. Starved sites: youm7.com p50 280 s; bbc.com p50 50 min, a sitemap backlog. |
| lowers it | Give new articles more of the requests (fetch before the next poll when the queue is long or old), or ask for more rpm where volume × 2 requests per article exceeds it. Watch **queue now** and **oldest queued min** on Crawler · Workers: a steady climb is starvation, visible before the latency shows it. |
| trade-off | Fewer source polls raise the poll gap (part 2). The article fetch fills in the details (text, time), but the URL is already found. |
| dashboard | *queue* segment and column; *Article queue per site*, *Oldest queued article per site*, *Articles queued now*, *Oldest queued article now* (Workers); *Article queue* (Site). |

### 5. Budget wait: the rate limit

| | |
|---|---|
| what | The article request was ready, but the site's budget (`fetch/budget.go` `Wait`: rpm spacing, 60-s window, robots.txt Crawl-delay, a cool-off after a challenge) held it. A redirect hop waits again. |
| measured | `budget_wait_s`: the sum of every `Budget.Wait` for this fetch, all hops (`fetch.Response.BudgetWaitMS`, `internal/fetch/fetch.go` `HTTP.Get`). |
| whose | The budget's. It is a hard limit we never exceed. |
| typical | About one request interval: 60 / rpm seconds, so up to 30 s on 2-rpm sites. |
| lowers it | Only more rpm, or fewer requests elsewhere. Where this part dominates, it is the evidence to ask for more budget. |
| dashboard | *budget wait* segment and column; *Budget utilisation %*. |

### 6. Fetch: on the wire

| | |
|---|---|
| what | The HTTP round trips, from each budget grant to the body read, every redirect hop included. |
| measured | `fetch_s = fetched_at − dequeued_at − budget_wait_s`. That is the wire time plus the microseconds between taking the item and calling the transport. `hops` = redirect hops. Also per request in `crawler_requests.ms`. |
| whose | The site's server and the network. Each redirect costs a request and a wait (part 5). |
| typical | 0.1–2 s (per-site `response p50 ms` in *Budget and health per site*). |
| lowers it | Fetch the final URL directly when a site always redirects (e.g. http→https, or a trailing slash). Keep connections warm. |
| dashboard | *fetch* segment; *fetch s* and *hops* columns; *HTTP response time*. |

### 7. Processing: our code

Everything after the body arrives, until the record is emitted. `process_s = reported_at − fetched_at`, and inside it:

| stage | field | code | what it does |
|---|---|---|---|
| parse: tags and dates | `parse_ms` | `page.ParseArticleTimed` → `parseHead` (internal/page/article.go) | one HTML tokenizer pass reading title, description, canonical, **social tags (Open Graph, Twitter cards)**, JSON-LD (type, dates), `<time>`, meta dates and dates in the text. The social tags and the date candidates come out of the **same pass**, so they are timed together; timing them apart would mean parsing the page twice. |
| main text | `text_ms` | `page.MainText` (internal/page/text.go) | a second pass that picks the article body. |
| classify | `classify_ms` | `Learner.Classify` (internal/crawl/learn.go) → `page.Classify` | article or not_article, from the properties above. |
| timestamp | `published_ms` | `measure.ResolvePublished` | **choosing the publish time** from the candidates (JSON-LD > meta > feed > time > text > URL …) and its zone. |
| dedupe | `dedupe_ms` | `duplicateOf` (internal/crawl/dedupe.go) | is this an article already fetched under another URL? |

| | |
|---|---|
| whose | Ours, CPU. |
| typical | Expected to be milliseconds, negligible next to the other parts. The deployed fields will show the real numbers in *Our processing per stage (ms)*. |
| lowers it | A faster parser, or skipping the main text for the report. Not worth it unless this panel shows otherwise. |
| dashboard | *processing* segment; *processing ms*, *parse (tags + dates) ms*, *main text ms*, *classify ms*, *timestamp ms*, *dedupe ms* columns; *Our processing per stage (ms)* (Overview). |

### 8. After the report: shipping to OpenObserve (not counted)

`reported_at` is when the crawler emits the record. It is written to `articles.jsonl` at once, and the OpenObserve shipper (`internal/oo`) posts batches every second. The ~1 s before a record shows in the dashboards is outside `report_delay_s`; it is a property of the monitoring, not of discovery.

## Reading the numbers

- **Averages for the split, percentiles for the total.** The stacked bars and share columns use averages because averages add up to the total and medians do not. Percentiles (p50 / p90) describe the total and each single part.
- **Biggest part → next step.** The part with the largest average is where to work first. The advice is in `measure.Advice`:

| biggest part | next step |
|---|---|
| site lag | find a faster source (latest-news list, news sitemap, JSON endpoint) |
| poll gap | poll the best source more often, or more rpm |
| discovery (unsplit) | find feeds and sitemaps sooner |
| queue | give new articles more requests, or more rpm |
| budget wait | rpm is the bottleneck: make the case for more budget |
| fetch | slow server or redirects: fetch the final URL |
| processing | optimise the parser |

- **Limits of the method.**
  - The poll gap is an upper bound and the site lag a lower bound: the true moment the link appeared lies between two polls.
  - The publish time is the site's own stamp, and only as precise as `published_source`.
  - Records from before 2026-12-11 have no stage fields. The split panels select `queue_s IS NOT NULL`, so averages are never mixed with them.
  - Articles we never found are not in any of this; coverage covers them (METRICS.md → Coverage).

## Worked example

A new article on a 3-rpm site, found by its news sitemap:

| part | value | |
|---|---|---|
| site lag | 95 s | the sitemap listed it 95 s after its `datePublished` (at least) |
| poll gap | 20 s | the sitemap's previous answer was 20 s before the poll that found it |
| queue | 38 s | one source poll and one older article went first |
| budget wait | 19 s | one request interval at 3 rpm |
| fetch | 0.6 s | 1 round trip, `hops` 0 |
| processing | 0.012 s | parse 4 ms, main text 7 ms, classify 0.1 ms, timestamp 0.1 ms |
| **total** | **172.6 s** | biggest part: site lag → find a faster source |
