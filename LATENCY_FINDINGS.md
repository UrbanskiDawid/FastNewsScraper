# Discovery latency: findings

**Date:** 2026-12-11 (about 01:45 UTC)
**Data:** the deployed crawler (`ubuntu@52.38.96.87`, `~/news-crawler/data/`), current run started 2026-12-10 10:04 UTC (about 15.5 h of data).
**Inputs:** `articles.jsonl`, `stats.jsonl`, `sources.jsonl`. Per-site article lists with latency are in `/home/ubuntu/articles_20261211-0142/<site>.csv` on the server.

**Delay** = `discovered_at − published_at`, counted only for `class: new` articles (published after the run started), in minutes. See METRICS.md.

## Summary

- **The median delay of about 6 minutes on the slow sites comes from the sites, not from the crawler.** On those sites the best source is already checked every few seconds to a minute; links simply appear on it minutes after the publish time the site stamps.
- **Every site uses 100% of its budget**, so polling more often is not an option. Waiting to download an article doesn't add to the delay either, because the delay is measured from when the link was first seen.
- **Where a site has a good feed or news sitemap, the delay is already about 1–2 minutes.** The slow sites are the ones where discovery found only the homepage, or only slow sources.
- **To get faster we need faster sources**, such as "latest news" lists and JSON endpoints that discovery doesn't look for today. Polling the same sources harder won't help.

## Delay per site (`new` articles only)

| site | rpm | articles | new | p50 min | p90 min | best source |
|---|---|---|---|---|---|---|
| newindianexpress.com | 2 | 155 | 116 | 0.4 | 2.5 | news sitemap |
| youm7.com | 3 | 1140 | 917 | 1.0 | 5.5 | homepage |
| antaranews.com | 10 | 983 | 411 | 1.2 | 2.0 | RSS `terkini.xml` |
| biobiochile.cl | 2 | 472 | 248 | 1.3 | 2.2 | homepage |
| cnnbrasil.com.br | 2 | 373 | 248 | 1.3 | 20.0 | homepage |
| eldiario.es | 3 | 449 | 283 | 1.3 | 2.7 | Google News sitemap |
| indiatimes.com | 15 | 81 | 39 | 1.6 | 2.0 | 48-hour sitemap |
| hoodline.com | 5 | 1546 | 1257 | 2.1 | 4.2 | RSS |
| bbc.com | 5 | 149 | 59 | 2.5 | 52.1 | homepage |
| elmundo.es | 2 | 277 | 190 | 3.1 | 5.7 | homepage |
| chosun.com | 10 | 1316 | 1049 | 3.6 | 7.1 | news sitemap |
| mediapart.fr | 2 | 273 | 135 | 3.6 | 11.6 | homepage |
| haberturk.com | 5 | 1208 | 782 | 4.2 | 7.5 | Google News sitemap |
| udn.com | 5 | 991 | 845 | 4.8 | 108.9 | gnews sitemap |
| hurriyet.com.tr | 5 | 239 | 94 | 5.0 | 276.0 | homepage (only source) |
| ce.cn | 3 | 349 | 188 | 5.2 | 24.4 | homepage (only source) |
| eastmoney.com | 3 | 862 | 589 | 5.7 | 56.3 | homepage (only source) |
| sina.com.cn | 30 | 3836 | 3074 | 6.2 | 36.6 | homepage |
| zaobao.com.sg | 2 | 253 | 197 | 8.1 | 51.4 | homepage |

The p10 delay (the delay the fastest 10% of new articles beat) is about 0.5–1 min on many sites. That is close to the fastest the budget allows.

## Evidence that the delay is on the site's side

