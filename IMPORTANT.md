# IMPORTANT: where the business logic lives (newscrawler v2)

## Context
V2 (`package main`, ~2,400 lines) works end to end, but the decisions that make or break the result are mostly single-rule heuristics, fixed constants and "first come wins" choices. Few of them are measured, and few are checked against what actually happened. Before redesigning anything, this is the complete map of where those decisions live, what each one does now, and where its judgement is weak. The next step is to pick which ones to rework, in the order at the end.

Everything that is not on this list (`budget.go` mechanics, `state.go`, `main.go` wiring, `dashboards.go`, `oo.go`) is plumbing.

---

## A. Discovery: which URLs exist and are new

### 1. Is this URL an article? (`parse.go:129` `looksLikeArticle`, `opaqueID`)
- **Rule:** the path has at least 6 digits, OR the last segment has at least 3 hyphens, OR it ends in an opaque id below a section.
- **Applied only to homepage links** (`worker.go:244`) and to subdomain ranking (`discover.go:155`).
- **Feed and sitemap items are never checked.** Every same-site `<loc>`/`<link>` is treated as an article (`worker.go:239`). Section, tag, video, gallery, live and author pages in sitemaps get queued and fetched.
- No negative path signals (`/tag/`, `/video/`, `/live/`, `/gallery/`, `/author/`, `/topic/`). Date-bearing section URLs pass the 6-digit test.
- **No feedback loop:** after the fetch we know `og:type`, the JSON-LD `@type` and whether a publish time exists, but that is never used to learn per-site URL patterns. (v1's learner was dropped.)

**Industry best practice:**
- **newspaper4k `valid_url`:** the rules run in order, and negative rules come before the date rule, so date-bearing section URLs don't pass.
  - Reject: non-HTML extensions and exact-match bad segments (`about`, `careers`, `subscribe`…).
  - Accept: a slug with more than 4 hyphens or underscores, a URL date, a numeric id at the end of a 2–3 segment path, or a "good" segment (`story`, `article`, `news`).
  - [urls.py](https://github.com/AndyTheFactory/newspaper4k/blob/master/newspaper/urls.py)
- **courlan / trafilatura** filter on *negative* signals (`tag|category|author|topic|archive|page|user`, `?p=N`, feeds, index, login, video) and apply them to every URL, from feeds and sitemaps too. [filters.py](https://github.com/adbar/courlan/blob/master/courlan/filters.py)
- **news-please** decides after the fetch, from `og:type=article`, article keywords in the meta tags, and the share of headlines that are links (listing pages have mostly linked headlines). [heuristics.py](https://github.com/fhamborg/news-please/blob/master/newsplease/helper_classes/heuristics.py)
- **Google:** `NewsArticle`/`Article` JSON-LD with `datePublished` marks an article page. A `<news:news>` sitemap entry is a strong signal on its own; a plain `<loc>` is not. [Article structured data](https://developers.google.com/search/docs/data-types/article), [News sitemaps](https://developers.google.com/search/docs/crawling-indexing/sitemaps/news-sitemap)
- **Per-site URL template learning (CALA):** tokenise URLs into templates, label the templates from fetched pages, then classify new links without fetching them. It works regardless of language and handles ID URLs. [CALA, JSS 2016](https://idus.us.es/handle/11441/66257)

**Suggested improvement:** (M overall, about 200 lines plus tests; step 1 alone is S and ships first)
1. **A negative filter used everywhere (S, parse.go `nonArticlePath`).**
   - Match whole segments against a short multilingual list: tag(s), topic(s), author(s), category, section, search, page, video(s), live, gallery, photo(s), galeri, etiket, yazar, foto, autor, etiqueta, tema, seccion, zhuanti.
   - Also reject date-only archive paths and index pages.
   - Call it in `extract` for all source kinds.
   - Feed and `<news:news>` items get only the negative filter. Plain sitemap `<loc>` and homepage links get both the negative filter and `looksLikeArticle`.
2. **Per-site URL templates learned after each fetch (M, new `pattern.go`).**
   - `template(url)` = host + segments, where digit runs become `D`, opaque ids become `X`, slugs become `S`, and other words stay literal. Example: `bbc.com/news/articles/X`.
   - In `fetchArticle`, label the page an article when `og:type` is article/news, OR the JSON-LD `@type` is NewsArticle/Article/ReportageNewsArticle/BlogPosting, OR it has a publish time and at least 300 characters of text. Then update `Patterns[template] = {art, non}` in the state.
   - **Gate in `ingest`:** with at least 4 fetches and under 20% articles, drop the link. Still fetch 1 in 20, so the rule can recover.
   - **Recall in `extract`:** accept a homepage link whose template is at least 80% articles, even if it fails `looksLikeArticle`. This helps CJK and Arabic short-ID URLs.
   - Queue order: good templates first, unknown next, bad last. `otherHosts` ranks hosts by links that match good templates.
3. **A `nonarticle` class in `classify`** (see #11).

**Effect:** article budget stops going to video, live, tag and section pages, which matters most on bbc (#16). The queue gets shorter and coverage rises a little.

**Measure:**
- New records per article request.
- The share of nonarticle + old + unknown records.
- Queue wait p50/p90 and `oldest_s`.
- Guard: Google News found % must not drop.
- Offline replay of `articles.jsonl` through `template()`: the share of `new` records the gate would have dropped must stay under 2%.

### 2. Is this URL new? (`worker.go:266` `ingest`, `parse.go:199` `key`, `parse.go:166` `tracking`)
- **Rule:** new means its `key()` is not in `Seen`. A source's first read is a baseline (skipped) unless the item has `published >= runStart`. Items published more than 1 h before the start are skipped.
- `dated` looks only at `published`. **Sitemaps that carry only `lastmod` are "undated":**
  - after the baseline, every old article that rotates in or is updated is queued as a first find. That wastes article budget and credits the source with a fake "first".
  - a newly discovered sitemap (tomorrow's) is baselined whole. Real new articles in it are lost if no other source saw them first.
- `key()` only strips the scheme, `www.` and tracking parameters. `m.`/`amp.` hosts, `/amp` suffixes, trailing slashes and `index.html` are not unified, and the canonical URL is never used for dedupe.
- `Seen` grows without bound in the state file.

**Industry best practice:**
- **Normalise syntax before comparing URLs.** RFC 3986 §6 lists the safe steps: lowercase the scheme and host, drop the default port and empty fragment, remove dot segments, and use uppercase percent-encoding. The path stays case-sensitive. https://www.rfc-editor.org/rfc/rfc3986#section-6
- **The dedupe key is not the fetch URL.** w3lib `canonicalize_url` sorts query parameters, drops fragments and fixes encoding, and is used only for comparing. https://w3lib.readthedocs.io/en/latest/w3lib.html
- **Strip tracking parameters, then sort the rest.** courlan/trafilatura `normalize_url`/`clean_url` remove trackers and reorder what is left. url-normalize also handles IDN hosts and default ports. https://trafilatura.readthedocs.io/en/latest/url-management.html, https://github.com/niksite/url-normalize
- **`rel=canonical` is the publisher's own dedupe signal.** Google merges AMP, mobile and parameter variants onto it. https://developers.google.com/search/docs/crawling-indexing/consolidate-duplicate-urls
- **Use `news:publication_date` for "first published"; `lastmod` means modified.** News sitemaps hold only the last 2 days. https://developers.google.com/search/docs/crawling-indexing/sitemaps/news-sitemap
- **`lastmod` is a weak, change-only signal.** Since publish ≤ lastmod, a lastmod before the run start proves an item is old, but a recent lastmod proves nothing. https://developers.google.com/search/blog/2023/06/sitemaps-lastmod-ping
- **Near-duplicates.** At web scale, SimHash (Manku et al.) is the standard. At news scale, a normalised title key within a short window is enough. https://research.google/pubs/detecting-near-duplicates-for-web-crawling/
- **Bounded seen-sets.** Heritrix offers an exact set or a Bloom filter. A Bloom filter's false positives silently lose URLs, so at small scale an exact map with a time-to-live is preferred. https://archive-crawler.sourceforge.net/apidocs/org/archive/crawler/util/BloomUriUniqFilter.html

**Suggested improvement:** (M overall: five S-sized pieces, about 150 lines plus tests)
1. **A strong normaliser in `key()` (S).**
   - Lowercase the host. Strip one leading label from {www, m, mobile, amp}.
   - Drop the port and the fragment, and run `path.Clean`.
   - Remove a trailing `/amp`, `.amp` and `amp`/`outputType=amp` parameters.
   - Remove a trailing `index.html|htm|php` and the trailing slash.
   - Sort the query, minus the tracking parameters.
   - Add a table test.
2. **Use every time signal in `ingest` (S).**
   - `pub`: `published`, else a date taken from the path (`/(20\d\d)[/-]?(\d\d)[/-]?(\d\d)/`).
   - `upper`: `modified`, which bounds the publish time from above.
   - An item is old if `pub < runStart-oldSlack`, or `upper < runStart-oldSlack`, or its URL date is more than 1 day before runStart. This applies to both baseline and non-baseline items.
   - Effect: old URLs that rotate into lastmod-only sitemaps are dropped for free.
3. **Baseline of a new source (S–M).**
   - Queue baseline items with `pub ≥ runStart`.
   - For lastmod-only items, queue those with `upper ≥ max(runStart, now−2h)` that are not old by rule 2, at most 30 per source, newest first.
   - Log the `baseline_skipped`/`baseline_queued` counts.
4. **Canonical feedback in `fetchArticle` (S, costs no requests).**
   - Insert `key(Canonical)` into `Seen`.
   - Mark `dup_of` when the canonical is already known under another URL.
   - Optional: a per-site 48 h normalised-title map (reuse the gnews title key) for near-duplicates.
5. **A bounded `Seen` (S).**
   - Store the *last* sighting, and prune keys unseen for 72 h in `save`.
   - Rule 2 catches a key that reappears after pruning. Use no Bloom filter.

**Measure:**
- The share of fetches classified old/unknown per site and source kind, before and after (bbc especially).
- The duplicate rate by canonical key.
- The queue and `oldest_s`.
- `len(Seen)`.
- Guard: Google News found % must not drop. Join misses against the `baseline_skipped` log.

### 3. Where do a site's sources come from? (`discover.go:113` `fromHomepage`, `:170` `probe`, `:211` `readRobots`, `:302` `pickChildren`, `parse.go:370` `feedLinks`, `:407` `feedPath`)
- **Candidates:** `<link rel=alternate>`, robots.txt sitemaps, `<a>` feed links, feed directories, 7 guessed paths, and the robots.txt of the top 3 subdomains.
- **Priority** by origin, and by `news`/`today` in the URL (`sitemapPrio`).
- **Sitemap index:** only 3 children are kept, scored by the substrings `news`, today's date and month, and `lastmod` under 48 h. Names containing `image`, `video`, `tag` or `author` are excluded by substring, so `"tag"` also drops `/stage/` and `/vintage/`.
- Subdomains get only a robots.txt probe: never their homepage or feeds.
- Section pages are never candidates (a known gap in the README).
- Probe caps: 40 in round 0, then 8 per hourly round.

**Industry best practice:**
- **One news sitemap is the single best source.** Google News sitemaps are rolling files: the last 2 days, at most 1,000 `<news:news>` entries, `publication_date` required. Detect them by their `news:` content, not by "news" in the URL. [Google](https://developers.google.com/search/docs/crawling-indexing/sitemaps/news-sitemap)
- **In a sitemap index, `lastmod` is when the child *file* changed.** The spec names it as the way to find the children that hold new URLs. An index can list up to 50,000 children. [sitemaps.org](https://www.sitemaps.org/protocol.html)
- **RSS autodiscovery** goes in the `<head>` of *any* page. Section pages and subdomain homepages declare their own feeds. [RSS Board](https://www.rssboard.org/rss-autodiscovery)
- **newspaper4k** treats subdomain roots and short 1–2 segment paths as categories, and tries `/feed`, `/feeds` and `/rss` on each. [source.py](https://github.com/AndyTheFactory/newspaper4k/blob/master/newspaper/source.py)
- **Feed finders rank feeds** by item count, last update and velocity, not by the order they were found in. [feedsearch-crawler](https://github.com/DBeath/feedsearch-crawler)
- **ultimate-sitemap-parser** walks indexes recursively and probes sitemap paths that robots.txt doesn't list. [USP](https://github.com/mediacloud/ultimate-sitemap-parser)
- **Hub pages:** most short-lived new pages can be reached from a few "content sources". Score each by new links per fetch. [Lefortier et al., CIKM 2013](https://arxiv.org/abs/1307.6080), [Dasgupta et al., WWW 2007](https://www.www2007.cpsc.ucalgary.ca/papers/paper592.pdf)

**Suggested improvement:** (M overall, about 150–200 lines in discover.go/parse.go)
1. **Rewrite `pickChildren` (S).**
   - Exclude by whole token (`image(s)|video(s)|tag(s)|author(s)|photo|gallery|topic`). This fixes `stage`/`vintage`.
   - Rank by index `lastmod`, falling back to a dated name.
   - Keep only the newest child of each numbered family.
   - Keep all children modified in the last 48 h, up to `K = clamp(rpm/2, 2, 8)`.
   - `sitemapPrio` uses tokens too ("newsletter" ≠ "news"). Promote any sitemap whose content holds `news:` entries.
2. **Subdomain homepages (S).** Also queue `https://host/` for the top 3 hosts, as kind `page`, then `feedLinks` plus `/rss` and `/feed` on that host.
3. **Section pages as sources (M).**
   - `sectionLinks` finds candidates: same site, 1–2 segments, not article-like, not a stopword.
   - Queue up to 6 sections as kind `section`.
   - Probing a section runs `feedLinks` and counts its unseen article links.
   - Accept a section with at least 5 such links, when there is no news sitemap or rpm ≥ 5. Give sections 2 slots. `extract` treats them like home.
   - Rank and evict sections by new links per fetch.

**Effect:**
- Fewer missed sitemaps on big indexes (bbc, indiatimes, sina).
- Feeds found on subdomains.
- Coverage of articles that appear only on section pages.
- About 10–15 extra probes in round 0, and under 5 per hour after that.

**Measure:**
- Table tests with saved indexes and homepages.
- 24 h before/after: found %, latency p50, first-find share, articles only one source listed, and discovery requests per accepted source.
- Log every rejected child or section with its reason.

### 4. Should we keep a candidate as a source? (`discover.go:229` `accept`, `:275` `makeRoom`)
- **Rule:** at least 1 same-site item, and at least 1 item under 48 h old if any are dated. Undated lists are accepted unless they hold more than 2,000 items.
- **First come wins:** slots (8 total, at most 5 feeds) go to the first candidates that pass, not the best ones. There is no score for freshness rate, overlap with existing sources, size or cost in bytes.
- A source is evicted only after 6 h without a first find, and only when a new candidate needs its slot.

**Industry best practice:**
- **Greedy set cover over content sources (Yandex).** At each step, add the source that reaches the most new pages not yet covered: 3K sources covered 80%. Re-estimate each source's rate λᵢ from its last 3–10 crawls, and give crawl rate in proportion to λᵢ. [Lefortier et al.](https://arxiv.org/abs/1307.6080)
- **Budgeted maximum coverage:** greedily pick by newly covered value ÷ cost, which is within (1−1/e) of the optimum. [Max coverage](https://en.wikipedia.org/wiki/Maximum_coverage_problem)
- **Estimate Poisson rates from partial observations** ("changed since the last visit"), correcting for how often the source was visited. [survey](https://arxiv.org/pdf/1901.02660), [online estimators](https://arxiv.org/pdf/2009.08142)
- **Learn unknown rates while scheduling:** [Kolobov et al., NeurIPS 2019](https://proceedings.neurips.cc/paper/2019/hash/ad13a2a07ca4b7642959dc0c4c740ab6-Abstract.html). UCB bandits for choosing discovery sources: [arXiv 1902.09667](https://arxiv.org/pdf/1902.09667)
- **RSS polling under a fetch budget:** [Liu et al., IMC'05](https://www.usenix.org/legacy/events/imc05/tech/full_papers/liu_hongzhou/liu_hongzhou_html/index.html)

**Suggested improvement:** (S–M for steps 1–4, about 120 lines; step 5 is M)
1. **Score each candidate from the probe already paid for:** `prior = fresh24/24 × unique × 1/cost`.
   - `unique` = the share of its items not already in `Seen`.
   - `cost` = `(1+hops) × (1 + bytes/2MB)`.
   - Keep the existing hard rejections.
2. **An observed score that doesn't depend on poll frequency** (this eases #5's feedback loop). In `ingest`, when a key is already in `Seen`:
   - if `Seen[k] > prev LastOK`, it is a **tie** (`TiesD++`);
   - otherwise it is **late** (`LateD++`).
   - Decay both with rateTau. `score = (FirstsD + TiesD + prior·k)/(HoursD + k) × (1 − late share)/cost`, with a prior weight k ≈ 2 h.
3. **Best wins.** When the slots are full, replace the lowest-scored source of a matching kind, only if `prior > 1.5 × score(weakest)` and the weakest has been watched for at least 2 h. Otherwise reject and remember the score.
4. **Prune every hour,** even with no candidate waiting: drop sources with a score near 0 and no tie or first for `evictAfter`. Scale `maxSources = min(8, 2+rpm/3)`.
5. **Optional:** keep each source's new keys from the last 6 h, and choose the kept set by budgeted greedy max coverage. This drops sources whose items are a subset of another's.

**Effect:** slots go to dense, unique, cheap sources (news sitemaps, section feeds). Fewer polls are wasted, so site_lag and poll_gap fall.

**Measure:**
- 24 h before/after, or split the sites into two parallel groups: found %, p50/p90 publish→report, site_lag, poll_gap, polls with at least 1 first ÷ all polls, requests per new article, source churn per day.
- Log every candidate score and every eviction.

## B. Polling: which source is fastest/best, and what to spend each request on

### 5. Which source to poll next (`worker.go:41` `begin`, `:56` `gain`, `:192` `pick`)
- **Rule:** gain = (decayed firsts + 1) / (decayed hours + 1) × hours since the last poll. Every 10th poll goes to the stalest source.
- **The "first find" credit depends on the polling itself:** the source polled most often gets the firsts, which raises its gain, so it gets polled even more. A genuinely faster but less-polled source can't prove it.
- It ignores per-source **cost** (a 5 MB sitemap vs a 20 KB feed; redirects), **coverage** (articles only this source ever lists) and the observed **site_lag** per source. `split` computes site_lag, but `pick` never uses it.
- The homepage is always `Sources[0]` and is scored the same way as the others, though it costs more and also drives discovery.
- No conditional GET (ETag/Last-Modified), so an unchanged feed costs a full request.

**Industry best practice:**
- **Poisson rate estimation from censored observations.** A proper estimator raises freshness by about 35% over naive counting. For us, a poll where every item is new is censored: some may already have scrolled off. [Cho & Garcia-Molina, TOIT 2003](https://scilit.com/publications/b2283103a7aca47aaee5edac08adc748), [Grimes/Ford/Tassone (Google)](https://www.niss.org/sites/default/files/Tassone_interface6.pdf)
- **For news alerts, minimise the delay from posting to retrieval, not copy freshness.** Sia/Cho beat uniform and freshness-based schedules on 10K feeds. [ICWSM](https://icwsm.org/papers/2--Sia-Cho-Hino-Chi-Zhu-Tseng.pdf)
  - With rate λᵢ and gap Iᵢ, delay = Σλᵢ·Iᵢ/2 → the optimal poll frequency is **fᵢ ∝ √λᵢ** (derived here, not checked against the paper's text).
  - Today's greedy `max λ·Δt` gives f ∝ λ, which over-polls busy sources.
- **Scheduling under a hard per-host cap, with rates learned online:** [Kolobov et al., SIGIR 2019](https://research.microsoft.com/%7Ehorvitz/SIGIR_2019_crawl_under_politeness_constraints.pdf), [NeurIPS 2019](https://papers.NeurIPS.cc/paper_files/paper/2019/file/ad13a2a07ca4b7642959dc0c4c740ab6-Paper.pdf). Google adds an adversarial bandit, which helps most under tight budgets. [Han et al., WWW 2020](https://research.google/pubs/pub48937/)
- **Explore by sampling** (Thompson sampling with a Gamma–Poisson posterior), not by a fixed "every 10th poll". [Russo et al.](https://arxiv.org/abs/1707.02038). Value per unit of budget is the "bandits with knapsacks" setting. [Badanidiyuru et al.](https://arxiv.org/abs/1305.2545)
- **Conditional GET** (ETag / If-Modified-Since → 304). A 304 still counts as a request, but it saves bytes and parsing. [Google caching](https://developers.google.com/search/blog/2024/12/crawling-december-caching)

**Suggested improvement:** (M overall; steps 2–5 are S, about 120 lines; step 1 is M, with a state migration and a seeded RNG in the tests)
1. **Fair credit from visibility intervals.**
   - Each source keeps `Listed`: hashes of the keys in its last good response.
   - An item new to s was visible there in (s.LastOK, now]. A 2 h `Recent` map holds key → earliest interval end `bmin`.
   - Every source whose interval start is before `bmin` may have shown it first: split the credit 1/n among them. An item only one source lists earns that source 1.
   - This ends the self-reinforcement: a rarely polled source has a wide interval, so it still earns credit. Store it as `CreditD` in place of `FirstsD`.
2. **Square-root, cost-aware gain:** `gain = λ̃ · age²/2 / cost`.
   - λ̃ is a draw from Gamma(CreditD+1, HoursD+1), about 15 lines of stdlib code.
   - `cost` is the decayed mean of (1 + hops).
   - age² gives f ∝ √λ.
   - When a poll returns only new items (overflow), double that source's score.
3. **`pick`:**
   - Drop `exploreOne`: the Thompson draw does the exploring.
   - Poll the homepage at least every max(15 min, 8 × 60/rpm), because it drives discovery.
4. **rateTau → 3 h:** at 2–5 rpm, 1 h holds too few events to estimate a rate.
5. **Conditional GET:**
   - Store ETag and Last-Modified on `Source` and send them back.
   - A 304 counts as a good answer: it sets LastOK and lists nothing new, which narrows the intervals at no parse cost.
   - Log the 304 rate.

**Effect:**
- √λ allocation cuts mean poll_gap by about 10–25% when source rates differ 3–30× (a model estimate).
- Fair credit moves polls to sources with lower lag, which should raise found % and lead.

**Measure:**
- Per site: site_lag + poll_gap mean and p50, requests per new article, found % and lead.
- A/B on alternating sites or 6 h blocks, for 48 h or more.
- Log CreditD, cost and 304 % per source.

### 6. How each request is split between kinds (`worker.go:159` `step`)
- **Fixed ratios:** robots.txt first; while discovery is due, 1 request in 3 probes; while the queue is non-empty, every 2nd request fetches an article; the rest poll.
- Not driven by rpm, queue depth or arrival rate. At 2–3 rpm (8 sites) with 14–35 articles/h, the article queue grows without bound.
- **Queue is LIFO** (`fetchArticle` pops the newest), so in a backlog the older articles starve for good, and nothing is ever dropped or aged out.
- Every article is fetched even when the feed already gives the title and a zoned time. There is no option to report from the feed and enrich later.

**Industry best practice:**
- **Value-based scheduling beats a fixed split.** Yandex ECHO studied exactly this: rescanning hubs vs fetching new pages under a fixed crawl rate. The rescan budget is N − Σλ. "Fetch new pages first, rescan only when nothing is pending" reached 0.69 of a 0.72 upper bound; a fixed ½ quota reached 0.59. ECHO-greedy (λ·value·elapsed) is close to our `gain`. [Lefortier et al.](https://arxiv.org/abs/1307.6080)
- **Recrawl and first crawl share one budget;** the cost measure is fetches per new page. [Dasgupta et al.](https://archives.iw3c2.org/www2007/paper592.php.html), [Olston & Najork](https://nowpublishers.com/article/Details/INR-017)
- **cμ rule:** with one server and unit cost, serve the action with the highest expected value per request. [arXiv 2105.13655](https://arxiv.org/abs/2105.13655)
- **Deficit round robin** guarantees each class a long-run share without fixed slot patterns. [DRR](https://en.wikipedia.org/wiki/Deficit_round_robin)
- **Production frontiers use scores and budgets, not ratios:** [Heritrix budgets](https://github.com/internetarchive/heritrix3/wiki/Frontier-queue-budgets), [Frontera](https://frontera.readthedocs.io/en/latest/topics/custom_crawling_strategy.html), [StormCrawler AdaptiveScheduler](https://javadoc.io/static/com.digitalpebble.stormcrawler/storm-crawler-core/2.8/com/digitalpebble/stormcrawler/persistence/AdaptiveScheduler.html)

**Suggested improvement:** (M, about 100 lines plus tests; it needs #16's queue order)
- **Today:** while discovery is due, probe, fetch and poll take 1/3 each. At 2 rpm a discovery round takes about the first 12 minutes of every hour.
- **Step 1: one value per action, in a new `choose(now)`** that replaces `turn%3`/`turn%2`. Keep robots first, and keep today's ratios during setup.
  - fetch: `Vf = q(head.Source)`, where `q` is a per-source EWMA of the share of its fetched items that were `new` (`Source.NewRate`, starting at 0.5, updated after `classify`).
  - poll: `Vp = gain(s) × q(s)`.
  - Fetch iff `Vf ≥ Vp`. Junk (bbc's old, unknown and non-article URLs) then loses to polls.
- **Step 2: poll floor.** Force a poll when the best source is staler than `Tmax = max(3·60/rpm s, 2 min)`.
- **Step 3: discovery as a token bucket** (8/h, at most 3 tokens). Probe only when the moment is quiet (`Vf < 0.2` and `Vp < 0.2`), or when the bucket is full. Never more than one probe in a row.

**Effect:**
- Lower queue_s for real new articles.
- No poll_gap spike at the start of each round.
- Fewer junk fetches.
- About 15% more value than a fixed split, per the ECHO result.

**Measure:**
- Log `vf`, `vp` and `reason` on each line of requests.jsonl.
- Before/after, or A/B over alternating sites in each rpm tier: report_delay p50/p90, queue_s, poll_gap_s, new ÷ article requests, found % and lead.
- A dashboard panel for requests by kind. Unit-test `choose`.

### 16. Starvation: discovery outruns article fetches (`worker.go:159` `step`, `:266` `ingest`, `:294` `fetchArticle`, `worker.go:63` `SiteStats`)
- **Observed:** in the current run, bbc.com always yields more links than we can fetch. The queue and `oldest_s` grow without bound.
- **What happens now:**
  - Nothing applies backpressure. `ingest` queues every unseen same-site link.
  - The queue is LIFO, so the oldest articles wait forever.
  - There is no cap, no age-out, no priority (new and dated vs undated vs likely old), and no drop of links that are not articles.
  - The article share of requests is fixed at about 1/2 (1/3 while discovery is due), not adapted to the queue.
- **Arithmetic for bbc:**
  - At 5 rpm with about half of the requests going to articles, that is about 150 article fetches/h. bbc's expected volume is 8–50 articles/h.
  - So the backlog most likely consists of non-articles (video, sport, live pages, other editions) and old URLs rotating into lastmod-only sitemaps (#1, #2), not real new articles.
  - To check: break down the `articles.jsonl` classes for bbc (old, unknown, failed vs new) and the queued URL patterns in `data/state/bbc.com.json`.
- **Judgement gap:** the queue is not treated as a scarce resource. There is no expected value per queued item, so budget is spent fetching items that turn out "old" or "unknown".

**Diagnosis (bbc):** from an older local snapshot, read-only: `/Users/dave/GIT/EXA/newscrawler/data`, Dec 11, about 55 min. The live run hasn't been checked yet.
- **That window did not starve.** The queue peaked at 6 and `oldest_s` at 1,087 s; queue wait was p50 12 s, p90 184 s. 48 of 49 fetches were `new`. The growth you see is not reproduced here.
- **bbc's real volume is about 50/h, not 8–50/h.** The 3 Google News sitemaps it kept (996 + 989 + 355 items) cover 2 days for about 40 World Service languages: 2,340 items / 48 h ≈ 49/h. Only 16 of the 48 new articles were English. Inflow is therefore 35–50% of capacity, so any burst or loss of capacity tips it into backlog.
- **Waste seen in that hour:**
  - `/watch` (video) and `/live` URLs fetched as articles.
  - Script variants fetched twice: `/simp` + `/trad`, `/cyr` + `/lat`.
  - 5 of 8 sources never had a first find, yet took 144 of 453 sitemap polls. One was `bbcx/video_documentaries_sitemap`: 2,952 video URLs, about 500 KB a poll.
- **Likely burst mechanisms in a long run:**
  1. News sitemaps are capped at 1,000 URLs, so a new `news-4` child appears, and zero-first sources are evicted and replaced after 6 h. Each newly accepted sitemap's baseline exception queues **every unseen item published since runStart**: hundreds at once, many hours into a run.
  2. The lastmod-only `bbcx`/video sitemaps rotate old URLs in (#2).
  3. LIFO buries each burst, so `oldest_s` keeps rising even after inflow returns to normal.
- **Queries to run on the server** (in the run's data directory):
  - `jq -c 'select(.site=="bbc.com")|[.time,.queue,.oldest_s]' data/sites.jsonl | tail -120`
  - `jq -r '.queue[].source' data/state/bbc.com.json | sort | uniq -c`
  - `jq -r '.queue[].url' data/state/bbc.com.json | sed -E 's#https://www.bbc.com/##;s#/[^/]+$##' | sort | uniq -c | sort -rn | head -30`
  - `jq -r '.queue[]|[has("feed_pub"),has("feed_mod")]|@tsv' data/state/bbc.com.json | sort | uniq -c`
  - `jq -r 'select(.site=="bbc.com")|[.source_kind,.class]|@tsv' data/articles.jsonl | sort | uniq -c`
  - `jq -r 'select(.site=="bbc.com")|.discovered_at[0:13]' data/articles.jsonl | uniq -c`
  - `grep 'site=bbc.com' data/crawler.log | grep -E 'source found|source dropped'` (bursts show as `new=N`)
  - `jq -r 'select(.site=="bbc.com")|.status' data/requests.jsonl | sort | uniq -c`

**Industry best practice:**
- **Heritrix per-queue budgets:** a queue retires once its budget is spent, and some URLs are never fetched, by design. [Frontier budgets](https://github.com/internetarchive/heritrix3/wiki/Frontier-queue-budgets)
- **StormCrawler** caps each queue with `fetcher.max.urls.in.queues`. [config](https://stormcrawler.apache.org/docs/3.6.0/configuration.html)
- **Mercator** puts prioritised front queues before the per-host politeness queues. [IR book](https://nlp.stanford.edu/IR-book/html/htmledition/the-url-frontier-1.html). Scrapy orders requests by an explicit priority. [scheduler](https://docs.scrapy.org/en/2.16/topics/scheduler.html)
- **Load shedding:** admit only work that can finish while it is still useful. [AWS](https://aws.amazon.com/builders-library/using-load-shedding-to-avoid-overload)
- **LIFO with age-out:** serve the newest first, and drop backlog past a TTL instead of letting the queue grow. [AWS backlogs](https://aws.amazon.com/builders-library/avoiding-insurmountable-queue-backlogs)

**Suggested improvement:** (M, about 150 lines in worker.go/parse.go; pairs with #1 and #2)
1. **Admission in `ingest`** (`admit(it, s, now) (prio, ok)`):
   - Run the article checks on feed and sitemap items too, with negative segments `/watch/`, `/live/`, `/video/`, `/av/`, `/programmes/`, `/sounds/`, `/topics/`.
   - `key()` merges script variants (`/simp`, `/trad`, `/cyr`, `/lat`, `/amp`).
   - Items dated more than H (e.g. 2 h) before **now** are marked seen without queuing.
   - **The baseline exception becomes "published within H of now", not "since runStart".** This ends the bursts.
2. **Priority queue:**
   - Three bands: dated and fresh → undated homepage → undated lastmod-only. Newest first within a band.
   - Age out items older than H, with a hard cap of about rpm × 30 × H/1h (≈ 300 for bbc).
3. **Shed to `class:"feed_only"`:** an aged-out item emits a record with the feed title and FeedPub. Google News coverage keeps it, and it can be enriched later when the budget is idle.
4. **Adaptive split:** when `oldest_s` exceeds H/2, articles get 2 of 3 requests. Polling of the leading source never drops below 1/3. (#6's value-based `choose` makes this rule unnecessary.)
5. **Metrics:**
   - Add admitted / dropped_nonarticle / dropped_stale / feed_only / dup_variant to `SiteStats`, on the "are we starving?" panel.
   - bbc targets: `oldest_s` p95 under H and flat over 24 h, at least 90% of article fetches `new`, found % not lower.

### 7. Homepage address fallback (`worker.go:213`, `:231` `homeCandidates`)
- 4 fixed address variants are tried in turn until one answers. After that, `s.URL` follows redirects (`:220`).

See #8: one agent covered both. Suggested changes for the fallback (S):
- Pick the first homepage variant from the robots.txt response's final origin.
- Rotate only on a timeout or DNS error, not on a 403 (the same WAF answers every variant).
- Re-enter the fallback after K failures in a row, even once LastOK is set.

Effect: saves 1–3 setup requests per site.

### 8. Fetch policy (`fetch.go`)
- A fixed spoofed Firefox UA. 20 s timeout per hop. 8 MB body cap: large sitemaps are silently truncated, and nothing is logged. Up to 5 redirect hops, each charged to the budget.
- Only 429/503 trigger a cool-off (`fetch.go:91`, `budget.go:90`). 403/WAF challenge pages count as a good answer for budget purposes, and parse as empty.

**Industry best practice:**
- **Conditional GET.** Send back the exact ETag as `If-None-Match` and Last-Modified as `If-Modified-Since`. Send both, since servers differ. A 304 has no body. [RFC 9110 §13](https://www.rfc-editor.org/rfc/rfc9110#section-13), [feedparser](https://feedparser.readthedocs.io/en/stable/http-etag.html)
  - A 304 is still a round trip, so under the task's rule it **costs one request**. It saves bytes, time on the wire and parsing, not budget.
  - No survey of how many feeds or CDNs support it was found.
- **Redirects.** 301 and 308 are permanent and cacheable. 302, 303 and 307 are temporary. [RFC 9110 §15.4](https://www.rfc-editor.org/rfc/rfc9110#section-15.4)
- **Google** slows down on 429, 5xx and timeouts, speeds up gradually after 2xx, and drops URLs that keep returning 404 or 410. [Google](https://developers.google.com/crawling/docs/troubleshooting/http-status-codes)
- **WAF markers.**
  - Cloudflare: `cf-mitigated: challenge`.
  - DataDome: a 403 with `X-DataDome: protected` and `captcha-delivery.com` in the body.
  - Combine several signals. Akamai's markers were not verified.
  - [Cloudflare](https://developers.cloudflare.com/cloudflare-challenges/challenge-types/challenge-pages/detect-response), [DataDome](https://docs.datadome.co/reference/validate-request)
- **User agent.** An honest bot UA names the owner and links to an info URL. [IETF crawler best-practices draft](https://datatracker.ietf.org/doc/draft-illyes-webbotauth-cbcp/), [CCBot](https://commoncrawl.org/faq). A Go TLS client sending a Firefox UA is itself a bot signal to WAFs that check fingerprints.
- **Sitemap size.** A sitemap may be up to 50,000 URLs and 50 MiB uncompressed, so the 8 MB cap (on decompressed bytes) is below what the format allows. [sitemaps.org](https://www.sitemaps.org/faq.html)

**Suggested improvement:** (M overall, about 150–250 lines in fetch.go and worker.go)
1. **A verdict on every answer (S–M):** `ok / not_modified / blocked / gone / server / throttled`.
   - `blocked` (401/403, cf-mitigated, x-datadome, challenge text) calls pushBack with a floor of about 5 min.
   - `server` gets a mild back-off.
   - A source is dropped after N `gone` answers.
   - Effect: no requests spent on a site that is blocking us.
2. **Conditional GET on feeds and sitemaps (S).**
   - Add `ETag` and `LastMod` to `Source`.
   - **`poll` must treat 304 as a good, empty answer.** Today a 304 would count as an error, and on the homepage it would rotate the address.
3. **Caps and timeouts (S).**
   - Read `maxBody+1` and log `truncated`.
   - Stream-parse sitemaps, or raise their cap.
   - `ResponseHeaderTimeout` about 8 s, dial/TLS about 5 s. A dead host then costs about 5 s instead of 20 s.
4. **Redirect memory (M).**
   - Adopt FinalURL only when every hop was a 301 or 308. Today 302/307 targets are adopted too, and they may be consent or geo pages.
   - Learn per-host 301 rewrites (http→https, bare→www, m.→www) and apply them before article fetches.
   - Effect: one request saved per redirected article, worth 30 s of budget at 2 rpm.
5. **An honest bot UA by default,** with a per-site override only where a block has been measured (S).

**Note:** the README says conditional GET and WAF markers were dropped because "they spend budget". That is right about 304 saving no requests, but WAF detection *saves* requests and costs nothing.

**Measure:**
- Add verdict, not_modified, truncated and bytes to requests.jsonl.
- Track: redirect hops as a share of requests, the 304 rate, bytes and fetch_s p50/p95 per poll, minutes spent blocked, found %.

### 9. Budget rules (`budget.go:63` `earliest`)
- **Setup** (first 10 min): 60/min for every site, whatever its rpm (bbc's rpm is 5). Confirm that the task allows this.
- **Steady:** the rpm gap plus a sliding window, with Crawl-delay as a minimum gap capped at 600 s (`discover.go:221`). The mechanics are sound; the policy questions are the setup rate and the Crawl-delay cap.

**Industry best practice:**
- **RFC 9309:**
  - Use your own product token's group, else `*`. Among Allow/Disallow rules, the longest match wins (`*` and `$` are wildcards).
  - A 4xx on robots.txt means crawl freely. A 5xx or network error means **complete disallow**.
  - Cache for at most 24 h, follow at least 5 redirects, parse at least 500 KiB.
  - [RFC 9309](https://www.rfc-editor.org/rfc/rfc9309.html)
- **Google** caches robots.txt for up to 24 h. When it can't be fetched, crawling stops for 12 h. A Dec 2026 secondary source says 429 on robots.txt now counts as a 5xx. [spec](https://developers.google.com/crawling/docs/robots-txt/robots-txt-spec), [ppc.land](https://ppc.land/google-says-a-429-on-robots-txt-halts-crawling-for-12-hours/)
- **Google on 429/500/503:** it *lowers* the rate for the whole host, honours Retry-After, and recovers gradually. [reduce crawl rate](https://developers.google.com/search/docs/crawling-indexing/reduce-crawl-rate)
- **Crawl-delay:** Bing reads it as 1 request per N-second window, Common Crawl obeys it, and Nutch/StormCrawler cap it at 30 s and skip the host above that. [Bing](https://blogs.bing.com/webmaster/2009/08/10/crawl-delay-and-the-bing-crawler-msnbot), [StormCrawler](https://stormcrawler.apache.org/docs/3.6.0/configuration.html)
- **Heritrix** waits delayFactor × the last fetch's duration, clamped between a min and a max. [politeness](https://github.com/internetarchive/heritrix3/wiki/Politeness-parameters)
- **Even spacing:** for random (Poisson) arrivals, the expected detection delay E[G²]/2E[G] is smallest with equal gaps, so polls should be evenly spaced. Bursts only pay off for follow-up fetches right after a poll. [Horvitz et al., SIGIR 2019](https://research.microsoft.com/%7Ehorvitz/SIGIR_2019_crawl_under_politeness_constraints.pdf)

**Suggested improvement:**
- **Note:** task.md explicitly allows 1 req/s during setup, and Crawl-delay already applies then. The setup rate is compliant.
1. **COMPLIANCE GAP: robots.txt Disallow is ignored (S–M).**
   - `parseRobots` reads only Sitemap and Crawl-delay. `firstRobots` crawls everything on a non-200.
   - Fix: parse the `*` group's Allow/Disallow (longest match, `*`, `$`) per host, subdomains included. Check them in `Fetcher.Get` and on every redirect hop, and refuse without spending budget.
   - On 5xx, 429 or network error: block the host except robots.txt, and retry with backoff. On 4xx: allow everything.
   - Measure: replay requests.jsonl against the rules. The target is 0 disallowed URLs, which also shows how often we break the rule today.
2. **Lower the rate after a 429/503, don't just pause (S).**
   - A `scale` field: halve it on each strike (floor 0.25), add back 0.1 per 10 minutes without a strike. `earliest` uses `rpm*scale`.
   - Add ±20% jitter.
   - Count 403/WAF answers (#8) as strikes.
3. **Keep the 600 s Crawl-delay cap, but report it (S).** Show `effective_rpm = min(rpm, 60/delay)` on the dashboard, and warn when the delay exceeds 60/rpm.
4. **Space polls evenly, and let article fetches follow at once (M).**
   - In steady state, the fixed 60/rpm gap is our own choice; the task only caps the count per 60 s.
   - Give article fetches a floor gap of `max(1 s, minGap)`, with the window still enforcing rpm.
   - At 2–3 rpm this saves up to 20–30 s per article.
   - **Confirm with the task owner first** that the limit is a per-minute count, not a rate.

## C. Article parsing: what the article says

### 10. Publish and modified times (`article.go:113-125`, `:141` `publishedKey`/`modifiedKey`, `parse.go:347` `parseTime`, `parse.go:311` `makeItem`)
- **Precedence:** JSON-LD → meta → feed → `<time>`. Sanity checks: year ≥ 2000, and no later than the fetch + 10 min.
- **JSON-LD is read by regex** (`ldPublished`): it takes the first `datePublished` anywhere in any ld+json block, which may belong to a related article, an ItemList, a VideoObject or the WebPage. `@type` is never checked.
- Meta matching is a substring test (`publish`, `updated`), so `article:publisher` etc. are candidates too. These are mostly harmless, since they fail to parse.
- **Zoneless times are rejected outright.** Several sites print only local times (the README admits a low dated %). The site's timezone could be inferred once per site, from feed vs page pairs or the TLD, instead.
- `parseTime` has a fixed layout list: no `+08:00`-less ISO, no fractional-second variants beyond those listed, no localised month names.
- **No cross-check** between sources: the feed time vs the page time, and the published time vs the discovery time (a page "published" after we discovered it, or days before the feed said, is not flagged).
- Modified = the first one that parses, not the latest.
- In feeds: `published` comes from a fixed tag order, and `lastmod` is never treated as a publish proxy, even for news sitemaps that lack `publication_date`.

**Industry best practice:**
- **htmldate** has the best published accuracy: F=0.949 vs newspaper4k 0.810 and goose3 0.706. The gap is mostly recall; precision is similar. [evaluation](https://htmldate.readthedocs.io/en/latest/evaluation.html), [JOSS](https://joss.theoj.org/papers/10.21105/joss.02439)
- **htmldate's order:** URL date → meta/OG → JSON-LD → abbr/time/byline → text, inside min/max bounds, with an explicit "original vs updated" switch. [docs](https://htmldate.readthedocs.io/en/latest/)
- **Localised dates come from small tables,** not NLP: CJK `年月日`/`년월일`, month names in EN/FR/DE/ID/TR. [extractors.py](https://github.com/adbar/htmldate/blob/master/htmldate/extractors.py)
- **newspaper ignores timezones,** so zoneless strings come out as naive times, a known error. [extractors.py](https://github.com/codelucas/newspaper/blob/master/newspaper/extractors.py)
- **Google** recommends a timezone and otherwise guesses one. `publication_date` is the original publish time. [Article](https://developers.google.com/search/docs/appearance/structured-data/article), [News sitemap](https://developers.google.com/search/docs/crawling-indexing/sitemaps/news-sitemap)
- **Proper JSON-LD handling:** flatten `@graph` and arrays, filter by article `@type`, then read the dates. Exact OG keys: `article:published_time`/`article:modified_time`. [decruft](https://docs.rs/crate/decruft/0.1.4/source/src/schema_org.rs), [ogp.me](https://ogp.me/#type_article)
- **Go:** `time.ParseInLocation` plus `import _ "time/tzdata"` embeds the zone database, so it works in a scratch image. [time](https://pkg.go.dev/time#ParseInLocation)

**Suggested improvement:** (steps 1, 2 and 6 are S, about 120 lines; steps 3–5 are M, about 250 lines plus tests; no new dependencies)
1. **Parse JSON-LD properly (`ldDates`).**
   - Unmarshal each block, and walk arrays and `@graph`.
   - Keep NewsArticle/Article/BlogPosting/LiveBlogPosting nodes, preferring the one whose url/@id/mainEntityOfPage matches the canonical.
   - Use WebPage/VideoObject only as a fallback, and the regex only on malformed JSON.
2. **Exact meta keys** instead of substrings.
3. **Read zoneless times:** `parseTimeIn(s, loc) (t, zoned)`.
   - Add ISO and space forms without a zone, `2006/01/02 15:04`, Korean `2006.01.02`, and CJK `年月日`.
   - Convert Arabic-Indic digits, and map ES/PT/FR/TR/ID/AR month names with a table of about 120 entries.
   - `makeItem` uses it too.
4. **Learn each site's zone.**
   - Seed from the site list (sina/eastmoney/ce → Shanghai, udn → Taipei, chosun → Seoul, hurriyet/haberturk → Istanbul, youm7 → Cairo).
   - Learn the offset from zoned vs zoneless pairs of the same article. 5 or more pairs override the seed.
   - Tag inferred times (`meta~inferred`).
5. **Vote instead of taking the first hit.**
   - Group candidates within 2 minutes of each other. Weights: JSON-LD article 3, `article:published_time` 3, feed 2, `<time itemprop>` 2, inferred 1.
   - Reject anything later than `max(fetched, discovered)` + 10 min.
   - Flag `date_conflict` when candidates are more than 1 h apart.
   - When page and feed differ by an exact number of hours, treat it as a zone bug and keep the zoned feed time.
6. **Modified = the latest valid candidate,** and never earlier than published.

**Effect:**
- Dated % should rise on the CN/KR/TR/AR sites (not measured yet).
- Wrong-node JSON-LD dates are removed, and whole-hour zone errors are caught.
- Negative delays drop to almost zero.

**Measure:**
- Add `published_from` and `date_spread_s` to the record.
- Per site: dated %, page/feed agreement within 2 min, the share off by n×1h, publish times after discovery, the inferred share.
- 5 golden fixture pages per site, and a cross-check against Google News timestamps.

### 11. Article classification (`latency.go:57` `classify`)
- **new** = published ≥ runStart; **old** = before it; **unknown** = no zoned time; **failed** = not 200.
- "unknown" is excluded from every latency metric, so the metrics are biased toward the sites and pages that happen to be well dated.
- No "not an article" class: section or video pages that slip through (#1) show up as unknown or old, not as misclassified URLs.

_(One agent covered #11 and #14 together.)_

**Industry best practice:**
- **Measure each clock on its own:** publication, discovery, indexing and delivery. Discovery→delivery is exact. Publish→discovery depends on how good the timestamp is. [Webz.io](https://webz.io/blog/news-api/latency-in-news-apis-publication-time-vs-discovery-time-vs-indexing-time-vs-delivery-time/)
- **Freshness as the user sees it, end to end:** [Google, WWW 2009](https://www.archives.iw3c2.org/www2009/proceedings/pdf/p1129.pdf). Age and freshness for polled copies: [Cho & Garcia-Molina 2000](https://courses.cs.washington.edu/courses/cse591d/00sp/cho.pdf).
- **GDELT uses its own first-seen time** (15-minute batches) as the reference clock, not the date the source prints. [GDELT 2.0](https://blog.gdeltproject.org/gdelt-2-0-our-global-world-in-realtime/)
- **"Appeared between the last check and this check" is interval-censored.** Dropping such cases, or treating them as exact, biases the result. Quantiles of the lower bounds ≤ the true quantile ≤ the same quantile of the upper bounds, which gives valid p50/p90 bounds with no model. [SAS ICLIFETEST](https://support.sas.com/documentation/cdl/en/statug/67523/HTML/default/statug_iclifetest_details01.htm)
- **Article vs non-article:** the cheap strong signals are `og:type=article` and JSON-LD `@type` ∈ {Article, NewsArticle, BlogPosting, ReportageNewsArticle, LiveBlogPosting}. [rs-trafilatura](https://dev.to/murroughfoley/rs-trafilatura-page-type-aware-web-content-extraction-in-rust-2ppf), [schema.org](https://schema.org/Article)

**Suggested improvement:** (M, about 150 lines plus SQL and tests)
1. **A `notarticle` class** (`classify`, plus a new `pageKind(Article)`). Applies when the page answered 200 and:
   - `og:type` is set and is not article, OR
   - the JSON-LD `@type` is CollectionPage/ItemList/WebPage only, OR
   - the canonical is the homepage or a section page, OR
   - the text is under about 300 characters with no title or h1.

   Store the reason in `kind_reason`.
2. **Rename `unknown` to `undated`, and give it bounds instead of dropping it.**
   - The first listing lies in (SourcePrevAt, DiscoveredAt]. Add `list_lo_s = Reported − Discovered` and `list_hi_s = Reported − SourcePrevAt` for new and undated articles. Cap `list_hi_s` when PrevOK is stale.
   - Fill queue, budget wait, fetch and process for undated articles too: they are exact.
3. **Check the dates in `split`.** Add a `pub_check` field: `ok`, `after_discovery` (more than 2 min after discovery: a zone bug) or `stale` (more than 6 h before SourcePrevAt on a never-listed link). When it is not ok, use the listing bounds. A Google News match also tightens the upper bound.
4. **Sightings:** when another source later lists a key already in `Seen`, log `sighting(url, source, at, prev)`. This ranks sources fairly (#5).
5. **Dashboards:**
   - Replace dated % with a class mix (new/undated/old/notarticle/failed %).
   - Add "p50 all [lo–hi] min" over new + undated, and a pipeline p50 (discovered→reported).
   - Keep the publish-based split, labelled "dated only (n)". Add a `pub_check ≠ ok %` column.

**Measure:**
- The gap between the dated-only p50 and the all-articles [lo, hi] p50 shows the bias.
- Sample 20 notarticle and 20 old/undated rows per site by hand.
- Table tests for `classify`/`split`: future publish time, stale publish time, zero prev, undated bounds.

### 12. Content fields (`article.go:41` `parseArticle`, `:177` `mainText`, `:234` `scriptParas`, `:157` `resolveCanonical`)
- **Title:** og:title → `<title>` → h1. **Canonical:** `<link rel=canonical>` → og:url → the final URL.
- **Text:** JSON-LD `articleBody` (by regex), else the densest `<p>` parent, else prose strings found in script JSON. Thresholds: 25 and 80 characters.
- Nothing checks the page itself: paywall stubs, consent or WAF pages and 200-OK error pages are reported as articles.

_(One agent covered #12 and #13 together.)_

**Industry best practice:**
- **Extractor benchmark (text F1):** go-trafilatura 0.960, readeck go-readability 0.947, go-shiori go-readability 0.934, boilerpipe about 0.86. All of them combine metadata, link density and node scoring, not a single "densest `<p>`" rule. [ScrapingHub benchmark](https://github.com/scrapinghub/article-extraction-benchmark)
- **go-trafilatura v2** is a native Go port, but heavy: it needs Go 1.26 and a language-ID model, and takes about 11 ms per page. Good as an offline oracle, not as a dependency. [go-trafilatura](https://github.com/markusmobius/go-trafilatura)
- **Title:**
  - Order: JSON-LD `headline` → og:title → `<title>`.
  - Strip the site name: split on ` | - – — / » ·` and keep the segment that matches og:title/h1, or the longest one with 3 or more words.
  - [Readability.js](https://github.com/mozilla/readability/blob/main/Readability.js)
- **Canonical pitfalls:** relative canonicals, several canonicals (Google then ignores all of them), canonicals in `<body>`, landing or paginated pages that point to another article. [Google](https://developers.google.com/search/blog/2013/04/5-common-mistakes-with-relcanonical)
- **Paywalls are declared** with `isAccessibleForFree:false` plus a `hasPart` cssSelector. [Google](https://developers.google.com/search/docs/appearance/structured-data/paywalled-content)
- **Soft 404s are judged from content.** Cloudflare marks challenges with `cf-mitigated: challenge`. [Google](https://developers.google.com/search/docs/crawling-indexing/http-network-errors), [Cloudflare](https://developers.cloudflare.com/cloudflare-challenges/challenge-types/challenge-pages/detect-response)
- **Hydration JSON:** `#__NEXT_DATA__`, `self.__next_f.push`. On Arc sites: `content_elements[type=text].content`. [scrapfly](https://scrapfly.io/blog/how-to-scrape-hidden-web-data/), [Arc ANS](https://dev.arcxp.com/concepts/content-model-ans/understanding-arc-native-specification-ans/)
- **WHATWG encoding sniffing:** BOM → HTTP charset → a 1024-byte `<meta>` prescan → autodetect → locale default, re-decoding if a late `<meta>` turns up. [WHATWG §13.2.3](https://html.spec.whatwg.org/multipage/parsing.html#determining-the-character-encoding)

**Suggested improvement:** improve in-house with zero new dependencies, and use go-trafilatura only offline as the reference. (M overall)
1. **Charset bug in `decode` (S, #13).**
   - Confirmed in x/net v0.65.0: `charset.DetermineEncoding` checks UTF-8 over the first 1024 bytes only. A page with no header charset and an ASCII-only first 1 KB falls back to **windows-1252**, which garbles CJK, Korean and Arabic text.
   - Fix: keep a certain result (BOM or header). Else use UTF-8 if `utf8.Valid` holds over the whole body. Else rescan 64 KB for `<meta charset>`. Else use a per-site default (GBK for .cn).
2. **XML bug in `parseXML` (S, #13).**
   - `encoding/xml` aborts on invalid UTF-8 or a C0 control character even with `Strict=false`. One stray `\x0b` silently drops every later item in the feed.
   - Fix: decode to UTF-8 first (XML declaration, else the HTTP charset, which is ignored today). Strip C0 characters other than tab, LF and CR. Rewrite the declared encoding as UTF-8.
3. **Structured JSON instead of regex (M).**
   - Parse ld+json, `@graph` and arrays; keep `*Article` nodes. Read headline, url, articleBody and isAccessibleForFree (shared with #10).
   - Use targeted hydration paths (`__NEXT_DATA__` pageProps, Arc `content_elements`) instead of the generic text regex.
   - The `<p>` scorer also takes `li`, `blockquote` and `<br>` text, and down-weights link density.
4. **Title and canonical (S).**
   - Title order: JSON-LD headline → og:title → `<title>` with the site name stripped → h1.
   - Ignore a canonical that is conflicting, sits in `<body>`, points to another domain, or fails the article check.
5. **`Article.Verdict` (S–M):** one of `ok|paywall|challenge|consent|soft404|thin`.
   - Signals: isAccessibleForFree, `cf-mitigated`, "Just a moment", Didomi/OneTrust markers with little text, an error title, a redirect to the root.
   - Use script-aware thresholds (300 runes Latin / 150 CJK).
   - `classify` stops counting non-ok records as successes.

**Effect:**
- No more garbled CJK, Korean and Arabic text.
- No silently truncated feeds.
- Text for chosun and other script-rendered sites.
- An honest count of real articles.

**Measure:**
- A golden corpus of about 20 pages per site with headers, run as a table test in `parse_test.go`.
- A separate tool with its own `go.mod` scores text F1 against go-trafilatura. Target: F1 ≥ 0.93.
- Per site: field fill rate, the rate of U+FFFD or Latin-1 characters in CJK text, and the verdict distribution.

### 13. Charset and XML kind detection (`parse.go:21` `decode`, `:226` `parseXML`)
- The kind comes from the root element only. Gzip is sniffed. A non-strict decoder is used.

See #12: one agent covered both. **Two real bugs were found:**
1. **Encoding fallback:** `charset.DetermineEncoding` only checks the first 1 KB for UTF-8. A page with no header charset and an ASCII-only first KB is decoded as windows-1252, which garbles CJK, Korean and Arabic text.
2. **Truncated feeds:** `encoding/xml` aborts on a single invalid UTF-8 byte or C0 control character, even in non-strict mode. Every item after it is silently dropped.

Both are S fixes.

## D. Measurement: how we judge ourselves

### 14. Latency attribution (`latency.go:74` `split`)
- site_lag = published → the source's previous good read. poll_gap = the rest of the time until discovery.
- The split is only as good as `PublishedAt` (#10) and the "first source" credit (#5).

See #11: one agent covered both. In short:
- Add listing-window bounds (`list_lo_s`/`list_hi_s`) for every article.
- A `pub_check` falls back to the bounds when the publish time is inconsistent.
- Sightings give fair first-source credit.
- The dashboards report p50 [lo–hi] over all articles, plus a pipeline latency from discovery to report.

### 15. Google News reference (`gnews.go`)
- **Matching:** normalised title keys (whole title, and cut at the first and last separator), with keys under 8 characters dropped. Filters: `headline()`, repeated titles, templated tails (`titleTail`, at least 3 shared). Window: 6 h down to 30 min ago. Thresholds: at least 10 items, at least 10 leads.
- **Editions:** the hard-coded tables `siteEditions` and `tldEditions` (`gnews.go:447-461`).
- Found % treats Google's set as the truth. Title drift (headlines edited after publication) shows up as "missed".

**Industry best practice:**
- **Google News RSS search is undocumented.**
  - `when:` takes h/d/m. Each answer holds **at most 100 items**, with no pagination. `hl`/`gl`/`ceid` choose the edition.
  - sina (p90 625/h) and indiatimes (271/h) can exceed 100 items an hour, so their reference set is silently cut off.
  - [newscatcher](https://newscatcherapi.com/blog/google-news-rss-search-parameters-the-missing-documentaiton), [FiveFilters](https://www.fivefilters.org/?p=3885)
- **`pubDate`'s meaning is undocumented.** Treat it as a second clock, not as Google's first listing. [Apify](https://apify.com/devilscrapes/google-news-scraper.md)
- **The publisher URL can be recovered from Google's link.**
  - Old `CBMi…` ids are base64 protobuf that decode offline.
  - New `AU_yqL…` ids (since July 2024) take `GET /rss/articles/{id}` then `POST batchexecute?rpcids=Fbv4je`. This is undocumented and 429-prone.
  - [gist](https://gist.github.com/huksley/bc3cb046157a99cd9d1517b32f91a99e), [GoogleNewsDecoder](https://hexdocs.pm/google_news_decoder/GoogleNewsDecoder.html)
- **Near-duplicate titles:** character-shingle Jaccard (about 0.8 on trigrams; bigrams for CJK), and MinHash/LSH at scale. Short headlines and paraphrases are the weak spots. [Lyra](https://mattilyra.github.io/2017/05/23/document-deduplication-with-lsh.html), [arXiv 2210.04261](https://arxiv.org/abs/2210.04261)
- **GDELT DOC 2.0** (`domain:`, ArtList, a `seendate` per article, updated every 15 min, no key) can serve as a second reference. It is Western-biased with known gaps. [GDELT DOC 2.0](https://blog.gdeltproject.org/gdelt-doc-2-0-api-debuts/)
- **Benchmarks match by URL,** and score freshness by time-decayed value. [WeBrowse](https://arxiv.org/pdf/1602.06678), [Timely crawling](https://arxiv.org/pdf/1307.6080)

**Suggested improvement:** (M overall; steps 1, 3, 4 and 5 are S, the resolver and GDELT are M)
1. **`parseGNews`:** read `<link>`/`<guid>` into a `GID`. Flag `Capped` when an answer has 95 or more items.
2. **`resolveGID`:**
   - Decode `CBMi` offline. Batch `AU_yqL` ids, about 10 per call.
   - Resolve only items still unmatched by title at `refMargin`. One call every 20–30 s, and stop at the first 429.
   - Persist the URL in gnews.jsonl. Both calls go to news.google.com, so `onlyHost` still holds.
3. **`addOurs`/`match`:** index our URL and canonical (normalised) and match by URL first, then by title keys.
4. **`fuzzyMatch`:**
   - Trigram Jaccard ≥ 0.75 (bigrams for CJK), at least 12 runes, within 12 h.
   - Report it as a separate `found_fuzzy` and leave found_pct alone: Jaccard would match the existing city/town negative pair.
5. **`RefStats`:**
   - Split into found_url, found_title, found_fuzzy, missed_url and unresolved.
   - Log miss URLs, not titles.
   - Add `lead_pub`.
6. **Optional:** a GDELT client on its own guarded host. A three-way overlap estimates what Google itself misses, which weakens the "Google is ground truth" assumption.

**Effect:**
- Edited headlines, title/h1 mismatches and CJK separator quirks become matches. A few points of found % move from false misses to found (an estimate), and more sites reach the lead threshold.
- `Capped` shows when sina's and indiatimes' found % comes from a truncated sample.

**Validate:**
- Replay gnews.jsonl and articles.jsonl offline under title only / URL+title / plus fuzzy.
- Hand-label 50 cases of each new match type.
- Unit tests: a CBMi decode, URL normalisation pairs, a fuzzy positive, the negative pair still unmatched.

## E. Per-site knowledge, scattered and hard-coded
- `sites.txt` carries only the domain and rpm. Site-specific knowledge lives in code comments and tables: bbc, chosun, ce.cn, antaranews and hurriyet in `discover.go`/`worker.go`/`article.go`, and `siteEditions` in `gnews.go`.
- There is no per-site profile (timezone, article URL pattern, best source, overrides) that is learned or set by hand, and no per-site report of what discovery decided and why.

**Industry best practice:**
- **Fundus:** a short declarative spec per publisher: domain, sources (RSS, Sitemap, NewsMap, each with a filter), url_filter, languages, headers. Parsers carry `VALID_UNTIL`. [how to add a publisher](https://github.com/flairnlp/fundus/blob/master/docs/how_to_add_a_publisher.md), [paper](https://arxiv.org/abs/2403.15279)
- **ftr-site-config:** one small file per domain only where autodetection fails; every other site falls back to autodetection. [ftr-site-config](https://github.com/fivefilters/ftr-site-config)
- **Heritrix sheets:** override only the named settings, by domain prefix, on top of the defaults. [configuring jobs](https://heritrix.readthedocs.io/en/latest/configuring-jobs.html)
- **Nutch AdaptiveFetchSchedule:** learned per-host values stay clamped by manual min/max. [Nutch](https://nutch.apache.org/documentation/javadoc/api/org/apache/nutch/crawl/AdaptiveFetchSchedule.html)
- **Zyte:** ML extraction instead of per-site rules at scale (a vendor claim). [Zyte](https://docs.zyte.com/zyte-api/usage/extract.html)
- **One structured, queryable record per decision:** the Heritrix crawl.log, Elastic's crawler event logs with deny reasons. [Heritrix](https://heritrix.readthedocs.io/en/latest/operating.html), [Elastic](https://www.elastic.co/guide/en/enterprise-search/current/crawler-events-logs-reference.html)

**Suggested improvement:**
- **Correction to the inventory:**
  - The only real per-site table is `siteEditions`/`tldEditions`. The site names elsewhere are comments with examples, not branches.
  - `main.go` drops the p10/p90 columns of sites.txt.
  - Decisions are logged only as free-text slog lines.
1. **Schema:** add `Profile` to `state`. Each field is `{value, n, conf, from: default|learned|manual, at}`. A learned value applies only once `n` reaches a threshold.

   | Field | Feeds |
   |---|---|
   | `tz` | #10, #11 |
   | `edition` (moved from gnews.go) | #15 |
   | `article_shapes` (path signatures with article/non-article counts) | #1, #3, #16 |
   | `deny_prefixes` (at least 20 fetches, 0 articles) | #1, #16 |
   | `date_sources` (parse/agree rates, `lastmod_is_pub`) | #2, #10 |
   | `url_norm` | #2 |
   | `best_source`, `yield_per_h` vs p10/p90 | #4, #5, #6 |
   | `home_url`, `waf_seen` | #7, #8 |
   | `crawl_delay` | #9 |
   | `gnews_match`, `title_tail` | #15 |

2. **Overrides:**
   - An optional `overrides.json` keyed by domain, with the same field names.
   - Manual values win, but the learner keeps updating and any disagreement is flagged. Manual min/max bounds work like Nutch's.
   - It starts out holding just the editions.
3. **Surfacing:**
   - Write `data/profiles/<site>.json` on each save.
   - Turn the slog decision lines into a `decisions.jsonl` / `crawler_decisions` stream (`{time, site, decision:"#4 accept", subject, why, numbers}`), including profile changes.
   - Add a "Profile and decisions" table to the Site dashboard.
4. **Measure:**
   - 0 hard-coded site literals in Go.
   - A decision record for every source and every eviction.
   - Per site, before/after: unknown %, non-article fetch %, found %.
5. **Effort: M.**
   - Phase 1 (S, about 1 day): struct, overrides loader, moving the editions, profile file, decision stream.
   - Phase 2 (M): the learners, built with #1, #2 and #10.

---

## Recommended order to rework (updated after the research)

**1. Stop bbc-style starvation: S pieces, about a day.**
- #16 baseline exception: "published within H of now", not "since runStart". This ends the queue bursts when a new sitemap is accepted.
- #1 step 1: a negative article filter on *all* sources (`/watch/`, `/live/`, `/video/`, `/tag/`…).
- #2 `key()` normaliser, plus script variants (`/simp`/`/trad`, `/cyr`/`/lat`) and URL-date/lastmod "old" rules.
- #16 priority queue with age-out, shedding aged-out items to a `feed_only` record.
- Verify on the server with the jq queries in #16.

**2. Real bugs and compliance: S each.**
- #13 encoding: UTF-8 pages decoded as windows-1252.
- #13 XML: one bad byte truncates a feed.
- #9 robots.txt Disallow is ignored (a compliance gap).
- #8 a 304 would count as an error; WAF/403 answers are read as good.

**3. Timestamps (#10): JSON-LD parsed by `@type`, zoneless times read with a per-site zone, a vote across candidates.** Everything downstream depends on it.

**4. Honest measurement.**
- #11/#14: `notarticle`, `undated` with bounds, `pub_check`.
- #12 page verdict.
- #15: URL matching and a `Capped` flag. Google News caps answers at 100, so sina's and indiatimes' found % comes from a truncated sample.
- Do this before tuning step 5, so the tuning can be measured.

**5. Scheduling.**
- #6 value-based `choose` (fetch iff Vf ≥ Vp, a poll floor, discovery as a token bucket).
- #5 fair credit from visibility intervals, plus √λ cost-aware gain.
- #4 best-wins source slots.
- #3 sitemap children by lastmod, section pages as sources.
- Then #9 step 4: even polls with immediate follow-up fetches. **Confirm the rpm interpretation with the task owner first.**

**6. E per-site profile and decision stream.** Phase 1 (S) can go in alongside step 1, so every change after it is visible. Phase 2 (the learners) is built with #1, #2 and #10.
