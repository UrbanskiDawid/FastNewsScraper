# Golden-reference evaluation: article detection and extraction

Run 2026-12-11 on all 19 sites in `sites.yaml`, 2,480 reference records.

```sh
go run ./cmd/goldeneval                          # summary table
go run ./cmd/goldeneval -site <domain> -v        # one site, every miss listed
go run ./cmd/goldeneval -json eval/results.json  # numbers as JSON
```

The evaluator runs the crawler's own code, unchanged, on pages from third-party datasets
in `eval/golden/<site>/`:

| metric | crawler code | question |
|---|---|---|
| URL guess | `page.LooksLikeArticle` | does the URL look like an article? |
| page kind | `page.ParseArticle` + Learner `Classify` | is the fetched page judged an article? |
| title | `ParseArticle` title / `og:title` | does it match the reference title? |
| date (day) / (±2m) | `measure.ResolvePublished` | same day / same minute as the reference publish time |
| main text F1 | `page.MainText` | token-level F1 against the reference body text |

`(n)` = how many records the metric was computed on. OVERALL is the mean of URL guess,
page kind F1, title, date (day) and main text F1, over the metrics a site has data for.

## Full results

| site | records | URL guess | page kind acc | page kind F1 | title | date (day) | date (±2m) | main text F1 | **OVERALL** |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| antaranews.com | 262 | 100.0% (262) | 100.0% (37) | 100.0% (37) | 100.0% (37) | 97.3% (37) | — | 95.8% (37) | **98.6%** |
| bbc.com | 182 | 100.0% (35) | 65.7% (35) | 78.6% (35) | 100.0% (1) | 100.0% (1) | — | 87.8% (177) | **93.3%** |
| biobiochile.cl | 125 | 100.0% (125) | 100.0% (40) | 100.0% (40) | 100.0% (40) | 100.0% (30) | — | 91.6% (40) | **98.3%** |
| ce.cn | 108 | 100.0% (108) | 100.0% (108) | 100.0% (108) | 100.0% (108) | 100.0% (108) | 100.0% (108) | 86.4% (108) | **97.3%** |
| chosun.com | 1 | 100.0% (1) | 100.0% (1) | 100.0% (1) | — | 100.0% (1) | — | — | **100.0%** |
| cnnbrasil.com.br | 300 | 100.0% (300) | 100.0% (40) | 100.0% (40) | 97.5% (40) | 100.0% (40) | 100.0% (40) | 93.4% (40) | **98.2%** |
| eastmoney.com | 1 | — | — | — | — | — | — | 19.4% (1) | **19.4%** |
| eldiario.es | 8 | 100.0% (8) | 100.0% (8) | 100.0% (8) | 100.0% (5) | 100.0% (1) | 100.0% (1) | 76.1% (5) | **95.2%** |
| elmundo.es | 2 | 100.0% (2) | 100.0% (2) | 100.0% (2) | 100.0% (1) | 100.0% (1) | — | 93.6% (1) | **98.7%** |
| haberturk.com | 300 | 99.7% (300) | 100.0% (38) | 100.0% (38) | 71.1% (38) | 100.0% (38) | 97.4% (38) | 74.7% (38) | **89.1%** |
| hoodline.com | 27 | 100.0% (27) | 100.0% (26) | 100.0% (26) | 100.0% (18) | 88.9% (18) | — | 93.9% (18) | **96.6%** |
| hurriyet.com.tr | 300 | 100.0% (100) | 100.0% (5) | 100.0% (5) | 100.0% (26) | 95.2% (21) | 95.2% (21) | 94.6% (26) | **98.0%** |
| indiatimes.com | 3 | — | — | — | — | — | — | 97.0% (3) | **97.0%** |
| mediapart.fr | 4 | 100.0% (2) | 100.0% (2) | 100.0% (2) | — | 0.0% (1) | — | — | **66.7%** |
| newindianexpress.com | 260 | 100.0% (260) | 100.0% (37) | 100.0% (37) | 100.0% (37) | 100.0% (26) | — | 87.0% (37) | **97.4%** |
| sina.com.cn | 6 | — | — | — | — | — | — | 73.6% (6) | **73.6%** |
| udn.com | 20 | 100.0% (19) | 100.0% (19) | 100.0% (19) | 100.0% (18) | 95.0% (20) | 100.0% (18) | 77.2% (18) | **94.4%** |
| youm7.com | 271 | 100.0% (270) | 100.0% (39) | 100.0% (39) | 100.0% (39) | 100.0% (39) | 100.0% (39) | 98.2% (40) | **99.6%** |
| zaobao.com.sg | 300 | 100.0% (300) | 100.0% (37) | 100.0% (37) | 100.0% (37) | 40.5% (37) | — | — | **85.1%** |
| **ALL (pooled)** | **2480** | **100.0% (2119)** | **97.5% (474)** | **98.7% (474)** | **97.3% (445)** | **93.3% (419)** | **99.2% (265)** | **88.4% (595)** | **95.5%** |

