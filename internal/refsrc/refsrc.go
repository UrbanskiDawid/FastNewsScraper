// Package refsrc measures the crawler against outside references ("golden
// sources"): news aggregators that list a site's articles independently of
// us, each with its own time of first sight. It is evaluation only. It talks
// only to the aggregators' own hosts (never to a crawled site, whose budget
// every request would count against) and nothing it learns goes back to the
// crawler: it only reads the crawler's articles.jsonl.
//
// Two references are built in:
//   - gdelt: the GDELT DOC 2.0 API (domain:<site>), seen time = GDELT's
//     seendate, in 15-minute batches.
//   - gnews: Google News RSS search (site:<site> when:1h), seen time = the
//     first poll that listed the item, so within one poll interval.
package refsrc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"exa-crawler/internal/sites"
)

// Item is one article as a reference lists it.
type Item struct {
	Ref         string    `json:"ref"`  // gdelt, gnews
	Site        string    `json:"site"` // sites.yaml domain
	URL         string    `json:"url"`  // publisher URL (gdelt); Google redirect link (gnews)
	Title       string    `json:"title"`
	SeenAt      time.Time `json:"seen_at"`               // when the reference first had it
	PublishedAt time.Time `json:"published_at,omitzero"` // its publish time, when it gives one (gnews pubDate)
	// ByURL: the URL is the publisher's, so it can be matched by URL;
	// otherwise only by title.
	ByURL bool `json:"by_url,omitempty"`
	// Baseline: listed on the first poll of the site (or the first after a
	// gap), so when the reference got it is unknown. Without a seen time of
	// its own (gnews), such an item counts for volume but not for who was
	// first.
	Baseline bool `json:"baseline,omitempty"`
}

// Source is one reference.
type Source interface {
	Name() string
	// Interval is how often each site is polled.
	Interval() time.Duration
	// Gap is the least time between two requests to the reference.
	Gap() time.Duration
	// Resolution is how precise SeenAt is: leads smaller than this are ties.
	Resolution() time.Duration
	// Lookback is how far back the first poll of a site reaches.
	Lookback() time.Duration
	// Poll returns what the reference lists for the site now. SeenAt is set
	// by the reference when it has one; otherwise it is zero and the caller
	// uses the time of the first poll that listed the item. capped is true
	// when the answer hit the reference's item cap: it may have left out
	// some of the site's articles.
	Poll(ctx context.Context, site sites.Site) (items []Item, capped bool, err error)
}

// ErrThrottled means the reference asked us to slow down: back off.
var ErrThrottled = errors.New("throttled by reference")

// userAgent is generic on purpose: it says what the client is, not who runs it.
const userAgent = "news-reference-eval/1.0 (+evaluation of a news crawler; low rate)"

// allowedHosts are the only hosts refwatch may contact. The transport refuses
// every other host, redirects included, so no request can reach a crawled
// site and spend its budget behind the crawler's back.
var allowedHosts = map[string]bool{
	"api.gdeltproject.org": true,
	"news.google.com":      true,
}

// Allowed reports whether refwatch may contact host.
func Allowed(host string) bool { return allowedHosts[strings.ToLower(host)] }

type guard struct{ next http.RoundTripper }

func (g guard) RoundTrip(r *http.Request) (*http.Response, error) {
	if !Allowed(r.URL.Hostname()) {
		return nil, fmt.Errorf("refsrc: host %q is not a reference host", r.URL.Hostname())
	}
	return g.next.RoundTrip(r)
}

// NewClient is the HTTP client every reference uses.
func NewClient() *http.Client {
	return &http.Client{Timeout: 90 * time.Second, Transport: guard{http.DefaultTransport}}
}

// get fetches u and returns the body (at most 16 MB).
func get(ctx context.Context, c *http.Client, u string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
		return body, resp.StatusCode, ErrThrottled
	}
	if err == nil && resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("status %d", resp.StatusCode)
	}
	return body, resp.StatusCode, err
}
