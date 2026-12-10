// Package fetch is how the crawler talks to the outside world. Everything
// goes through a Transport, so a worker does not know (or care) whether a
// page comes from the network or from the local disk cache.
package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Response is one fetched page.
type Response struct {
	URL       string      `json:"url"`       // the URL that was asked for
	FinalURL  string      `json:"final_url"` // after redirects; base for relative links
	Status    int         `json:"status"`
	Header    http.Header `json:"header"`
	FetchedAt time.Time   `json:"fetched_at"`
	Body      []byte      `json:"-"`
}

// Transport fetches one URL. Implementations: HTTP (network), Cache (disk
// only) and Recorder (network, saving every response to the cache).
type Transport interface {
	Get(ctx context.Context, url string) (*Response, error)
}

// ErrNotCached is returned by Cache.Get for a URL that was never saved.
var ErrNotCached = errors.New("not in cache")

// ErrNoBudget is returned for a request whose context carries no Budget:
// the HTTP transport never sends a request that is not counted.
var ErrNoBudget = errors.New("fetch: request has no budget (use WithBudget)")

// maxRedirects caps redirect chains; each hop costs a request.
const maxRedirects = 5

// RequestLog is one round trip on the wire: one line of requests.jsonl.
// A redirected fetch produces one line per hop.
type RequestLog struct {
	Time     time.Time `json:"time"` // when the budget granted the request
	RunID    string    `json:"run_id,omitempty"`
	Site     string    `json:"site"`
	Kind     string    `json:"kind,omitempty"` // home, section, feed, sitemap (source polls), discover (probing a candidate source), article
	Hop      int       `json:"hop"`            // 0 = the request asked for, 1+ = redirect hops
	Phase    string    `json:"phase"`          // setup or steady
	RPMLimit int       `json:"rpm_limit"`      // the site's steady-state limit at the time
	URL      string    `json:"url"`
	Status   int       `json:"status,omitempty"`
	Bytes    int       `json:"bytes,omitempty"`
	MS       int64     `json:"ms"`
	Error    string    `json:"error,omitempty"`
}

// HTTP is the real network transport. It follows redirects itself, one
// hop at a time, and every hop first waits on the Budget in the request's
// context: a redirect costs a request like any other.
type HTTP struct {
	Client    *http.Client
	UserAgent string
	MaxBody   int64            // bytes; longer bodies are cut
	Log       func(RequestLog) // optional; called once per round trip
	RunID     string           // copied into every RequestLog
}

// NewHTTP returns an HTTP transport with sane defaults.
func NewHTTP() *HTTP {
	return &HTTP{
		Client: &http.Client{
			Timeout: 20 * time.Second, // per hop: budget waits are outside it
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		UserAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:161.0) Gecko/20100101 Firefox/161.0",
		MaxBody:   8 << 20,
	}
}

func (h *HTTP) Get(ctx context.Context, rawURL string) (*Response, error) {
	b := budgetFrom(ctx)
	if b == nil {
		return nil, ErrNoBudget
	}
	cur := rawURL
	for hop := 0; ; hop++ {
		start, err := b.Wait(ctx) // log the grant time: spacing is measured from it
		if err != nil {
			return nil, err
		}
		resp, body, err := h.roundTrip(ctx, cur)
		h.log(ctx, b, hop, cur, resp, len(body), start, err)
		if err != nil {
			return nil, err
		}
		if loc := resp.Header.Get("Location"); isRedirect(resp.StatusCode) && loc != "" {
			if hop+1 >= maxRedirects {
				return nil, fmt.Errorf("%s: stopped after %d redirects", rawURL, hop+1)
			}
			next, err := resp.Request.URL.Parse(loc)
			if err != nil {
				return nil, fmt.Errorf("bad redirect %q: %w", loc, err)
			}
			cur = next.String()
			continue
		}
		return &Response{
			URL:       rawURL,
			FinalURL:  cur,
			Status:    resp.StatusCode,
			Header:    resp.Header,
			FetchedAt: time.Now(),
			Body:      body,
		}, nil
	}
}

func isRedirect(code int) bool {
	switch code {
	case 301, 302, 303, 307, 308:
		return true
	}
	return false
}

// roundTrip sends exactly one request (no redirects) and reads the body.
func (h *HTTP) roundTrip(ctx context.Context, url string) (*http.Response, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", h.UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/rss+xml,application/atom+xml,application/xml;q=0.9,*/*;q=0.8")
	if v, ok := ctx.Value(validatorsKey{}).(Validators); ok {
		if v.ETag != "" {
			req.Header.Set("If-None-Match", v.ETag)
		}
		if v.LastModified != "" {
			req.Header.Set("If-Modified-Since", v.LastModified)
		}
	}
	resp, err := h.Client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, h.MaxBody))
	if err != nil {
		return resp, nil, fmt.Errorf("read body: %w", err)
	}
	return resp, body, nil
}

func (h *HTTP) log(ctx context.Context, b *Budget, hop int, url string, resp *http.Response, n int, start time.Time, err error) {
	if h.Log == nil {
		return
	}
	l := RequestLog{
		Time: start, RunID: h.RunID, Site: b.Site, Kind: kindFrom(ctx), Hop: hop,
		Phase: b.Phase(start), RPMLimit: b.RPM(),
		URL: url, Bytes: n, MS: time.Since(start).Milliseconds(),
	}
	if resp != nil {
		l.Status = resp.StatusCode
	}
	if err != nil {
		l.Error = err.Error()
	}
	h.Log(l)
}

// Validators make a request conditional: a source that has not changed
// answers 304 with no body. It still costs a request, but a small one.
type Validators struct {
	ETag, LastModified string
}

type validatorsKey struct{}

// WithValidators sends If-None-Match / If-Modified-Since with the request.
func WithValidators(ctx context.Context, v Validators) context.Context {
	if v == (Validators{}) {
		return ctx
	}
	return context.WithValue(ctx, validatorsKey{}, v)
}