### Reference data per site

| site | sources | kind of truth | notes |
|---|---|---|---|
| antaranews.com | HF esteler-ai/idn-news-az | dataset extraction | |
| bbc.com | WCEB (cetd, dragnet, cleaneval, cleanportaleval, l3s-gn1, google-trends-2017, readability, scrapinghub), WCXB, WebMainBench, trafilatura eval | human-annotated main text | mostly 2007–2013 layouts; the only 2 explicit `not_article` pages in the whole set |
| biobiochile.cl | molina2025 capstone dataset | dataset extraction | |
| ce.cn | ISPRAS news-page-dataset (zh-cn) | human-annotated | |
| chosun.com | htmldate eval (mediacloud 2020) | human date | 1 record |
| cnnbrasil.com.br | HF celsowm/cnn_news_ptbr | dataset extraction | |
| eastmoney.com | WebMainBench | human-annotated main text | 1 record, a fund data page, not news |
| eldiario.es | NoticIA, Fundus test data, SemEval-2022 task 8 | mixed | 8 records |
| elmundo.es | NoticIA, htmldate eval | mixed | 2 records |
| haberturk.com | TR-News | dataset extraction | reference title = page `<h1>` |
| hoodline.com | stanford-oval/ccnews, DealRevue (URLs) | CC-News extraction; HTML from Wayback | new in this run |
| hurriyet.com.tr | CC-News tr 2017, Turkish news summarization (RSS) | dataset extraction; HTML from Wayback | new in this run, 26 pages with HTML |
| indiatimes.com | WebMainBench | human-annotated main text | 3 records |
| mediapart.fr | ezPAARSE platforms, htmldate eval | mixed | 4 records |
| newindianexpress.com | vblagoje/cc_news | CC-News extraction; HTML from Wayback | new in this run |
| sina.com.cn | WebMainBench | human-annotated main text | 6 records, mostly stock data pages, not news |
| udn.com | ISPRAS news-page-dataset (zh-tw), htmldate eval | human-annotated | new in this run |
| youm7.com | WebMainBench, Arabic Billion Words | mixed | |
| zaobao.com.sg | Kaggle ceshine YACND | dataset metadata | its dates are 1 day late, see below |

Details, licences and caveats: `eval/golden/<site>/SOURCE.md`.

## Findings

### 1. Article detection is very good, but only half of it is tested

- **URL guess is 100.0%** on 2,119 records (1 miss).
- **Page kind is 98.7% F1** on 474 pages.

Outside bbc.com there are no page-kind misses; the 12 bbc.com misses are covered under D and G below.

The weak point is **the evaluation, not the crawler**: of 474 labelled pages, only **2 are
`not_article`** (bbc.com/news and bbc.com/news/technology). So the
numbers show that real articles are recognised (recall). They say almost nothing about
whether home, section, tag, video or gallery pages are rejected (precision), which matters most
for a crawler that discovers links from homepages. One of those 2 negatives is already a
miss: **`https://www.bbc.com/news/technology` was judged an article**
(props `declared title text`).

### 2. Many reported misses are reference errors, not crawler errors

- **zaobao.com.sg date, 40.5%: the reference is wrong.** All 22 misses are
  the same pattern: the reference date is exactly one day *after* the date the crawler finds.
  The crawler's date agrees with both the page's JSON-LD and the date in the URL
  (`story20190101-…` → got 2019-01-01, reference says 2019-01-02). The Kaggle dataset most
  likely stored a crawl or day-shifted date. Real zaobao date accuracy: about 100%.
