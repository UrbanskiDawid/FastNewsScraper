# Top-3 fixes from the live audit (2026-12-11)

## Context
The live audit of all 19 sites found 0 budget violations. Discovery, article identity and monitoring, however, have defects that distort both what is found and what is reported. Each fix below was picked because it is:
- **high-impact**: it touches the task goal (find fast, miss little, measure honestly) on many sites;
- **predictable**: it can be shown with a unit test and needs no guessing about site behaviour;
- **contained**: a few files, no redesign.

Step 0 of implementation: copy this plan to `FastNewsScraper/FIXPLAN.md`.

Left out on purpose, as candidates for the next round:
- night-time "no new articles" false alarms;
- the stats cadence;
- the serial worker stalling on 20 s timeouts;
- text extraction (mediapart banner, ce.cn chrome);
- the 304 bonus and change-rate ceiling in the scheduler.

---

## Fix 1: one article, one record (dedupe by canonical URL and redirect target)
**Evidence.**
- udn.com: 812 `new` rows but only 593 distinct articles, because the `?from=` / `?list_ch2_index=` variants are not stripped.
- antaranews.com: about 10% double-counted (`/berita/ID` → 301 → `/video/ID`).
- mediapart.fr, elmundo.es (`?activate-overlay=true`), cnnbrasil.com.br and hurriyet.com.tr: slug changes.
- Effect: `new`, `late`, delay p90, coverage and first-share are all inflated.

**Change** (`internal/crawl/worker.go` `fetchArticle`, plus `state.go`):
- Add a `w.articles map[string]bool` of article identities already fetched. On every 200 fetch, add `page.Key` of:
  - the requested URL,
  - `resp.FinalURL`,
  - `r.Canonical`, only when it is same-site (`page.SameSite`).
- **Before fetching:** skip the link without spending a request when either of these is already known:
  - `Key(url)`;
  - `Key(url without query)`, but only when that query-less key was recorded as some article's *canonical*. That proves the query is irrelevant for that path, which handles the udn variants.

  Count skips in a new `duplicates_total` stat and log them at Debug.
- **After fetching:** if FinalURL or canonical maps to an article already fetched, emit the record with the new class `duplicate` (with `duplicate_of`) instead of `new`/`resurfaced`. It then never counts towards new, late or delay.
- Credit the first sighting: `sg.sources++` on the original's sighting, so `seen_by` becomes meaningful.
- Persist `articles` in `workerState` (it survives restarts). Old state files without it load as empty.
- `internal/measure`: add `ClassDuplicate`. Update `METRICS.md` (class table and new stat).
- Dashboard: "New articles by source kind" filters `class <> 'startup'` (`cmd/provision/dashboards.go` ~171). Change it to `class = 'new'`, which also fixes resurfaced rows being counted there (hoodline, antaranews).

**Tests** (`worker_test.go`, fake Transport):
- a query variant, then the canonical URL: second one skipped without a request;
- a redirect alias (`/berita/1` → `/video/1`), then `/video/1`: second one is `duplicate`;
- a slug change with the same canonical: second one is `duplicate`;
- two different articles with different queries on a `?id=` site, and no canonical: both are `new` (no false merge);
- state round-trip.

---

## Fix 2: discovery reaches the sources that matter and frees slots from dead ones
**Evidence.**
- bbc.com: the news sitemap is never probed. Each round re-queues 7+ indexes at prio 3, which uses up the 8-probe cap.
- youm7.com: the 8-source cap filled with weak RSS feeds, so the news sitemap was silently rejected (`discover.go:232`).
- newindianexpress.com: 39 of 40 round-0 probes went to article slugs containing "rss" (`page/feed.go:255`).
- bbc.com, cnnbrasil.com.br, eldiario.es, udn.com and zaobao.com.sg: sources with **0 first finds** keep about 4–14% of budget forever, because only errors drop a source.
- biobiochile.cl and eastmoney.com: why a candidate was rejected is visible only at Debug.

**Changes:**
1. **Tighter feed-link test** (`internal/page/feed.go` FeedLinks anchor branch):
   - Match when a path segment *without hyphens* contains rss, atom or feed (`/rss`, `/rss/video.xml`, `SectionRss`, `/feeds/`), or when the query has `rss`, `atom` or `feed` (`?format=rss`).
   - Slugs such as `rss-chief-bhagwat-…` no longer match.
   - Test cases: newindianexpress slugs, youm7 `SectionRss?SectionID=298`, antaranews `/rss/video.xml`, `/topic/rss` (still a match, which is acceptable).
2. **News sitemaps first** (`internal/crawl/discover.go`): a sitemap candidate with "news" in its URL (from robots.txt or an index) gets prio 1. Others keep prio 3.
3. **Bounded index re-reads:**
   - In later rounds, re-queue only indexes that are news-named or that gave a kept child, at most 3 per round.
   - Never re-queue an index whose children are all `tried` and unchanged.

   This frees round probes for new candidates (bbc: 16 wasted discover requests per hour).
