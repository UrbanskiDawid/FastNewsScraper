# newscrawler

Finds new articles on the sites in `sites.txt` as soon as they are published,
within each site's request budget, and writes each one parsed. It is built
to be watched: every request and every article is traced and timed stage by
stage.

v3 ("strip"): v2's hand-written plumbing replaced by libraries, the
sequential per-site worker replaced by a pipeline on NATS JetStream, and
observability rebuilt on OpenTelemetry. v2 stays at the git tag `v2`.

## Run

```sh
./deploy.sh              # here: creates .env once, then docker compose up -d --build
./deploy.sh user@host    # copies to ~/newscrawler on the host and starts it there
CH_DSN=clickhouse://crawler:pw@127.0.0.1:9000/default go run .   # without Docker: no telemetry export
go test ./...            # includes an offline end-to-end test (-short skips it);
                         # with CH_DSN set, also the ClickHouse store test
```

- OpenObserve UI: `http://127.0.0.1:5081` (SSH tunnel on a server). Login: `OO_USER` /
  `OO_PASSWORD` in `.env`.
- ClickHouse (the articles): `http://127.0.0.1:8123/play`. Login: `crawler` /
  `CH_PASSWORD` in `.env`.
- **One run:** a restart continues the run kept in `data/` (start time in the bus,
  site state in Pebble). To start over, stop and empty `data/`. A v2 `data/` is not
  read: deploying v3 over it starts a new run.
- **Budget:** stop any other crawler on the same sites first; each would spend the
  full budget.

## Architecture

```
 Scheduler: one goroutine per site — wait for budget → choose → publish task
     │ task.<site>                       ▲ parsed.<site>
     ▼                                   │
 [TASKS] → Fetchers (512 in flight; one HTTP hop each, redirects not followed)
                │ result.<site>  status, headers, body, timings
                ▼
           [RESULTS]  file, kept 24 h: the recording a replay will read
                │
            Parsers: robots | feed | sitemap | page | article
                │ parsed.<site> → Scheduler: dedupe (Pebble), queue articles, learn
                │ article.<site>
                ▼
           [ARTICLES] → Sink: ClickHouse table articles, article metrics
```

- **Never blocked by HTTP.** A site's loop waits only on its budget. At a grant it
  picks an action, publishes it and waits for the next grant. A slow answer (or a
  30 s timeout) never delays the site's next request, and fetches of one site run
  concurrently, up to twice what its budget grants in a timeout. Past that cap the
  site takes no grants: a slow site or a full fetcher pool would only burn them,
  and take fetch slots from the other sites.
- **Every hop is budgeted.** A fetch is one round trip. A redirect comes back as a
  result, and its next hop is a new task granted from the budget.
- **Roles split freely.** `-roles scheduler,fetcher,parser,sink` (default: all) and
  `-nats URL` (default: an embedded server in `data/nats`). Fetchers and parsers are
  stateless and scale out on any number of machines.
- **Messages.** JSON with the trace context in headers. A result's body is the raw
  payload (its fields are JSON in a header), and RESULTS is S2-compressed. A fetcher
  needs a NATS `max_payload` of at least 9 MB (the embedded server allows 16 MB;
  set `max_payload: 16MB` on an external one) and refuses to start below it.
- **Schedulers shard.** `-shard i/n` (default `0/1`: every site) runs the sites whose
  domain hashes to i mod n, and reads only their PARSED messages. Each shard runs
  under a lease on the bus: a second scheduler of the same shard waits, and takes
  over (after a 60 s pause) when the first stops or loses the lease. A shard keeps
  its state in its own Pebble, so move a shard with its `data/pebble`. A scheduler
  removes the PARSED consumers of another shard count; to change n, stop every
  scheduler first.

### Is a goroutine per request enough? From 20 to 100,000 sites

A goroutine blocked on network I/O is parked by Go's netpoller. It costs a few KB,
not a thread, so 100k requests in flight is fine. What v2 got wrong was coupling,
not goroutines: its per-site worker did wait → HTTP → parse → decide in sequence.

At 100k sites (Σ rpm ≈ 500k/min ≈ 8k req/s) the limits are elsewhere:
- TLS handshakes (CPU);
- bandwidth (≈ 100 KB × 8k/s ≈ 6 Gbit/s);
- DNS;
- HTML parsing (1–5 ms a page).

The answer is processes:
- fetchers and parsers scale horizontally on the shared streams;
- schedulers shard by `hash(domain)` (`-shard i/n`), since a site's budget must live in
  exactly one place; a lease per shard keeps it there;
- each shard has its own Pebble.

Nothing in the code changes for that, only flags.

### Libraries, by problem