- **Other single date misses are probably reference errors too.**
  - hoodline `4-top-options-for-cheap-caribbean-eats…`: the page's JSON-LD says 01-15, the reference 01-04.
  - hurriyet `dolunay-5-…`: JSON-LD 07-31, reference 07-30.
  - antaranews `produksi-gula-…`: JSON-LD 09-28, reference 09-19.
- **udn.com text** (`/news/story/122663/8087095`): the crawler's text is exactly the article;
  the reference also includes the "related stories" teasers under it.
- **cnnbrasil title:** the reference wording differs from the page ("antes da" vs "antes de").
- **eastmoney.com (19.4%) and sina.com.cn (73.6%):** the pages are a fund data sheet and
  stock-exchange rule pages, not news. They should not count towards a news score.

**Estimate without the known reference errors:** date (day) is about **99%**
(about 3 real misses of 419), and pooled OVERALL is about **97%**.

### 3. Real crawler problems

| # | problem | evidence | size |
|---|---|---|---|
| A | **Main text picks the copyright disclaimer on ce.cn** | all 17 ce.cn text misses extract exactly 579 characters: the "中国经济网版权及免责声明" footer, not the article. It wins when the article is shorter than the footer. ce.cn pages have no `<h1>` | 17 / 108 ce.cn pages (16%) |
| B | **The title is the SEO `<title>`, not the headline** | haberturk: the reference title equals the page's `<h1>` on every checked miss. The crawler returns the `<title>`, with " - Son Dakika Haberleri - Habertürk" left on and often reworded for SEO ("Doğurganlık aşısı yolda" vs h1 "Doğurganlık aşısı bulundu: …") | 11 / 38 haberturk; probably affects other sites that rewrite `<title>` |
| C | **Main text takes in too much** | haberturk: 14,144 characters extracted vs 1,924 in the reference. It includes the "Giriş: … Güncelleme: …" line, "Yazı Boyutu / Küçük Normal Orta Büyük", "Paylaş", "GÜNÜN ÖNEMLİ MANŞETLERİ" and related headlines. Same pattern on cnnbrasil (2,611 vs 1,126) and hurriyet (520 vs 376) | haberturk text F1 74.7% |
| D | **Listing page judged an article** | `bbc.com/news/technology` → article | 1 of 2 negatives |
| E | **No date found on old layouts** | hoodline 2018 page (Wayback 2019 copy), city.udn.com user blog: `got=0001-01-01` | 2 pages |
| F | **Wrong `<time>` chosen** | mediapart blog: took `<time>2019-07-30</time>` (probably a comment or a later date); the reference is 2019-06-27 and the URL has `260619` | 1 page |
| G | **Old BBC `.stm` pages rejected** | 11 news.bbc.co.uk 2007 pages: no JSON-LD or og tags, only `text` evidence | 11 pages, old layout only |
| H | **Short-id URL not guessed as an article** | `haberturk.com/kultur-sanat/haber/7913-analiz` | 1 URL |

### 4. Opinion

- **The crawler finds articles well.** Recognising an article from its URL and its page is
  close to perfect on every site that has data. The current templates of every site score 100%.
- **Most of what is left is extraction quality.** Main text F1 of 88% is the weakest number,
  and it is dragged down by two concrete, fixable bugs (A and C).
- **Detection itself may matter more for the crawler's goal (finding new articles
  fast).** Yet the one question that is still open is whether non-article pages are kept
  out, and the golden set cannot answer it today.
- **Trust in the reference varies.** bbc.com, ce.cn, udn.com and the htmldate, NoticIA and
  WebMainBench records are human-annotated. hoodline, hurriyet, newindianexpress, haberturk,
  cnnbrasil, antaranews and zaobao come from automatic extractors or metadata: a "silver"
  reference with its own errors (section 2). Several sites rest on 1–8 records
  (chosun, eastmoney, eldiario, elmundo, indiatimes, mediapart, sina), so their scores mean little.

## Recommended fixes

In priority order.

