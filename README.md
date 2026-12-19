# newscrawler

**Fresh news from around the world, the moment it's published, and you can watch every step.**

newscrawler keeps an eye on news sites in 14 countries and 9 languages. It
picks up each new article within minutes, reads it, and saves it, ready to
search. It stays polite to every site it visits. And it doesn't work like a
black box: you can see what it's doing, live, down to a single request.

![The live view: one circle per news site, newest articles streaming in on the right](docs/img/live.gif)

<sub>The live view opening: sites with no recent news pop, the rest inflate to their share of the news, and new articles drop in on the right as they're found.</sub>

---

## What you get

- 📰 **Every new article, structured.** Title, full text, language, publish time,
  where it was found, and when it arrived.
- ⚡ **Fast.** Feeds, sitemaps and homepages are checked continuously, so new
  articles turn up in minutes, not hours.
- 🌍 **Worldwide out of the box.** Sina, Chosun, BBC, Hürriyet, Youm7, El Mundo,
  CNN Brasil, Mediapart, Zaobao and 10 more. Adding a site takes one line.
- 🤝 **Polite by design.** Each site has its own request limit, and `robots.txt`
  is always obeyed. Sites see a well-behaved visitor, not a flood.
- 🔭 **Fully observable.** Live page, dashboards, logs and request-level traces,
  all included and running from minute one.
- 📦 **One command to run.** `./deploy.sh` starts everything on your laptop or
  on a server.

---

## Watch the news arrive

Open the **live view** and the world's news streams past. On the left, every
site is a circle. Each new article pumps its site's circle up, quiet sites
slowly deflate, and a site that goes silent for long enough pops. On the right
is a timeline of every article as it's found, newest on top, up to 10,000 of
them. Point at the list and it holds still, so you can open anything that
catches your eye.

![The live view on a wide screen](docs/img/live.jpg)

Over a few minutes you can see which newsrooms are busiest: here Sina, Hoodline
and Habertürk lead, while smaller sites tick along.

![Close-up of the site circles](docs/img/live-circles.png)

---

## See how it's doing, at a glance

A ready-made dashboard opens with a plain-language guide: what a "stage" is,
what a "queue" is, and what to look for. Every chart has a short note above
it, so you don't need to be an engineer to read it.

![The dashboard: a reading guide, then work per minute and requests per site](docs/img/dashboard-top.jpg)

**How much work, and how fast.** Every step of the job, from waiting for a
site's go-ahead to saving the article, reports how often it runs and how long
it takes. Each download is broken into its parts: finding the server,
connecting, encryption, waiting for the reply, and receiving the page.

![Step latency and the download breakdown](docs/img/dashboard-latency.jpg)

**Where it's waiting.** Waiting lines between the workers and how busy each
worker is show the bottleneck straight away. A line that keeps growing means
the worker after it can't keep up.

![Waiting lines and busy workers](docs/img/dashboard-queues.jpg)

**How late, and what failed.** How long after publishing an article is spotted
and saved, plus failed downloads per site. One site refusing every request
stands out immediately.

![Article delays and failed downloads per site](docs/img/dashboard-delays-errors.jpg)

---

## Zoom in on one site

Pick a site at the top, and every chart shows just that site. Here it's
`sina.com.cn`: its request rate against its limit, and a download breakdown
showing exactly where each request spends its time.

![The dashboard filtered to sina.com.cn](docs/img/dashboard-site.jpg)

---

## Follow a single article

Every article leaves a trail. Its log entry says where it came from, when it
was published, when it was found and when it was saved:

![One article's log entry](docs/img/logs-article.jpg)

One click on **View Trace** shows that article's whole journey: waiting for
the site's go-ahead, the download (with its reply time), reading the page, the
hand-offs between workers, and saving. Fifteen steps, each timed.

![The trace of one article, step by step](docs/img/trace.jpg)

---

## Every article, ready to query

Articles go straight into a database built for analytics. Ask anything with
plain SQL in the browser:

```sql
-- Who publishes the most, and in how many languages?
SELECT site, count() AS articles, uniq(language) AS languages, max(stored_at) AS latest_article
FROM articles GROUP BY site ORDER BY articles DESC;
```

![Articles per site, answered in 0.01 seconds](docs/img/clickhouse-sites.jpg)

```sql
-- The newest headline from every site
SELECT stored_at, site, language, title
FROM articles ORDER BY stored_at DESC LIMIT 1 BY site;
```

![The newest headline from each of 18 sites, in 8 languages](docs/img/clickhouse-latest.jpg)

Or search the full text of every article:
`SELECT site, title FROM articles WHERE text ILIKE '%election%'`.

---

## Run it

You need Docker.

```sh
./deploy.sh              # start everything here
./deploy.sh user@server  # or copy it to a server and start it there
```

That's it. `deploy.sh` creates the logins once, starts the crawler, the article
database and the monitoring, and sets up the dashboard. It prints where to
open each part:

| What | Where |
|---|---|
| Live view | http://127.0.0.1:8090 |
| Dashboards, logs and traces | http://127.0.0.1:5081 |
| Article database (SQL in the browser) | http://127.0.0.1:8123/play |

Everything listens on the machine itself only. To reach it from your other
devices, put it on your private network with
[Tailscale](https://tailscale.com): `tailscale serve --bg --https 8090 http://127.0.0.1:8090`.

Want different sites? Edit [`sites.txt`](sites.txt): one site per line, with
how many requests a minute it may get.

---

## Built on great open source

newscrawler is a small Go program that stands on the shoulders of excellent
open-source projects. Huge thanks to them all.

| Project | What it does here |
|---|---|
| [**NATS JetStream**](https://nats.io) | The message bus between the workers. Work survives restarts, and each worker runs at its own pace. Runs embedded inside the crawler. |
| [**ClickHouse**](https://clickhouse.com) | Stores every article, compressed, and answers questions across all of them in milliseconds. |
| [**OpenObserve**](https://openobserve.ai) | One place for the dashboards, logs and traces, in a single lightweight container. |
| [**OpenTelemetry**](https://opentelemetry.io) | The open standard every measurement, log line and trace is recorded in, so the data isn't tied to any one tool. |
| [**Go**](https://go.dev) | The crawler itself: one small, fast, static binary. |
| [**Docker Compose**](https://docs.docker.com/compose/) | Starts the whole stack with one command. |
| [**Tailscale**](https://tailscale.com) | Optional: private, encrypted access to the web pages from anywhere. |

And the Go libraries that do the heavy lifting:
[go-trafilatura](https://github.com/markusmobius/go-trafilatura) (article text extraction),
[go-htmldate](https://github.com/markusmobius/go-htmldate) (publish dates),
[gofeed](https://github.com/mmcdole/gofeed) (RSS and Atom),
[goquery](https://github.com/PuerkitoBio/goquery) (HTML),
[robotstxt](https://github.com/temoto/robotstxt) (robots.txt),
[purell](https://github.com/PuerkitoBio/purell) (URL normalisation),
[clickhouse-go](https://github.com/ClickHouse/clickhouse-go) and
[nats.go](https://github.com/nats-io/nats.go).

---

## Under the hood

![newscrawler architecture: news sites, the crawler's four roles over NATS JetStream, ClickHouse, and what you open through Tailscale](docs/img/architecture.svg)

One Go binary does the work in four roles that never wait on each other: the
**scheduler** decides what to fetch and when, **fetchers** make the requests,
**parsers** read what came back, and the **sink** stores articles in
ClickHouse. They pass work through NATS JetStream, so nothing is lost on a
restart. Every step reports to OpenObserve as it happens.

How the pipeline works, every measurement, the dashboard internals and the
article table are described in [**docs/TECHNICAL.md**](docs/TECHNICAL.md).
