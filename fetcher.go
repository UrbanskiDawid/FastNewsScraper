package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
)

// Task is one request the scheduler granted from a site's budget: exactly
// one round trip. A redirect is not followed here: its next hop is a new
// task, granted from the budget like any other request.
type Task struct {
	Site    string    `json:"site"`
	Kind    string    `json:"kind"`         // robots, home, feed, sitemap, probe or article
	URL     string    `json:"url"`          // this hop
	Of      string    `json:"of,omitempty"` // the source or candidate it serves; redirect hops keep it
	Hop     int       `json:"hop,omitempty"`
	Reason  string    `json:"reason,omitempty"` // why the scheduler chose it
	Granted time.Time `json:"granted"`
	Article *Found    `json:"article,omitempty"`
}

// Found is an article a source listed first: what is known of it before
// its fetch. It rides along with the fetch task to the parser.
type Found struct {
	Source      string    `json:"source"`
	SourceKind  string    `json:"source_kind"`
	SourceTitle string    `json:"source_title,omitempty"`
	FeedPub     time.Time `json:"feed_pub,omitzero"` // what the feed or sitemap said
	FeedMod     time.Time `json:"feed_mod,omitzero"`
	PrevOK      time.Time `json:"prev_ok,omitzero"` // the source's previous good read, which did not list it
	Discovered  time.Time `json:"discovered"`
	RunStart    time.Time `json:"run_start"`      // the "new article" cut-off
	Poll        string    `json:"poll,omitempty"` // the discovering poll's traceparent: the article's trace links to it
	Retried     bool      `json:"retried,omitempty"`
}

// Result is one round trip as it came back: the RESULTS stream keeps it
// whole, so a parse can be replayed.
type Result struct {
	Task
	Status    int         `json:"status,omitempty"`
	Header    http.Header `json:"header,omitempty"`
	Body      []byte      `json:"-"` // the message's payload
	Truncated bool        `json:"truncated,omitempty"`
	Error     string      `json:"error,omitempty"`
	Sent      time.Time   `json:"sent,omitzero"`
	Fetched   time.Time   `json:"fetched,omitzero"`
}

const (
	// maxGrantAge: a grant not on the wire this soon is void. Sends are
	// then never more than this behind their grants, so the budget's
	// spacing holds on the wire too (budgetGap adds this margin).
	maxGrantAge  = 250 * time.Millisecond
	errExpired   = "grant expired"
	fetchTimeout = 30 * time.Second // a whole round trip at most
	bodyLimit    = 8 << 20
	agent        = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:161.0) Gecko/20100101 Firefox/161.0"
)

// runFetchers fetches tasks, n at once at most, and publishes each result.
func runFetchers(ctx context.Context, b *bus, n int, client *http.Client) error {
	if max := b.nc.MaxPayload(); max < bodyLimit+1<<20 {
		return fmt.Errorf("the NATS server takes messages up to %d bytes; a result needs %d: set max_payload: 16MB", max, bodyLimit+1<<20)
	}
	return consume(ctx, b, streamTasks, "fetch", n, func(ctx context.Context, site string, t Task) error {
		err := b.publish(ctx, "result", site, fetch(ctx, client, t))
		if err != nil { // the task comes again, by then expired: the scheduler puts it back
			slog.ErrorContext(ctx, "publish result", "site", site, "url", t.URL, "err", err)
		}
		return err
	})
}

func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout:       fetchTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: 10 * time.Second,
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       90 * time.Second,
			ForceAttemptHTTP2:     true,
		},
	}
}