1. **Build a not_article test set (precision of detection).** This is the biggest gap.
   - Label 20–50 home, section, tag, author, video and gallery pages per site.
   - The crawler's own `requests.jsonl` / state already hold the URLs it polled as sources and
     the pages the Learner rejected. Archived copies of those, checked by hand, would do.
   - WCXB also has more `listing` pages.
   - Then fix **D** (`/news/technology` judged an article): for example require more than
     `declared title text` when the page has many same-site article links.
2. **Main text: drop site-wide boilerplate blocks (A).**
   - Do for text blocks what `SharedParts` already does for title parts: a block whose text
     repeats on several pages of the same site is boilerplate (the ce.cn disclaimer).
   - Cheap stopgap: lower the score of blocks with 版权 / 免责声明 / copyright / ©.
3. **Main text: stop at the end of the article body (C).**
   - Cut at share/font-size widgets and "related/most read" headings.
   - Penalise blocks with high link density or short headline-like lines.
   - Prefer the `articleBody` from JSON-LD when it is present and long enough.
4. **Title: emit the headline, not the raw `<title>` (B).**
   - Use `<h1>` when it is a substantial part of, or close to, `og:title`/`<title>`.
   - Otherwise use `TitleHeadline()` to strip the site and section suffix.
   - Or keep `title` as it is and add a `headline` field. Either way, also update `titleMatch` in goldeneval to accept the h1.
5. **Clean the reference data.**
   - zaobao: replace the published date with the URL date (`storyYYYYMMDD`), or drop it.
   - Exclude non-news pages (eastmoney fund page, sina stock pages) from the score, or label them `not_article`; that also adds negatives for item 1.
   - Mark the 4 single date disagreements (section 2) as known reference errors.
6. **Lower priority (old layouts, single cases):**
   - **E:** fall back to a byline date near the h1 when there is no meta or JSON-LD.
   - **F:** prefer a `<time>` inside the article header over one further down.
   - **H:** short numeric ids in `/haber/NNNN-slug`.
   - **G:** BBC `.stm` pages; the live site does not use them.
7. **Grow the small sets** (chosun, eastmoney, elmundo, eldiario, indiatimes, mediapart,
   sina) to at least 30 current-layout articles each, so their scores mean something.

## Appendix: every miss

Output of `go run ./cmd/goldeneval -v`; text and title misses are cut short.