4. **Slot policy at the cap** (`tryXML`/`addSource`):
   - At most 5 of the 8 XML slots may be feeds, so a news sitemap always has room.
   - When the cap is full and a candidate is a sitemap, it evicts one *retired* source (see 5) if one exists.
5. **Retire sources that never lead** (`source.go`): a non-home source watched for 3 h or more (`now - BaselinedAt`) with `NewTotal == 0` gets the new state `StateRetired`:
   - log `source retired` (Info, with reason);
   - re-checked at 6× the exploration interval, as dropped sources are;
   - becomes active again only when a re-check shows a link first. Unlike error-dropped sources, a plain 200 is not enough.

   Treat `retired` like `dropped` in `pick` and in the stats.
6. **Rejections at Info:** `candidate source failed/stale/rejected (cap)` with url and reason. There are at most about 40 + 8 per 30 min per site.

**Tests** (`source_test.go`, new `discover_test.go` table tests):
- bbc-like: an index plus 10 robots sitemaps where one is `…news…` → the news one is probed in round 0, before non-news ones.
- youm7-like: 8 feeds already kept plus a news sitemap → the sitemap is kept.
- Retirement after 3 h with 0 firsts, reactivation only on a first find.
- No retirement while firsts > 0.

---

## Fix 3: monitoring that tells the truth about the budget and sources
**Evidence.**
- "Requests per minute vs limit" shows false over-limit minutes on about 10 sites. It buckets on ingest `_timestamp`, while grant-time buckets never exceed the limit. This undermines the most important constraint.
- "Sources (now)" shows dead `section` sources as active and two BEST rows.
- The Warnings panel's reason column is empty for `no new articles` and `no publish time`, because their detail is in `why`.
- `cost_ms` is about 60/rpm s everywhere because it includes the budget wait.
- A restored worker reports `unhealthy / no homepage poll yet` without any WARN.

**Changes:**
1. **Event-time `_timestamp`:** records shipped to OpenObserve carry `_timestamp` = event time in µs:
   - requests → `time` (grant);
   - site_stats and source_stats → `time`;
   - logs → log time;
   - articles → `fetched_at`.

   Do it at the shipping boundary (the per-stream send in `cmd/crawler/main.go`, or the shipper), so the JSONL files stay unchanged. All existing histogram panels then use event time automatically. Confirm OpenObserve accepts a µs `_timestamp` in `_json` ingestion with a one-off read-only test query after deploy.
2. **"Sources (now)" and the Overview "now" tables** (`dashboards.go` ~155, 63, 73): keep only rows from the site's latest snapshot. The join is on `url` and `_timestamp >= site max(_timestamp) − 45 s`.
3. **Warnings panel** (`dashboards.go` ~244): `coalesce(reason, err, why)`.
4. **`cost_ms` = wire time:**
   - Add `Granted time.Time` to `fetch.Response`, set when the budget grants hop 0. This is the same instant as `RequestLog.Time`.
   - `pollHome` and `pollSource` measure `now − resp.Granted`.
5. **Health after restore** (`state.go` restore): when the saved state had `HomeOK` and its last poll was within 10 min, start in `starting` with reason "restored, waiting for the first poll" rather than unhealthy. Restored workers are otherwise flagged unhealthy for 1–8 min.

**Tests:**
- provision SQL snapshot or string tests for the changed panels;
- a fetch test that `Granted` is set;
- a state test for the post-restore health.

---

## Files
- `internal/crawl/worker.go`, `source.go`, `discover.go`, `state.go`
- `internal/page/feed.go`
- `internal/measure/measure.go`
- `internal/fetch/fetch.go`
- `cmd/crawler/main.go` (or `internal/oo/oo.go`)
- `cmd/provision/dashboards.go`
- `METRICS.md`, plus new `FIXPLAN.md`
- tests next to each

## Verification
1. `go build ./... && go test ./...`.
2. Replay check, offline and read-only on the host: pull udn and antaranews `articles.jsonl` rows and confirm the dedupe identity rule merges the known pairs (812 → about 593 for udn) and nothing else.
3. Deploy only after the user approves, with `deploy/deploy.sh`. State continues because the new fields are optional.
4. After about 1 h live, re-run the audit queries for these points:
   - udn and antaranews: `class='new'` equals the distinct canonical count;
   - bbc and youm7: `source found … news` lines appear;
   - newindianexpress: no slug probes in the next round;
   - `source retired` lines appear for the known dead sitemaps;
   - "Requests per minute vs limit" shows no minute above the limit;
   - "Sources (now)" shows only live sources;
   - budget is still at 0 violations on the rolling 60 s window.
