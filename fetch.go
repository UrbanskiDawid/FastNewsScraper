package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Response is one fetched page, after any redirects.
type Response struct {
	URL, FinalURL string
	Status        int
	Header        http.Header
	Body          []byte
	Hops          int     // redirect hops followed
	WaitMS        float64 // waiting for the site's budget, every hop
	WireMS        float64 // on the wire, every hop
	FetchedAt     time.Time
}

// RequestLog is one round trip on the wire: a line of requests.jsonl and a
// row of the crawler_requests stream. A redirected fetch logs one per hop.
type RequestLog struct {
	Time   time.Time `json:"time"` // the budget's grant
	Site   string    `json:"site"`
	Kind   string    `json:"kind"` // home, feed, sitemap, discover, article
	Hop    int       `json:"hop"`  // 0: the URL asked for; 1+: redirect hops
	Phase  string    `json:"phase"`
	RPM    int       `json:"rpm"`
	URL    string    `json:"url"`
	Status int       `json:"status,omitempty"`
	Bytes  int       `json:"bytes,omitempty"`
	MS     int64     `json:"ms"`
	Error  string    `json:"error,omitempty"`
}

// Fetcher is the crawler's only way to a crawled site.
type Fetcher struct {
	client *http.Client
	log    func(RequestLog)
}

const (
	maxHops   = 5
	maxBody   = 8 << 20
	userAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:161.0) Gecko/20100101 Firefox/161.0"
)

func newFetcher(log func(RequestLog)) *Fetcher {
	return &Fetcher{log: log, client: &http.Client{
		Timeout:       20 * time.Second, // per hop; budget waits are outside it
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Get fetches u, following redirects one hop at a time. Every hop first
// waits on the site's budget b, so a redirect costs a request like any
// other. A 429 or 503 puts the whole site in a cool-off.
func (f *Fetcher) Get(ctx context.Context, b *Budget, kind, u string) (*Response, error) {
	r := &Response{URL: u, FinalURL: u}
	for ; ; r.Hops++ {
		asked := time.Now()
		granted, err := b.Wait(ctx)
		if err != nil {
			return nil, err
		}
		r.WaitMS += ms(granted.Sub(asked))
		resp, body, err := f.roundTrip(ctx, r.FinalURL)
		r.WireMS += ms(time.Since(granted))
		f.logHop(b, kind, r.Hops, r.FinalURL, granted, resp, len(body), err)
		if err != nil {
			return nil, err
		}
		if loc := resp.Header.Get("Location"); isRedirect(resp.StatusCode) && loc != "" {
			if r.Hops+1 >= maxHops {
				return nil, fmt.Errorf("%s: more than %d redirects", u, maxHops)
			}
			next, err := resp.Request.URL.Parse(loc)
			if err != nil {
				return nil, fmt.Errorf("bad redirect %q: %w", loc, err)
			}
			r.FinalURL = next.String()
			continue
		}
		switch resp.StatusCode {
		case 429, 503:
			d := b.pushBack(retryAfter(resp.Header.Get("Retry-After")))
			slog.Warn("site pushed back, cooling off", "site", b.Site, "status", resp.StatusCode, "url", r.FinalURL, "for", d.String())
		case 200:
			b.answered()
		}
		r.Status, r.Header, r.Body, r.FetchedAt = resp.StatusCode, resp.Header, body, time.Now()
		return r, nil
	}
}

func isRedirect(code int) bool {
	return code == 301 || code == 302 || code == 303 || code == 307 || code == 308
}

// roundTrip sends exactly one request and reads the body.
func (f *Fetcher) roundTrip(ctx context.Context, u string) (*http.Response, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/rss+xml,application/atom+xml,application/xml;q=0.9,*/*;q=0.8")
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return resp, nil, fmt.Errorf("read body: %w", err)
	}
	return resp, body, nil
}

func (f *Fetcher) logHop(b *Budget, kind string, hop int, u string, granted time.Time, resp *http.Response, n int, err error) {
	l := RequestLog{Time: granted, Site: b.Site, Kind: kind, Hop: hop, Phase: b.Phase(granted), RPM: b.rpm,
		URL: u, Bytes: n, MS: time.Since(granted).Milliseconds()}
	if resp != nil {
		l.Status = resp.StatusCode
	}
	if err != nil {
		l.Error = err.Error()
	}
	f.log(l)
}

// retryAfter reads a Retry-After value (seconds or an HTTP date); 0 if none.
func retryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if s, err := strconv.Atoi(v); err == nil && s > 0 {
		return time.Duration(s) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(time.Until(t), 0)
	}
	return 0
}

// ms is d in milliseconds, with sub-millisecond precision.
func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
