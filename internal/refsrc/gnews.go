package refsrc

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"exa-crawler/internal/page"
	"exa-crawler/internal/sites"
)

// GNews polls Google News RSS search: site:<domain> when:1h, in the site's
// own edition (language and country). It lists at most 100 items, ordered by
// relevance, so busy sites can be truncated (Poll's capped). The links are
// Google redirects, so items are matched by title; the seen time is the
// first poll that listed the item.
type GNews struct {
	Client *http.Client
	Base   string        // default https://news.google.com/rss/search
	Every  time.Duration // per-site poll interval, default 5 min
}

// GNewsCap is the most items Google News returns for one query.
const GNewsCap = 100

func (g *GNews) Name() string              { return "gnews" }
func (g *GNews) Interval() time.Duration   { return or(g.Every, 5*time.Minute) }
func (g *GNews) Gap() time.Duration        { return 3 * time.Second }
func (g *GNews) Resolution() time.Duration { return g.Interval() }
func (g *GNews) Lookback() time.Duration   { return time.Hour }

// edition is a Google News edition: hl, gl, ceid.
type edition struct{ hl, gl, ceid string }

// editions by site, checked by hand to return the site's articles (zaobao
// returns nothing in the zh-Hans edition, only in the English one).
var siteEditions = map[string]edition{
	"sina.com.cn": {"zh-CN", "CN", "CN:zh-Hans"}, "eastmoney.com": {"zh-CN", "CN", "CN:zh-Hans"}, "ce.cn": {"zh-CN", "CN", "CN:zh-Hans"},
	"udn.com":       {"zh-TW", "TW", "TW:zh-Hant"},
	"chosun.com":    {"ko", "KR", "KR:ko"},
	"youm7.com":     {"ar", "EG", "EG:ar"},
	"bbc.com":       {"en-GB", "GB", "GB:en"},
	"haberturk.com": {"tr", "TR", "TR:tr"}, "indiatimes.com": {"en-IN", "IN", "IN:en"}, "newindianexpress.com": {"en-IN", "IN", "IN:en"},
	"antaranews.com": {"id", "ID", "ID:id"},
	"zaobao.com.sg":  {"en-SG", "SG", "SG:en"},
}

// tldEditions is the fallback by country-code TLD.
var tldEditions = map[string]edition{
	"cn": {"zh-CN", "CN", "CN:zh-Hans"}, "tw": {"zh-TW", "TW", "TW:zh-Hant"}, "hk": {"zh-HK", "HK", "HK:zh-Hant"},
	"kr": {"ko", "KR", "KR:ko"}, "jp": {"ja", "JP", "JP:ja"}, "in": {"en-IN", "IN", "IN:en"}, "id": {"id", "ID", "ID:id"},
	"tr": {"tr", "TR", "TR:tr"}, "eg": {"ar", "EG", "EG:ar"}, "es": {"es", "ES", "ES:es"}, "fr": {"fr", "FR", "FR:fr"},
	"de": {"de", "DE", "DE:de"}, "it": {"it", "IT", "IT:it"}, "br": {"pt-BR", "BR", "BR:pt-419"}, "pt": {"pt-PT", "PT", "PT:pt-150"},
	"cl": {"es-419", "CL", "CL:es-419"}, "mx": {"es-419", "MX", "MX:es-419"}, "ar": {"es-419", "AR", "AR:es-419"},
	"uk": {"en-GB", "GB", "GB:en"}, "sg": {"en-SG", "SG", "SG:en"}, "au": {"en-AU", "AU", "AU:en"},
}

func editionFor(domain string) edition {
	if e, ok := siteEditions[domain]; ok {
		return e
	}
	if e, ok := tldEditions[domain[strings.LastIndex(domain, ".")+1:]]; ok {
		return e
	}
	return edition{"en-US", "US", "US:en"}
}

// QueryURL is the RSS search request for one site.
func (g *GNews) QueryURL(domain string) string {
	base := g.Base
	if base == "" {
		base = "https://news.google.com/rss/search"
	}
	e := editionFor(domain)
	q := url.Values{}
	q.Set("q", "site:"+domain+" when:1h")
	q.Set("hl", e.hl)
	q.Set("gl", e.gl)
	q.Set("ceid", e.ceid)
	return base + "?" + q.Encode()
}

func (g *GNews) Poll(ctx context.Context, site sites.Site) ([]Item, bool, error) {
	body, _, err := get(ctx, g.Client, g.QueryURL(site.Domain))
	if err != nil {
		return nil, false, err
	}
	items, err := ParseGNews(body, site.Domain)
	return items, listed(body, "<item>") >= GNewsCap, err
}

type gnRSS struct {
	Items []struct {
		Title   string `xml:"title"`
		Link    string `xml:"link"`
		PubDate string `xml:"pubDate"`
		Source  struct {
			URL  string `xml:"url,attr"`
			Name string `xml:",chardata"`
		} `xml:"source"`
	} `xml:"channel>item"`
}

// ParseGNews reads a Google News RSS answer. Items from another site are
// dropped (site: is a search hint, not a filter), the " - Publisher" suffix
// is cut from titles, and titles repeated within one answer are dropped:
// those are pages that share one generic title (sina's comment pages,
// "新浪跟帖_新浪网"), not articles. SeenAt is left zero: the caller stamps
// the first poll that listed the item.
func ParseGNews(body []byte, domain string) ([]Item, error) {
	var r gnRSS
	if err := xml.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("gnews: %w", err)
	}
	var out []Item
	count := map[string]int{}
	for _, it := range r.Items {
		if it.Source.URL != "" {
			if u, err := url.Parse(it.Source.URL); err != nil || !page.SameSite(u, domain) {
				continue
			}
		}
		title := strings.TrimSpace(it.Title)
		if n := strings.TrimSpace(it.Source.Name); n != "" {
			title = strings.TrimSpace(strings.TrimSuffix(title, " - "+n))
		}
		pub, _ := time.Parse(time.RFC1123, strings.TrimSpace(it.PubDate))
		if pub.IsZero() {
			pub, _ = time.Parse(time.RFC1123Z, strings.TrimSpace(it.PubDate))
		}
		out = append(out, Item{Ref: "gnews", Site: domain, URL: strings.TrimSpace(it.Link), Title: title, PublishedAt: pub.UTC()})
		count[NormTitle(title)]++
	}
	kept := out[:0]
	for _, it := range out {
		if k := NormTitle(it.Title); k != "" && count[k] == 1 {
			kept = append(kept, it)
		}
	}
	return kept, nil
}
