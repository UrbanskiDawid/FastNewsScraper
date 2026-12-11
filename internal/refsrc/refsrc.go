// Package refsrc compares the crawler with Google News, per site, on two
// values: how many of the articles Google News lists we reported too
// (found %), and how much earlier we reported them (lead). It is
// evaluation only: it talks only to news.google.com (never to a crawled
// site, whose budget every request would count against) and only reads the
// crawler's articles.jsonl.
package refsrc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Item is one article as Google News lists it.
type Item struct {
	Site        string    `json:"site"` // sites.yaml domain
	URL         string    `json:"url"`  // Google redirect link
	Title       string    `json:"title"`
	SeenAt      time.Time `json:"seen_at"`               // the first poll that listed it
	PublishedAt time.Time `json:"published_at,omitzero"` // its pubDate
	// Baseline: listed on the first poll of the site after a start (or a
	// gap), so when Google News got it is unknown: it counts for found %,
	// not for the lead.
	Baseline bool `json:"baseline,omitempty"`
}

// ErrThrottled means Google News asked us to slow down: back off.
var ErrThrottled = errors.New("throttled by reference")

// userAgent is generic on purpose: it says what the client is, not who runs it.
const userAgent = "news-reference-eval/1.0 (+evaluation of a news crawler; low rate)"

// Allowed reports whether refwatch may contact host. The transport refuses
// every other host, redirects included, so no request can reach a crawled
// site and spend its budget behind the crawler's back.
func Allowed(host string) bool { return strings.EqualFold(host, "news.google.com") }

type guard struct{ next http.RoundTripper }

func (g guard) RoundTrip(r *http.Request) (*http.Response, error) {
	if !Allowed(r.URL.Hostname()) {
		return nil, fmt.Errorf("refsrc: host %q is not a reference host", r.URL.Hostname())
	}
	return g.next.RoundTrip(r)
}

// NewClient is the HTTP client refwatch uses.
func NewClient() *http.Client {
	return &http.Client{Timeout: time.Minute, Transport: guard{http.DefaultTransport}}
}

// get fetches u and returns the body (at most 16 MB).
func get(ctx context.Context, c *http.Client, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	switch {
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable:
		return nil, ErrThrottled
	case err == nil && resp.StatusCode != http.StatusOK:
		err = fmt.Errorf("status %d", resp.StatusCode)
	}
	return body, err
}