| problem | library |
|---|---|
| work distribution, scale-out, recordings | `nats-server/v2` (embedded) + `nats.go/jetstream` |
| state: site knowledge, seen URLs | `cockroachdb/pebble/v2` |
| robots.txt (Allow/Disallow, Crawl-delay, Sitemaps) | `temoto/robotstxt` |
| RSS / Atom / JSON feeds | `mmcdole/gofeed` |
| HTML: links, `<link>`, meta, social tags | `PuerkitoBio/goquery` + `x/net/html/charset` |
| article text, title, description, date | `markusmobius/go-trafilatura` (go-htmldate inside) |
| URL normalisation | `PuerkitoBio/purell` + a tracking-parameter list |
| the product: parsed articles | `ClickHouse/clickhouse-go/v2` (batched inserts into ClickHouse) |
| telemetry | OpenTelemetry Go SDK (traces, metrics, logs), OTLP/HTTP, `otelslog`, runtime metrics |
| sitemaps | `encoding/xml` (30 lines: the Go sitemap libraries are thinly maintained) |
| budget | 40 lines (`budget.go`): a burst-1 token bucket is one comparison; the rules around it are the point |

Rejected:
- **colly:** it follows redirects inside `http.Client`, so hops are not budgeted, and
  it limits by delay, not by count per minute.
- **fasthttp:** no HTTP/2, and throughput is not the bottleneck.
- **x/time/rate:** with burst 1 it adds nothing, and it hides the setup→steady
  transition.

## The budget (`budget.go`)

Every request waits for a grant. Redirect hops, robots.txt, retries and failures
all count.

- **Setup** (first 10 min): at most 1 request a second.
- **Steady:** at most rpm requests in any 60 s, spaced 60/rpm s apart. Setup grants
  count in the first steady minute.
- **robots.txt:** `Crawl-delay` is a minimum gap (capped at 10 min).
- **Cool-off:** a 429/503 pauses the site for 30 s, doubling to 15 min (`Retry-After`
  is honoured). A restart pauses each site 60 s.
- **On the wire:** a fetcher voids any grant older than 250 ms, and every limit adds
  that margin. So the limits hold on the wire too, not just at the grant. A test
  checks this with random send delays. Across machines this compares the
  scheduler's clock with the fetcher's: keep them in sync (NTP). A fetcher whose
  clock runs ahead voids grants (`fetch` stage, outcome `skipped`); one running
  behind narrows the margin.

**robots.txt is obeyed on every host.** No request goes to a host before its
robots.txt has answered. A 4xx allows everything; a 5xx or no answer disallows
everything for 10 minutes. Disallowed URLs are dropped.

## What each grant is for (`scheduler.go`, `discover.go`)

The first match wins:
1. robots.txt;
2. a redirect hop or retry;
3. every 3rd grant while candidates wait: a discovery probe;
4. every 2nd grant while articles wait: the newest article (dropped after 2 h, at
   most 500 queued);
5. otherwise, a poll of the source with the most first finds probably waiting.

These are v2's rules, ported unchanged. They are the next thing to improve, and
IMPORTANT.md maps where.

Discovery tries these candidates:
- the homepage's feeds;
- robots.txt sitemaps and the newest 3 children of each sitemap index;
- `/rss`, `/feed`, `/sitemap.xml`, `/news-sitemap.xml`;
- the robots.txt of the 3 other hosts the homepage links the most articles on.

A candidate listing fresh same-site items becomes a source (at most 8). A new
round runs every hour.

A URL counts as new if no source showed it before. A source's first read is its
baseline: its items don't count, unless dated after the run start.

## Observability

All telemetry is OpenTelemetry over OTLP, sent to OpenObserve (`OO_URL`, or any
backend through the standard `OTEL_*` variables).

### Design: one stage model

There is no ad hoc instrumentation. Everything the crawler does is a **stage**
from a fixed registry (`stages.go`). One primitive (`obs.go`: `startStage` / `end`,
`recordStage`) gives every stage the same signals:

| signal | what |
|---|---|
| span | a child in the request's trace |
| `crawler.stage.duration` (histogram, s, with exemplars → traces) | `{stage, outcome, kind, site}` |
| `crawler.stage.count` | throughput and errors `{stage, outcome, kind, site}` |
| `crawler.stage.inflight` | concurrency `{stage, kind, site}` |

**Stage registry** (schema `1`):

| pipeline | stages, in order |
|---|---|
| request | `budget.wait` → `schedule.decide` → `bus.tasks` → `fetch` (`fetch.dns`, `fetch.connect`, `fetch.tls`, `fetch.ttfb`, `fetch.body`) → `bus.results` → `parse` → `bus.parsed` → `ingest` |
| article | `bus.articles` → `sink.write`; new articles also get `article.site_lag` → `article.poll_gap` → `article.queue` → `article.fetch` → `article.process` (published → reported, adds up exactly) |

