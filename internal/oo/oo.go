// Package oo ships JSON records to OpenObserve (/api/<org>/<stream>/_json)
// in batches. It never blocks the caller: records go into a bounded buffer
// and are dropped (and counted) if OpenObserve is down or slow, so logging
// can never hold back the crawler.
package oo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Config comes from the environment: OO_URL (e.g. http://openobserve:5080),
// OO_ORG (default "default"), OO_USER, OO_TOKEN.
type Config struct {
	URL, Org, User, Token string
}

// FromEnv returns the config, and false when OO_URL is not set.
func FromEnv() (Config, bool) {
	c := Config{
		URL:   strings.TrimSuffix(os.Getenv("OO_URL"), "/"),
		Org:   os.Getenv("OO_ORG"),
		User:  os.Getenv("OO_USER"),
		Token: os.Getenv("OO_TOKEN"),
	}
	if c.Org == "" {
		c.Org = "default"
	}
	return c, c.URL != ""
}

// Shipper batches records per stream and posts them every second (or when
// a batch reaches maxBatch).
type Shipper struct {
	cfg     Config
	client  *http.Client
	in      chan item
	done    chan struct{}
	dropped atomic.Int64
	closed  sync.Once
}

type item struct {
	stream string
	rec    any
}

const (
	bufSize  = 20000
	maxBatch = 1000
	interval = time.Second
)

func New(cfg Config) *Shipper {
	s := &Shipper{
		cfg:    cfg,
		client: &http.Client{Timeout: 10 * time.Second},
		in:     make(chan item, bufSize),
		done:   make(chan struct{}),
	}
	go s.loop()
	return s
}

// Send queues one record for stream. It never blocks.
func (s *Shipper) Send(stream string, rec any) {
	select {
	case s.in <- item{stream, rec}:
	default:
		s.dropped.Add(1)
	}
}

// SendAt queues rec with _timestamp set to at, the time the event happened
// (a request's budget grant, a snapshot's time), instead of the time
// OpenObserve receives it: per-minute panels must count requests in the
// minute they were made, not the minute their batch arrived. rec must
// marshal to a JSON object.
func (s *Shipper) SendAt(stream string, at time.Time, rec any) {
	if at.IsZero() {
		s.Send(stream, rec) // no event time: OpenObserve's arrival time
		return
	}
	s.Send(stream, stamped{at: at.UnixMicro(), rec: rec})
}

type stamped struct {
	at  int64
	rec any
}

func (s stamped) MarshalJSON() ([]byte, error) {
	b, err := json.Marshal(s.rec)
	if err != nil || len(b) < 2 || b[0] != '{' {
		return b, err
	}
	out := fmt.Appendf(nil, `{"_timestamp":%d`, s.at)
	if len(b) > 2 {
		out = append(out, ',')
	}
	return append(out, b[1:]...), nil
}

// Close flushes what is queued (best effort, a few seconds at most).
func (s *Shipper) Close() {
	s.closed.Do(func() {
		close(s.in)
		select {
		case <-s.done:
		case <-time.After(5 * time.Second):
		}
	})
}

func (s *Shipper) loop() {
	defer close(s.done)
	batches := map[string][]any{}
	n := 0
	t := time.NewTicker(interval)
	defer t.Stop()
	var lastErr string
	// flush posts every batch. A batch that fails with a network error or a
	// 5xx (OpenObserve starting or restarting) is kept and retried on the
	// next tick; past bufSize records pending, the oldest are dropped.
	flush := func() {
		n = 0
		for stream, recs := range batches {
			err := s.post(stream, recs)
			if err == nil {
				delete(batches, stream)
				continue
			}
			retry := !errors.Is(err, errClient)
			if retry && len(recs) <= bufSize {
				n += len(recs)
			} else {
				drop := len(recs)
				if retry {
					drop = len(recs) - bufSize
					batches[stream] = recs[drop:]
					n += bufSize
				} else {
					delete(batches, stream)
				}
				s.dropped.Add(int64(drop))
				// Not through slog: that would loop back into this shipper.
				fmt.Fprintf(os.Stderr, "openobserve: dropped %d %s records: %v\n", drop, stream, err)
			}
			if e := err.Error(); retry && e != lastErr {
				fmt.Fprintf(os.Stderr, "openobserve: will retry: %v\n", err)
				lastErr = e
			}
		}
		if n == 0 {
			lastErr = ""
		}
	}
	for {
		select {
		case it, ok := <-s.in:
			if !ok {
				flush()
				return
			}
			batches[it.stream] = append(batches[it.stream], it.rec)
			if n++; n >= maxBatch && lastErr == "" {
				flush()
			}
		case <-t.C:
			if n > 0 {
				flush()
			}
		}
	}
}

var errClient = errors.New("rejected")

func (s *Shipper) post(stream string, recs []any) error {
	body, err := json.Marshal(recs)
	if err != nil {
		return err
	}
	url := fmt.Sprintf("%s/api/%s/%s/_json", s.cfg.URL, s.cfg.Org, stream)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(s.cfg.User, s.cfg.Token)
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		err := fmt.Errorf("%s: %s", resp.Status, bytes.TrimSpace(msg))
		if resp.StatusCode < 500 {
			err = fmt.Errorf("%w: %w", errClient, err) // bad auth or payload: retrying will not help
		}
		return err
	}
	return nil
}

// Handler is an slog.Handler that sends every record to stream as a flat
// JSON object (_timestamp, level, msg, and one field per attribute), and
// passes it on to next as well.
type Handler struct {
	s      *Shipper
	stream string
	next   slog.Handler
	attrs  []slog.Attr
	group  string
}

func NewHandler(s *Shipper, stream string, next slog.Handler) *Handler {
	return &Handler{s: s, stream: stream, next: next}
}

func (h *Handler) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	m := map[string]any{
		"_timestamp": r.Time.UnixMicro(),
		"level":      r.Level.String(),
		"msg":        r.Message,
	}
	for _, a := range h.attrs {
		put(m, h.group, a)
	}
	r.Attrs(func(a slog.Attr) bool {
		put(m, h.group, a)
		return true
	})
	h.s.Send(h.stream, m)
	return h.next.Handle(ctx, r)
}

func put(m map[string]any, group string, a slog.Attr) {
	key := a.Key
	if group != "" {
		key = group + "_" + key
	}
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindGroup:
		for _, g := range v.Group() {
			put(m, key, g)
		}
	case slog.KindAny:
		if err, ok := v.Any().(error); ok {
			m[key] = err.Error()
		} else {
			m[key] = fmt.Sprint(v.Any())
		}
	default:
		m[key] = v.Any()
	}
}

func (h *Handler) WithAttrs(as []slog.Attr) slog.Handler {
	c := *h
	c.attrs = append(append([]slog.Attr{}, h.attrs...), as...)
	c.next = h.next.WithAttrs(as)
	return &c
}

func (h *Handler) WithGroup(name string) slog.Handler {
	c := *h
	if c.group != "" {
		name = c.group + "_" + name
	}
	c.group = name
	c.next = h.next.WithGroup(name)
	return &c
}
