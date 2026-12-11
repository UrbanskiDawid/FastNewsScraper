package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"
)

// Shipper sends records to OpenObserve (OO_URL, OO_ORG, OO_USER, OO_TOKEN),
// batched per stream, once a second. It never holds back the crawler: while
// OpenObserve is down, up to keepMax records per stream wait for the next
// try, and older ones are dropped; the JSONL files keep every one. A nil
// Shipper ships nothing.
type Shipper struct {
	url, user, token string
	in               chan shipped
	done             chan struct{}
}

type shipped struct {
	stream string
	rec    json.RawMessage
}

func newShipper() *Shipper {
	u := strings.TrimSuffix(os.Getenv("OO_URL"), "/")
	if u == "" {
		return nil
	}
	s := &Shipper{url: u + "/api/" + envOr("OO_ORG", "default") + "/", user: os.Getenv("OO_USER"), token: os.Getenv("OO_TOKEN"),
		in: make(chan shipped, 20000), done: make(chan struct{})}
	go s.loop()
	return s
}

// Send queues rec (a struct) for stream, with _timestamp at: the time it
// happened, not the time it arrives.
func (s *Shipper) Send(stream string, at time.Time, rec any) {
	if s == nil {
		return
	}
	b, err := json.Marshal(rec)
	if err != nil || len(b) < 3 || b[0] != '{' {
		return
	}
	b = append(fmt.Appendf(nil, `{"_timestamp":%d,`, at.UnixMicro()), b[1:]...)
	select {
	case s.in <- shipped{stream, b}:
	default: // full: dropped
	}
}

func (s *Shipper) loop() {
	defer close(s.done)
	batch := map[string][]json.RawMessage{}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case it, ok := <-s.in:
			if !ok {
				s.post(batch)
				return
			}
			batch[it.stream] = append(batch[it.stream], it.rec)
		case <-tick.C:
			s.post(batch)
		}
	}
}

const keepMax = 5000 // records per stream kept while OpenObserve is down

// post sends each stream's batch and removes what was delivered.
func (s *Shipper) post(batch map[string][]json.RawMessage) {
	for stream, recs := range batch {
		err := s.send(stream, recs)
		switch n := len(recs) - keepMax; {
		case err == nil:
			delete(batch, stream)
		case n > 0:
			batch[stream] = recs[n:]
			slog.Warn("openobserve: records dropped", "stream", stream, "records", n, "err", err)
		}
	}
}

func (s *Shipper) send(stream string, recs []json.RawMessage) error {
	body, _ := json.Marshal(recs)
	req, err := http.NewRequest(http.MethodPost, s.url+stream+"/_json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.SetBasicAuth(s.user, s.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := ooClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

// Close sends what is queued, waiting a few seconds at most.
func (s *Shipper) Close() {
	if s == nil {
		return
	}
	close(s.in)
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
	}
}

var ooClient = &http.Client{Timeout: 10 * time.Second}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