**Resources and queues** (gauges):
- `crawler.queue.depth {queue, state=pending|in_flight}` and
  `crawler.queue.oldest_age {queue}`: the bus streams, and each site's article queue.
- `crawler.resource.used` / `crawler.resource.capacity {resource}`: fetch slots,
  parse slots, each site's budget (grants in the last minute vs rpm) and its tasks
  out (`site.inflight`, vs its cap).
- Go runtime metrics. `-debug 127.0.0.1:6060` serves `/debug/pprof`.

**Outcome metrics:**
- `crawler.articles {class, kind, site}`.

**Traces:** one trace per request. It starts at the budget grant and follows the
request through bus, fetch, parse and ingest, across processes (trace context in
NATS headers). An article's trace links to the poll trace that discovered it.

**Logs:** wide events with trace ids, into the stream `crawler`:
- `request`: every field of a round trip;
- `found`: a new link;
- `article`: a reported article;
- discovery decisions (`source found`, `candidate rejected`, …).

High-cardinality values (URLs) live only in logs and spans, never in metric
attributes. stderr gets warnings and errors only.

### What this is for: views as queries, not panels

These views are not built yet. The signals are designed so each is one query
over the few metrics above, with site and kind as filters, never one panel
per site:
- **System map:** stages and resources as nodes, each showing rate, p50/p99,
  in-flight/capacity and queue age. The bottleneck is the stage with the highest
  utilisation, or behind the queue whose age grows.
- **Latency waterfall:** stacked stage durations per pipeline ("TLS is 40 % of fetch",
  "site_lag dominates bbc").
- **Top-N:** stages ranked by their share of total time.
- **Budget heatmap:** utilisation, site × time, in one panel.

### It never slows the crawler

- Spans and log records go into bounded queues (8192) that **drop** when full,
  never block.
- Metrics are in-memory aggregates, exported every 15 s by a background reader.
- Exporters time out after 5 s and give up after 30 s.
- Drops and export errors are counted (`OTEL_GO_X_OBSERVABILITY`,
  `crawler.telemetry.errors`).
- A test pins non-blocking behaviour with a stalled exporter.
- In compose, OpenObserve has fixed CPU and memory limits (`OO_CPUS`, `OO_MEM`).
  The crawler does not wait for it to start.

## Output: the ClickHouse table `articles`

The sink (`clickhouse.go`) inserts every article in batches: one insert a second,
or per 1,000 rows. A bus message is acked only once its row is stored. While
ClickHouse is down, articles wait in the ARTICLES stream (kept 7 days); nothing
else waits. The table is a `ReplacingMergeTree` ordered by `(site, url)`: a
redelivered article is one row (query with `FINAL`). The ARTICLES stream itself
is the live feed for other consumers.

A row has these columns (times are UTC, NULL when unknown):
- `url`, `canonical`, `title`, `description`, `language`, `social{}` (og:\*,
  twitter:\*, article:\*), `text`;
- `published_at`, `published_from` (meta, page or feed), `modified_at`;
- `class`: `new`, `old`, `unknown` or `failed`;
- `source`, `source_kind`, `source_title`;
- `source_prev_at`, `discovered_at`, `granted_at`, `fetched_at`, `reported_at`;
- `status`, `error`, `trace_id`.

```sql
-- the newest articles per site
SELECT site, reported_at, title, url FROM articles FINAL
WHERE class = 'new' ORDER BY reported_at DESC LIMIT 50 BY site;
-- publish → report, per site, last 24 h
SELECT site, count() AS n, quantile(0.5)(dateDiff('second', published_at, reported_at)) AS p50_s
FROM articles FINAL WHERE class = 'new' AND reported_at > now() - INTERVAL 1 DAY
GROUP BY site ORDER BY n DESC;
```

State in `data/`: `pebble/` (each site's state and seen URL keys) and `nats/`
(the streams, RESULTS keeping 24 h of raw responses, and the run start).

## Known gaps and next steps

- **Replay:** RESULTS already holds every raw response with its timestamps. A replay
  is a new consumer reading it from a start time into the parsers and scheduler
  (the next project).
- **Decisions:** the scheduling and discovery rules are v2's. IMPORTANT.md lists
  their weaknesses and fixes.
- **Dedupe:** by normalised URL; `canonical` is recorded but not yet used for dedupe.
- **Publish times:** trafilatura's date search may return a zoneless time as UTC.
  `published_from=page` marks those.
- **Seen keys** are never pruned.
- **Views:** the system map, waterfall and top-N views (above) are still to build.
