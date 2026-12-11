package refsrc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"exa-crawler/internal/page"
	"exa-crawler/internal/sites"
)

// GDELT polls the GDELT DOC 2.0 API: every article GDELT saw on the site in
// the last Window, newest first, with seendate = when GDELT saw it (its
// 15-minute batch). GDELT asks for at most one request every 5 s.
type GDELT struct {
	Client *http.Client
	Base   string        // default https://api.gdeltproject.org/api/v2/doc/doc
	Every  time.Duration // per-site poll interval, default 15 min
	Window time.Duration // timespan of each query, default 45 min (overlaps the interval)
}

const gdeltMax = 250 // the API's cap on records per query

func (g *GDELT) Name() string              { return "gdelt" }
func (g *GDELT) Interval() time.Duration   { return or(g.Every, 15*time.Minute) }
func (g *GDELT) Gap() time.Duration        { return 6 * time.Second }
func (g *GDELT) Resolution() time.Duration { return 15 * time.Minute }
func (g *GDELT) Lookback() time.Duration   { return g.window() }
func (g *GDELT) window() time.Duration     { return or(g.Window, 45*time.Minute) }
func or(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// QueryURL is the DOC API request for one site. domain: also matches longer
// domains that contain the name; Poll keeps only the site's own hosts.
func (g *GDELT) QueryURL(domain string) string {
	base := g.Base
	if base == "" {
		base = "https://api.gdeltproject.org/api/v2/doc/doc"
	}
	q := url.Values{}
	q.Set("query", "domain:"+domain)
	q.Set("mode", "artlist")
	q.Set("format", "json")
	q.Set("maxrecords", fmt.Sprint(gdeltMax))
	q.Set("timespan", fmt.Sprintf("%dmin", int(g.window().Minutes())))
	q.Set("sort", "datedesc")
	return base + "?" + q.Encode()
}

func (g *GDELT) Poll(ctx context.Context, site sites.Site) ([]Item, bool, error) {
	body, _, err := get(ctx, g.Client, g.QueryURL(site.Domain))
	if err != nil {
		if _, perr := ParseGDELT(body, site.Domain); perr == ErrThrottled {
			err = ErrThrottled
		}
		return nil, false, err
	}
	items, err := ParseGDELT(body, site.Domain)
	return items, listed(body, `"url"`) >= gdeltMax, err
}

type gdeltResp struct {
	Articles []struct {
		URL      string `json:"url"`
		Title    string `json:"title"`
		SeenDate string `json:"seendate"`
		Domain   string `json:"domain"`
	} `json:"articles"`
}

// ParseGDELT reads an artlist JSON answer. The API answers a plain-text
// "Please limit requests…" when called too often: that is ErrThrottled. An
// empty result is "{}".
func ParseGDELT(body []byte, domain string) ([]Item, error) {
	b := bytes.TrimSpace(body)
	if len(b) == 0 || b[0] != '{' {
		if bytes.Contains(bytes.ToLower(b), []byte("limit requests")) {
			return nil, ErrThrottled
		}
		return nil, fmt.Errorf("gdelt: not JSON: %.120q", b)
	}
	var r gdeltResp
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("gdelt: %w", err)
	}
	var out []Item
	for _, a := range r.Articles {
		u, err := url.Parse(strings.TrimSpace(a.URL))
		if err != nil || u.Host == "" || !page.SameSite(u, domain) {
			continue
		}
		seen, err := time.Parse("20060102T150405Z", a.SeenDate)
		if err != nil {
			continue
		}
		out = append(out, Item{Ref: "gdelt", Site: domain, URL: u.String(), Title: strings.TrimSpace(a.Title), SeenAt: seen.UTC(), ByURL: true})
	}
	return out, nil
}

// listed counts the records in an answer before any filtering: the
// occurrences of a tag that each record has once.
func listed(body []byte, tag string) int { return bytes.Count(body, []byte(tag)) }