### sina.com.cn: the clearest case
- The homepage is polled **205 times per 10 min**, about once every 3 s, which is 69% of the budget. Our side adds at most about 3 s.
- Yet the median delay of homepage-found articles is **6.9 min** for articles whose publish time comes from JSON-LD, and 3.2 min for those whose time comes from meta tags.
- So links reach the homepage about 3–7 min after their stamped publish time.
- Most new articles are on `k.sina.com.cn` (1,756) and `finance.sina.com.cn` (675), which appear on the homepage late. There are 492 on `cj.sina.com.cn` and only 38 on `news.sina.com.cn`.
- Its other sources are a few `sinanews.sina.cn` topic sitemaps. They show almost nothing new. Articles found through sitemaps had p50 delays of 379–596 min, which looks like old articles being re-listed.

### The best source per site comes close to the floor

| site | source | p50 delay | polls in last 10 min |
|---|---|---|---|
| newindianexpress.com | news sitemap | 0.4 min | |
| youm7.com | homepage | 0.9 min | |
| antaranews.com | RSS feed | 1.2 min | |
| eldiario.es | Google News sitemap | 1.3 min | |
| udn.com | `gnews_contents/2/1` sitemap | 1.8 min | 15 (30% of budget) |
| chosun.com | news sitemap | 3.7 min | 64 (65% of budget) |

### Sources differ widely within a site

| site | source | p10 | p50 | p90 (min) |
|---|---|---|---|---|
| udn.com | homepage | 13.9 | 34.6 | 247.5 |
| udn.com | gnews sitemap | 0.5 | 1.8 | 86.2 |
| udn.com | RSS | 5.4 | 12.5 | 22.6 |
| zaobao.com.sg | homepage | 2.1 | 3.6 | 6.7 |
| zaobao.com.sg | sitemap | 7.8 | 30.0 | 52.7 |
| cnnbrasil.com.br | homepage | 0.4 | 1.0 | 4.7 |
| cnnbrasil.com.br | RSS | 3.8 | 13.5 | 29.7 |
| youm7.com | homepage | 0.4 | 0.9 | 2.4 |
| youm7.com | RSS | 0.6 | 7.0 | 18.3 |

The scheduler already moves polls to the faster source, so these slow sources don't hurt the result much. They still take a share of the budget.

### Sites where discovery found only the homepage
- **ce.cn**: 1 active source (homepage), 90% of the budget, p50 5.2 min.
- **eastmoney.com**: 1 active source (homepage), p50 5.7 min. Its publish time comes from text on the page (`published_source: text`), so it is less precise. There was also a 68-article fetch backlog, which doesn't affect the delay.
- **hurriyet.com.tr**: 1 active source (homepage), p50 5.0 min, p90 276 min.

### The p90 tails
The long p90 values (hurriyet 276 min, udn 109 min, eastmoney 56 min, bbc 52 min) mostly come from wrong or old publish times, or from articles the site added to a source late. They don't come from slow polling. Use the median to judge speed.

## What would make it faster

1. **Find faster sources for the slow sites (biggest gain).** Chinese portals publish "latest news" pages and JSON lists that usually update within seconds. Examples are a sina rolling-news list and eastmoney's live 24/7 market news. Discovery (`internal/crawl/discover.go`) only looks for RSS, Atom and sitemaps, so it never finds these.
   - *Not verified yet.* Next step: poll each candidate for a while and compare when an article appears there against its publish time.
   - sina.com.cn and eastmoney.com alone account for about 3,700 of the roughly 10,700 new articles.
2. **Give less budget to sources that are never first.** That budget can go to the best source. This helps udn.com and haberturk.com, where the best source gets only 30–40% of requests. It doesn't help sina.com.cn, whose homepage is already checked every 3 s.
3. **Split the delay into our part and the site's part.** *Done and deployed 2026-12-11.* Each new article now carries `poll_gap_s` (time since the finding source's previous good answer: the most our polling added) and `site_lag_s` (the rest: the least the site took). The split is shown on the *Discovery latency per site* dashboard panel. See METRICS.md, *Discovery delay*. Once a few hours of data have built up after the deploy, re-check the claims above against it: on sina.com.cn we expect a poll gap of seconds and a site lag of minutes.
