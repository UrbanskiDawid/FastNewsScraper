package main

import (
	"context"
	"crypto/tls"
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
// one round trip. A redirect is not followed here: the scheduler queues
// its next hop as a new task.
type Task struct {
	Site    string    `json:"site"`
	Kind    string    `json:"kind"` // robots, home, feed, sitemap or article
	URL     string    `json:"url"`
	Hop     int       `json:"hop,omitempty"`
	For     string    `json:"for,omitempty"` // a moved robots.txt: the host its rules are for
	Granted time.Time `json:"granted"`
	Article *Found    `json:"article,omitempty"`
}

// Found is what is known of an article before its fetch: where and when a
// source listed it.
type Found struct {
	Source     string    `json:"source"`
	SourceKind string    `json:"source_kind"`
	Published  time.Time `json:"published,omitzero"` // what the feed or sitemap said
	Discovered time.Time `json:"discovered"`
}

// Result is one round trip as it came back. The RESULTS stream keeps it
// whole, so a parse can be replayed.
type Result struct {
	Task
	Status  int         `json:"status,omitempty"`
	Header  http.Header `json:"header,omitempty"`
	Body    []byte      `json:"body,omitempty"`
	Error   string      `json:"error,omitempty"`
	Fetched time.Time   `json:"fetched"`
}

const (
	bodyLimit    = 8 << 20
	fetchTimeout = 30 * time.Second
	agentName    = "newscrawler" // who we are, to sites and in their robots.txt
	agent        = agentName + "/1.0"
)

// runFetchers fetches tasks, n at once at most, and publishes each result.
func runFetchers(ctx context.Context, b *bus, n int, client *http.Client) error {
	return consume(ctx, b, streamTasks, "fetch", n, func(ctx context.Context, site string, t Task) error {
		return b.publish(ctx, "result", site, fetch(ctx, client, t))
	})
}

func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout:       fetchTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: 10 * time.Second,
			ForceAttemptHTTP2:     true,
		},
	}
}

// fetch makes the task's one round trip. Its parts (DNS, connect, TLS,
// time to first byte, body) are stages of their own, and one wide "request"
// event holds everything about it.
func fetch(ctx context.Context, c *http.Client, t Task) Result {
	labels := []attribute.KeyValue{attrSite(t.Site), attrKind(t.Kind)}
	ctx, st := startStage(ctx, stFetch, labels...)
	st.span.SetAttributes(attribute.String("url.full", t.URL))
	r, tm, sent := Result{Task: t}, &timings{}, time.Now()
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, tm.trace()), http.MethodGet, t.URL, nil)
	if err == nil {
		req.Header.Set("User-Agent", agent)
		var resp *http.Response
		if resp, err = c.Do(req); err == nil {
			r.Status, r.Header = resp.StatusCode, resp.Header
			r.Body, err = io.ReadAll(io.LimitReader(resp.Body, bodyLimit))
			resp.Body.Close()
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
	slog.InfoContext(ctx, "request", "site", t.Site, "kind", t.Kind, "url", t.URL, "hop", t.Hop, "granted", t.Granted,
		"status", r.Status, "bytes", len(r.Body), "ms", r.Fetched.Sub(sent).Milliseconds(), "error", r.Error)
	return r
}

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
}

func (tm *timings) trace() *httptrace.ClientTrace {
	at := func(p *time.Time) { tm.mu.Lock(); *p = time.Now(); tm.mu.Unlock() }
	return &httptrace.ClientTrace{
		DNSStart:             func(httptrace.DNSStartInfo) { at(&tm.dnsStart) },
		DNSDone:              func(httptrace.DNSDoneInfo) { at(&tm.dnsDone) },
		ConnectStart:         func(string, string) { at(&tm.connStart) },
		ConnectDone:          func(string, string, error) { at(&tm.conn) },
		TLSHandshakeStart:    func() { at(&tm.tlsStart) },
		TLSHandshakeDone:     func(tls.ConnectionState, error) { at(&tm.tlsDone) },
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
