package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// The bus: NATS JetStream between the crawler's roles, so each runs at its
// own pace. The scheduler never waits for a fetch, a fetcher never waits
// for a parse.
//
//	TASKS    task.<site>     granted requests      → fetchers   (work queue, in memory)
//	RESULTS  result.<site>   raw responses         → parsers    (kept 24 h: a recording to replay)
//	PARSED   parsed.<site>   what a response held  → scheduler  (work queue)
//	ARTICLES article.<site>  parsed articles       → sink       (kept 7 d)
//
// Every message carries its trace context and its send time in headers, so
// a trace runs across roles, and the time a message waited is the stage
// bus.<queue>.
const (
	streamTasks    = "TASKS"
	streamResults  = "RESULTS"
	streamParsed   = "PARSED"
	streamArticles = "ARTICLES"

	sentHeader = "Crawler-Sent"
)

type bus struct {
	nc  *nats.Conn
	js  jetstream.JetStream
	srv *server.Server // the embedded server; nil on an external one
}

// openBus connects to the NATS server at url, or starts one embedded in
// this process (store in dir) when url is "".
func openBus(ctx context.Context, url, dir string) (*bus, error) {
	b := &bus{}
	var opts []nats.Option
	if url == "" {
		srv, err := server.NewServer(&server.Options{JetStream: true, StoreDir: dir, DontListen: true, MaxPayload: 16 << 20, NoSigs: true})
		if err != nil {
			return nil, err
		}
		go srv.Start()
		if !srv.ReadyForConnections(30 * time.Second) {
			return nil, fmt.Errorf("embedded NATS server not ready")
		}
		b.srv, url = srv, srv.ClientURL()
		opts = append(opts, nats.InProcessServer(srv))
	}
	nc, err := nats.Connect(url, opts...)
	if err != nil {
		return nil, err
	}
	b.nc = nc
	if b.js, err = jetstream.New(nc); err != nil {
		return nil, err
	}
	for _, c := range []jetstream.StreamConfig{
		{Name: streamTasks, Subjects: []string{"task.>"}, Retention: jetstream.WorkQueuePolicy, Storage: jetstream.MemoryStorage},
		{Name: streamResults, Subjects: []string{"result.>"}, Storage: jetstream.FileStorage, MaxAge: 24 * time.Hour,
			MaxBytes: 4 << 30, Compression: jetstream.S2Compression}, // sitemaps are big: about 1 GB a minute in setup
		{Name: streamParsed, Subjects: []string{"parsed.>"}, Retention: jetstream.WorkQueuePolicy, Storage: jetstream.FileStorage},
		{Name: streamArticles, Subjects: []string{"article.>"}, Storage: jetstream.FileStorage, MaxAge: 7 * 24 * time.Hour},
	} {
		if _, err := b.js.CreateOrUpdateStream(ctx, c); err != nil {
			return nil, fmt.Errorf("stream %s: %w", c.Name, err)
		}
	}
	return b, nil
}

func (b *bus) Close() {
	b.nc.Drain()
	if b.srv != nil {
		b.srv.Shutdown()
		b.srv.WaitForShutdown()
	}
}

// publish sends v as JSON to subject prefix.site, with ctx's trace context.
func (b *bus) publish(ctx context.Context, prefix, site string, v any) error {
	m := nats.NewMsg(prefix + "." + site)
	var err error
	if m.Data, err = json.Marshal(v); err != nil {
		return err
	}
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(m.Header))
	m.Header.Set(sentHeader, time.Now().Format(time.RFC3339Nano))
	_, err = b.js.PublishMsg(ctx, m)
	return err
}

// nakDelay is how long a message whose handler failed waits to come again.
var nakDelay = 5 * time.Second

// consume hands every message of stream to handle, n at once at most, until
// ctx ends. A message is acked once handle succeeds; when it fails, it
// comes again after nakDelay. The time each message waited is the stage
// bus.<queue>; the stream's depth and the n slots are a queue and a
// resource.
func consume[T any](ctx context.Context, b *bus, stream, name string, n int, handle func(context.Context, string, T) error) error {
	c, err := b.js.CreateOrUpdateConsumer(ctx, stream, jetstream.ConsumerConfig{
		Durable: name, AckPolicy: jetstream.AckExplicitPolicy, MaxAckPending: n, AckWait: 2 * time.Minute})
	if err != nil {
		return fmt.Errorf("consumer %s: %w", name, err)
	}
	queue, sem := "bus."+strings.ToLower(stream), make(chan struct{}, n)
	trackQueue(queue, "", func(ctx context.Context) (int64, int64, time.Time) {
		i, err := c.Info(ctx)
		if err != nil {
			return 0, 0, time.Time{}
		}
		return int64(i.NumPending), int64(i.NumAckPending), time.Time{}
	})
	trackResource(name+".slots", "", func() (int64, int64) { return int64(len(sem)), int64(n) })

	cc, err := c.Consume(func(m jetstream.Msg) {
		sem <- struct{}{} // all n slots busy: stop taking messages until one frees
		go func() {
			defer func() { <-sem }()
			mctx := otel.GetTextMapPropagator().Extract(ctx, propagation.HeaderCarrier(m.Headers()))
			site := m.Subject()[strings.IndexByte(m.Subject(), '.')+1:]
			sent, _ := time.Parse(time.RFC3339Nano, m.Headers().Get(sentHeader))
			recordStage(mctx, queue, sent, time.Now(), okOutcome, attrSite(site))
			var v T
			if err := json.Unmarshal(m.Data(), &v); err != nil {
				slog.ErrorContext(mctx, "bus: undecodable message, dropped", "stream", stream, "subject", m.Subject(), "err", err)
				m.Term()
				return
			}
			if err := handle(mctx, site, v); err != nil {
				m.NakWithDelay(nakDelay)
				return
			}
			m.Ack()
		}()
	})
	if err != nil {
		return err
	}
	<-ctx.Done()
	cc.Stop()
	for range n { // wait for the handlers still running
		sem <- struct{}{}
	}
	return nil
}
