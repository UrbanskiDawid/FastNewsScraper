package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// The live view: a page (live.html) that shows articles as the parsers find
// them, fed by a server-sent event stream. Each page reads the ARTICLES
// stream with its own ordered consumer, starting an hour back, so it opens
// with recent history, and a slow page never holds up the sink.

//go:embed live.html
var livePage []byte

const maxViewers = 16

var viewers atomic.Int64

func init() {
	trackResource("live.viewers", "", func() (int64, int64) { return viewers.Load(), maxViewers })
}

// serveLive serves the live view at addr until ctx ends.
func serveLive(ctx context.Context, b *bus, addr string) error {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(livePage)
	})
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) { liveEvents(w, r, b) })
	srv := &http.Server{Addr: addr, Handler: mux}
	go func() { <-ctx.Done(); srv.Close() }()
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}

// liveEvents streams articles to one page: each one's site, title, URL and
// times as an SSE event, and a comment every 15 s to keep proxies open.
func liveEvents(w http.ResponseWriter, r *http.Request, b *bus) {
	if viewers.Add(1) > maxViewers {
		viewers.Add(-1)
		http.Error(w, "too many viewers", http.StatusServiceUnavailable)
		return
	}
	defer viewers.Add(-1)
	ctx, from := r.Context(), time.Now().Add(-time.Hour)
	c, err := b.js.OrderedConsumer(ctx, streamArticles, jetstream.OrderedConsumerConfig{
		DeliverPolicy: jetstream.DeliverByStartTimePolicy, OptStartTime: &from})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	articles := make(chan []byte, 256)
	cc, err := c.Consume(func(m jetstream.Msg) {
		select {
		case articles <- m.Data():
		case <-ctx.Done():
		}
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer cc.Stop()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	rc, ping := http.NewResponseController(w), time.NewTicker(15*time.Second)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
		case data := <-articles:
			var a Record
			if json.Unmarshal(data, &a) != nil {
				continue
			}
			a.Text, a.Description = "", "" // the page shows titles only
			data, _ = json.Marshal(a)
			fmt.Fprintf(w, "data: %s\n\n", data)
		}
		if rc.Flush() != nil {
			return
		}
	}
}