// fetch makes the task's one round trip. Its parts (DNS, connect, TLS,
// time to first byte, body) are stages of their own, and one wide "request"
// event holds everything about it.
func fetch(ctx context.Context, c *http.Client, t Task) Result {
	r := Result{Task: t}
	labels := []attribute.KeyValue{attrSite(t.Site), attrKind(t.Kind)}
	if time.Since(t.Granted) > maxGrantAge {
		r.Error = errExpired
		recordStage(ctx, stFetch, t.Granted, time.Now(), skipped, labels...)
		slog.WarnContext(ctx, "request", "site", t.Site, "kind", t.Kind, "url", t.URL, "error", r.Error, "late_ms", time.Since(t.Granted).Milliseconds())
		return r
	}
	ctx, st := startStage(ctx, stFetch, labels...)
	st.span.SetAttributes(attribute.String("url.full", t.URL), attribute.Int("hop", t.Hop))
	var tm timings
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, tm.trace()), http.MethodGet, t.URL, nil)
	if err == nil {
		req.Header.Set("User-Agent", agent)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/rss+xml,application/atom+xml,application/xml;q=0.9,*/*;q=0.8")
		r.Sent = time.Now()
		var resp *http.Response
		if resp, err = c.Do(req); err == nil {
			r.Status, r.Header = resp.StatusCode, resp.Header
			r.Body, err = io.ReadAll(io.LimitReader(resp.Body, bodyLimit+1))
			resp.Body.Close()
			if r.Truncated = len(r.Body) > bodyLimit; r.Truncated {
				r.Body = r.Body[:bodyLimit]
			}
		}
	}
	r.Fetched = time.Now()
	outcome := okOutcome
	if err != nil {
		r.Error, outcome = err.Error(), errOutcome
	} else if r.Status >= 400 {
		outcome = errOutcome
	}
	tm.report(ctx, r.Fetched, labels)
	st.end(outcome, attribute.String("status_class", statusClass(r.Status)))
	slog.InfoContext(ctx, "request", "site", t.Site, "kind", t.Kind, "reason", t.Reason, "url", t.URL, "hop", t.Hop,
		"granted", t.Granted, "sent", r.Sent, "status", r.Status, "bytes", len(r.Body), "truncated", r.Truncated,
		"ms", r.Fetched.Sub(r.Sent).Milliseconds(), "reused", tm.reused, "error", r.Error)
	return r
}

func (r Result) payload() []byte      { return r.Body }
func (r *Result) setPayload(b []byte) { r.Body = b }

func statusClass(s int) string {
	if s == 0 {
		return "none"
	}
	return strconv.Itoa(s/100) + "xx"
}

// timings are the moments httptrace reports during one round trip.
type timings struct {
	mu                                 sync.Mutex
	dnsStart, dnsDone, connStart, conn time.Time
	tlsStart, tlsDone, wrote, first    time.Time
	reused                             bool
}

func (tm *timings) trace() *httptrace.ClientTrace {
	at := func(p *time.Time) { tm.mu.Lock(); *p = time.Now(); tm.mu.Unlock() }
	first := func(p *time.Time) { // happy eyeballs may dial twice: keep the first start
		tm.mu.Lock()
		if p.IsZero() {
			*p = time.Now()
		}
		tm.mu.Unlock()
	}
	return &httptrace.ClientTrace{
		DNSStart:             func(httptrace.DNSStartInfo) { at(&tm.dnsStart) },
		DNSDone:              func(httptrace.DNSDoneInfo) { at(&tm.dnsDone) },
		ConnectStart:         func(string, string) { first(&tm.connStart) },
		ConnectDone:          func(string, string, error) { at(&tm.conn) },
		TLSHandshakeStart:    func() { at(&tm.tlsStart) },
		TLSHandshakeDone:     func(tls.ConnectionState, error) { at(&tm.tlsDone) },
		GotConn:              func(i httptrace.GotConnInfo) { tm.mu.Lock(); tm.reused = i.Reused; tm.mu.Unlock() },
		WroteRequest:         func(httptrace.WroteRequestInfo) { at(&tm.wrote) },
		GotFirstResponseByte: func() { at(&tm.first) },
	}
}

// report records the parts of the round trip that happened as stages. A
// reused connection has no DNS, connect or TLS part.
func (tm *timings) report(ctx context.Context, done time.Time, labels []attribute.KeyValue) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	part := func(name string, from, to time.Time) {
		if !from.IsZero() && !to.IsZero() {
			recordStage(ctx, name, from, to, okOutcome, labels...)
		}
	}
	part(stDNS, tm.dnsStart, tm.dnsDone)
	part(stConnect, tm.connStart, tm.conn)
	part(stTLS, tm.tlsStart, tm.tlsDone)
	part(stTTFB, tm.wrote, tm.first)
	part(stBody, tm.first, done)
}
