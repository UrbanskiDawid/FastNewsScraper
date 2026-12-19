# newscrawler: technical reference

How it works inside. For what it does and how it looks, see the [README](../README.md).

Finds new articles on the sites in `sites.txt` within each site's request
budget, stores each one parsed in ClickHouse, and traces and measures every
step through OpenTelemetry.

This is the **minimal skeleton** for the design-and-test phase: every rule
is the simplest that works, and every step is observable. IMPORTANT.md lists
what to design next.

## Run

```sh
./deploy.sh              # here: creates .env once, then docker compose up -d --build
./deploy.sh user@host    # copies to ~/newscrawler on the host and starts it there
CH_DSN=clickhouse://crawler:pw@127.0.0.1:9000/default go run .   # without Docker: no telemetry export
go test ./...            # offline, end to end included; with CH_DSN also the ClickHouse test
```

- OpenObserve (telemetry): `http://127.0.0.1:5081`, login `OO_USER` / `OO_PASSWORD` in `.env`.
- ClickHouse (articles): `http://127.0.0.1:8123/play`, login `crawler` / `CH_PASSWORD` in `.env`.
- Flags: `-sites`, `-data` (the embedded NATS store), `-nats URL` (an external server),
  `-roles scheduler,fetcher,parser,sink`, `-fetchers`, `-parsers`, `-clickhouse`, `-debug` (pprof).

## Pipeline

```
 Scheduler: one loop per site — wait for budget → choose → publish task
     │ task.<site>                       ▲ parsed.<site>
     ▼                                   │
 [TASKS] → Fetchers: one GET each, redirects not followed
                │ result.<site>
                ▼
           [RESULTS] (24 h, 4 GB) → Parsers: robots | sitemap | feed | page | article
                                      │ article.<site>
                                      ▼
                                 [ARTICLES] → Sink → ClickHouse table articles
```

**The scheduler** (`scheduler.go`, `budget.go`) for each site:
- **Budget:** one request a second for the first 10 minutes, then one every 60/rpm s.
- **Each grant**, in order:
  1. a host's robots.txt, before anything else goes to that host;
  2. every 2nd grant, the newest queued article;
  3. otherwise, the source polled longest ago.

  When robots.txt allows nothing yet, the grant goes unused.
- **Sources:** the homepage, the feeds its `<head>` names, the sitemaps the homepage
  host's robots.txt lists, and a sitemap index's children. At most 10 per site.
- **New articles:** a source's first read is a baseline. Afterwards, every link no
  source showed before is queued. Seen links are kept in memory, so a restart
  starts over.
- **Redirects:** a source moves to its new address; an article is queued there,
  for up to 5 hops.
- **robots.txt:** `Disallow` is obeyed. A robots.txt that doesn't answer 2xx allows
  everything.

## Observability

One primitive (`obs.go`) records every stage in `stages.go` the same way:
- a span in the request's trace;
- `crawler.stage.duration` (histogram, with exemplars);
- `crawler.stage.count`;
- `crawler.stage.inflight`.

All three metrics carry the labels `{stage, role, outcome, kind, site}`. `role`
is the role doing the stage (scheduler, fetcher, parser or sink; see
`stageRole`). Every signal also names its process: `service.instance.id` is
the host name, which compose sets (`crawler`), so it stays the same across
restarts.

| stages | what |
|---|---|
| `budget.wait` → `schedule.decide` → `bus.tasks` | a grant becomes a task |
| `fetch` (`fetch.dns`, `.connect`, `.tls`, `.ttfb`, `.body`) → `bus.results` | one round trip |
| `parse` → `bus.parsed` → `ingest` | what it held, back to the scheduler |
| `bus.articles` → `sink.write` | an article stored |
| `article.discovery`, `article.delivery` | published → found, and found → stored |

Also exported:
- **Gauges:** `crawler.queue.depth` (bus streams, each site's article queue) and
  `crawler.resource.used/capacity` (fetch and parse slots).
- **Counter:** `crawler.articles {site, kind}`.
- **Logs:** wide `request`, `found`, `source added` and `article` events, carrying
  trace ids.
- **Go runtime metrics.**

One trace covers one request, across roles: the trace context travels in NATS
headers. Telemetry never blocks the crawler: queues drop when full, and
exporters time out.

## Dashboard

`deploy.sh` imports [`dashboards/newscrawler.json`](../dashboards/newscrawler.json) into OpenObserve as the
dashboard **newscrawler** (Dashboards menu), replacing the old one. Pick one or
more sites at the top; the default is all of them.

| panels | what |
|---|---|
| stage throughput, requests per site | each stage a minute by outcome; round trips per site |
| stage latency p95, fetch breakdown p50 | where time goes; DNS / connect / TLS / TTFB / body |
| bus queues, slots in use | pending and in-flight messages; busy handlers of their limit |
| articles stored, article queue per site | output, and links waiting to be fetched |
| article delays, fetch errors | published → found → stored; failed round trips |
| latest warnings and errors | the `crawler` log stream, newest first |

OpenObserve stores the metrics with dots as underscores (`crawler_stage_count`,
`crawler_stage_duration_bucket`). To change the dashboard, edit it in the UI,
export it, replace the JSON, and run `./dashboards/import.sh`.

## Live view

`-live :8090` (compose sets `LIVE_ADDR`) serves `live.html` and an SSE stream
of articles at `/events` (`live.go`). Each page reads the ARTICLES stream with
its own ordered consumer, starting an hour back, so it opens with history and
a slow page never holds up the sink. At most 16 viewers at once: the resource
`live.viewers`. Compose binds it to 127.0.0.1:8090.

## Output: ClickHouse table `articles`

The columns:
- site, url, canonical, title, description, language, text;
- published_at (the page's, else the source's);
- source, source_kind;
- discovered_at, fetched_at, stored_at, trace_id.

The sink inserts asynchronously: ClickHouse batches the rows. A bus message is
acked once its row is stored, so while ClickHouse is down, articles wait in
ARTICLES (kept 7 days).

```sql
SELECT site, count() FROM articles GROUP BY site;
SELECT site, quantile(0.5)(dateDiff('second', published_at, stored_at)) AS p50_s
FROM articles WHERE stored_at > now() - INTERVAL 1 DAY GROUP BY site;
```