```
antaranews.com
  published  want=2023-09-19 got=2023-09-28T22:19:52+07:00 (jsonld)  /berita/3748254/produksi-gula-pg-semboro-…
bbc.com  (page kind TP=22 FP=1 FN=11 TN=1)
  text       f1=0.06 got 2785 runes, want 88349   (no URL)
  text       f1=0.00 got 0 runes, want 1156       (no URL)
  text       f1=0.03 got 328 runes, want 13496    (no URL)
  text       f1=0.31 got 4905 runes, want 26129   (no URL)
  text       f1=0.46 got 6915 runes, want 23543   (no URL)
  text       f1=0.37 got 6413 runes, want 28487   (no URL)
  text       f1=0.42 got 2637 runes, want 725     bbc.co.uk/commissioning/contacts/index.shtml?…
  text       f1=0.25 got 361 runes, want 69       bbc.co.uk/news/in-pictures-18967511
  page-kind  article got=not_article props=[text] news.bbc.co.uk/2/hi/middle_east/7113419.stm
  page-kind  article got=not_article props=[text] news.bbc.co.uk/sport2/hi/tennis/7178456.stm
  page-kind  article got=not_article props=[text] news.bbc.co.uk/sport2/hi/cricket/7185056.stm
  page-kind  article got=not_article props=[]     news.bbc.co.uk/sport2/low/football/eng_prem/7165572.stm
  page-kind  article got=not_article props=[text] news.bbc.co.uk/2/hi/uk_news/northern_ireland/7095803.stm
  page-kind  article got=not_article props=[text] news.bbc.co.uk/2/hi/middle_east/7185602.stm
  page-kind  article got=not_article props=[text] news.bbc.co.uk/2/hi/asia-pacific/7164089.stm
  page-kind  article got=not_article props=[text] news.bbc.co.uk/sport1/hi/football/teams/l/liverpool/7177191.stm
  page-kind  article got=not_article props=[text] news.bbc.co.uk/2/hi/uk_news/7178193.stm
  page-kind  article got=not_article props=[text] news.bbc.co.uk/2/hi/middle_east/7127451.stm
  page-kind  article got=not_article props=[text] news.bbc.co.uk/1/hi/uk/7127050.stm
  page-kind  not_article got=article props=[declared title text]  www.bbc.com/news/technology
  text       f1=0.39 got 1369 runes, want 3272    stage.bbc.com/sport/cricket/scorecard/ECKE1220531
  text       f1=0.03 got 652 runes, want 43479    bbc.com/bitesize/topics/zdgj6rd/articles/zd9tywx
  text       f1=0.48 got 92 runes, want 315       test.bbc.com/food/recipes/charentaismelonprosc_7353/shopping-list
  text       f1=0.01 got 162 runes, want 1128     stage.bbc.com/sport/football/teams/real-madrid/top-scorers
  text       f1=0.11 got 344 runes, want 6049     bbc.com/bbcthree/article/b6384560-…
ce.cn  (all 17: the 579-rune copyright disclaimer extracted)
  text f1=0.12 want 226  finance.ce.cn/fe/gdxw/202401/07/t20240107_38856549.shtml
  text f1=0.10 want 524  finance.ce.cn/fe/gdxw/202401/04/t20240104_38853645.shtml
  text f1=0.09 want 517  finance.ce.cn/fe/gdxw/202312/18/t20231218_38833006.shtml
  text f1=0.11 want 234  finance.ce.cn/fe/gdxw/202312/07/t20231207_38821285.shtml
  text f1=0.04 want 64   finance.ce.cn/stock/gsgdbd/202309/30/t20230930_38735253.shtml
  text f1=0.18 want 378  intl.ce.cn/qqss/202310/19/t20231019_38755895.shtml
  text f1=0.15 want 298  intl.ce.cn/qqss/202310/19/t20231019_38755894.shtml
  text f1=0.18 want 313  intl.ce.cn/qqss/202310/19/t20231019_38755889.shtml
  text f1=0.20 want 301  intl.ce.cn/qqss/202310/19/t20231019_38755884.shtml
  text f1=0.21 want 404  intl.ce.cn/qqss/202310/19/t20231019_38755879.shtml
  text f1=0.12 want 215  intl.ce.cn/qqss/202310/11/t20231011_38744827.shtml
  text f1=0.17 want 315  intl.ce.cn/qqss/202310/08/t20231008_38739622.shtml
  text f1=0.16 want 295  intl.ce.cn/qqss/202309/28/t20230928_38733512.shtml
  text f1=0.14 want 185  intl.ce.cn/qqss/202309/28/t20230928_38733508.shtml
  text f1=0.19 want 330  intl.ce.cn/qqss/202309/28/t20230928_38733476.shtml
  text f1=0.14 want 142  intl.ce.cn/qqss/202309/27/t20230927_38732282.shtml
  text f1=0.04 want 77   intl.ce.cn/qqss/202309/26/t20230926_38730189.shtml
cnnbrasil.com.br
  title  want="Milan x PSG: Torcedor é esfaqueado antes da partida da Champions"
         got ="Milan x PSG: Torcedor é esfaqueado antes de partida da Champions | CNN Brasil"
  text   f1=0.49 got 2611 runes, want 1126  /entretenimento/taylor-swift-no-brasil-…
eastmoney.com
  text   f1=0.19 got 202 runes, want 350  fund.eastmoney.com/f10/cwzb_007268.html
haberturk.com
  published  want=2017-12-24T08:14 got=2017-12-24T15:35:16+03:00 (jsonld)  /istanbul-da-kar-yagisi-…-1767690
  title  want="AK Parti'de 3 dönem kuralı değişiyor"  got="Ak Parti'de tüzük değişikliği: 3 dönem kuralında bazı istisnalar geliyor - Haberler Habertürk"
  text   f1=0.05 got 569 runes, want 3259   /polemik/haber/45261-yayinevi-saniklari-…
  title  want="'Kök hücre'ye özel izin"  got="Tam gün yasası Prof. Dr. Ayhan Attar"
  title  want="Mart ayında sadece dolar yatırımcısı güldü!"  got="Martta dolar yatırımcısı sevindi"
  title  want="AK Parti 29. İstişare ve Değerlendirme Toplantısı bugün başlıyor"  got="… yarın başlıyor - Son Dakika Haberleri Habertürk"
  text   f1=0.48 got 2360 runes, want 758   /bodrum-ertugrul-firkateyni-…-2145013
  title  want="Uçuşta stresi tetikleyen 10 neden"  got="Uçuşta stresin tetikleyen 10 neden - Son Dakika Ekonomi Haberleri - Habertürk"
  url-guess  article guessed=false  /kultur-sanat/haber/7913-analiz
  title  want="Dünyada sadece 40 kişinin yakalandığı hastalığı karnındaki bebeğiyle yendi"  got="… mesane kanserini … - Habertürk Son Dakika Haberleri"
  title  want="Türkiye'de sanayinin dijitalleşmesi için inovasyonu 'tır'a yükledi"  got="Schneider Electric İnovasyon Tır'ı Türkiye turuna çıktı - Teknoloji ve Bilim Haberleri - Habertürk"
  text   f1=0.18 got 5044 runes, want 546   /schneider-electric-inovasyon-tiri-…-2522738-teknoloji
  title  want="Son dakika: Cumhurbaşkanı Erdoğan Adli Yıl Açılışı'nda konuştu"  got="… önemli açıklamalar - Son Dakika Haberleri Habertürk"
  title  want="Doğurganlık aşısı bulundu: Aralarında Türk bilim insanı da var!"  got="Doğurganlık aşısı yolda - Habertürk Son Dakika Haberleri"
  text   f1=0.41 got 1598 runes, want 426   /gundem/haber/1153385-gaziantepte-4-isid-militani-olduruldu
  title  want="Kadın çalışanların gece mesaileriyle ilgili yönetmelikte değişiklik"  got="Kadınların gece çalışma saatlerinde düzenlemeye gidildi - İş-Yaşam Haberleri"
  title  want="Dolar 5.75'i test ediyor"  got="Dolar son dakika... Dolarda Suriye hareketliliği! 2 Ekim dolar kuru - Haberler - Döviz Haberleri"
  text   f1=0.45 got 963 runes, want 280    /ekonomi/teknoloji/haber/40269-uzayda-turk-izi
  text   f1=0.23 got 14144 runes, want 1924 /kultur-sanat/haber/835421-bazen-birinin-cesareti-…
hoodline.com
  published  want=2018-12-27 got=none        /2018/12/new-korean-spot-seoul-taco-debuts-in-hyde-park
  published  want=2020-01-04 got=2020-01-15T14:57:26-08:00 (jsonld)  /2020/01/4-top-options-for-cheap-caribbean-eats-in-washington
hurriyet.com.tr
  published  want=2017-07-30T17:14:10 got=2017-07-31T13:29:24+03:00 (jsonld)  /dolunay-5-yeni-bolum-fragmani-heyecanlandirdi-40535378
  text   f1=0.15 got 520 runes, want 376  /dogan-medya-centeri-isgal-savunmasi-darbe-girisimi-aklima-gelmedi-40543234
mediapart.fr
  published  want=2019-06-27 got=2019-07-30 (<time>)  blogs.mediapart.fr/elba/blog/260619/violences-policieres-…
sina.com.cn
  text   f1=0.41 got 54331 runes, want 207933  vip.stock.finance.sina.com.cn/corp/go.php/vCI_CorpRule/stockid/601869.phtml
  text   f1=0.25 got 34653 runes, want 247701  money.finance.sina.com.cn/corp/go.php/vCI_CorpRule/stockid/603018.phtml
udn.com
  text   f1=0.46 got 244 runes, want 829  udn.com/news/story/122663/8087095   (reference includes related teasers)
  published  want=2020-04-17 got=none  city.udn.com/67926/6950016
zaobao.com.sg  (all 22: reference = crawler date + 1 day; crawler matches JSON-LD and the URL date)
  story20190101-920311, story20181219-917102, story20190114-923914, story20190101-920324,
  story20190530-960816, story20181212-915239, story20190326-943303, story20190522-955744,
  story20181220-917352, story20190422-950667, story20181217-916514, story20181222-917941,
  story20190110-922704, story20190530-960813, story20190307-937967, story20190105-921469,
  story20190812-980184, story20190326-943306, story20181227-918615, story20181221-917633,
  story20190107-921967, story20181227-919005
```
