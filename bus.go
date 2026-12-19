package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// The bus: NATS JetStream between the crawler's roles, so each runs at its
// own pace and on as many machines as it needs. The scheduler never waits
// for a fetch, a fetcher never waits for a parse.
//
//	TASKS    task.<site>     granted requests        → fetchers   (work queue, memory: a stale grant is void anyway)
//	RESULTS  result.<site>   raw responses           → parsers    (kept 24 h: the recording a replay will read)
//	PARSED   parsed.<site>   what a response held    → scheduler  (work queue)
//	ARTICLES article.<site>  parsed article records  → sink       (kept 7 d)
//
// Every message carries its trace context and its send time in headers, so
// a trace runs across roles and processes, and the time a message waited is
// the stage bus.<queue>.
const (
	streamTasks    = "TASKS"
	streamResults  = "RESULTS"
	streamParsed   = "PARSED"
	streamArticles = "ARTICLES"
)

// resultsMaxBytes caps the RESULTS recording; JetStream reserves it on disk
// up front, so tests lower it.
var resultsMaxBytes int64 = 20 << 30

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
		{Name: streamResults, Subjects: []string{"result.>"}, Storage: jetstream.FileStorage, MaxAge: 24 * time.Hour, MaxBytes: resultsMaxBytes,
			Compression: jetstream.S2Compression}, // the bodies: HTML compresses several times over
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

// runStart returns the run's start, kept in the bus's "run" bucket so every
// role sees the same one, or starts a run at now. The start is the "new
// article" cut-off: a restart must not move it.
func (b *bus) runStart(ctx context.Context, now time.Time) (start time.Time, resumed bool, err error) {
	kv, err := b.js.CreateOrUpdateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: "run", Storage: jetstream.FileStorage})
	if err != nil {
		return time.Time{}, false, err
	}
	if _, err = kv.Create(ctx, "start", []byte(now.UTC().Format(time.RFC3339Nano))); err == nil {
		return now, false, nil
	} else if !errors.Is(err, jetstream.ErrKeyExists) {
		return time.Time{}, false, err
	}
	e, err := kv.Get(ctx, "start")
	if err != nil {
		return time.Time{}, false, err
	}
	start, err = time.Parse(time.RFC3339Nano, string(e.Value()))
	return start, true, err
}

var leaseTTL = 30 * time.Second

// lease runs run while this process holds key in the bus's "lease" bucket.
// While another process holds it, lease waits; run then learns it took the
// lease over (waited). The lease is renewed every
// leaseTTL/3; when a renewal fails another process may take it over, so
// run's context ends and lease returns the cause.
func (b *bus) lease(ctx context.Context, key string, run func(ctx context.Context, waited bool) error) error {
	kv, err := b.js.CreateOrUpdateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: "lease", TTL: leaseTTL, Storage: jetstream.FileStorage})
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	id := []byte(fmt.Sprintf("%s/%d/%d", host, os.Getpid(), time.Now().UnixNano()))
	rev, err := kv.Create(ctx, key, id)
	waited := err != nil
	for errors.Is(err, jetstream.ErrKeyExists) {
		slog.Warn("lease held by another process, waiting", "lease", key)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(leaseTTL / 3):
		}
		rev, err = kv.Create(ctx, key, id)
	}
	if err != nil {
		return err
	}
	lctx, lost := context.WithCancelCause(ctx)
	held := make(chan uint64) // the last revision we hold; 0: lost
	go func() {
		for {
			select {
			case <-lctx.Done():
				held <- rev
				return
			case <-time.After(leaseTTL / 3):
			}
			r, err := kv.Update(lctx, key, id, rev)
			if err == nil {
				rev = r
			} else if lctx.Err() == nil {
				rev = 0
				lost(fmt.Errorf("lease %s lost: %w", key, err))
			}
		}
	}()
	err = run(lctx, waited)
	lost(nil)
	if r := <-held; r != 0 {
		kv.Delete(context.WithoutCancel(ctx), key, jetstream.LastRevision(r)) // let the next holder in now
	}
	if cause := context.Cause(lctx); err == nil && ctx.Err() == nil && cause != context.Canceled {
		err = cause
	}
	return err
}

// dropStale removes stream's consumers named prefix… left by schedulers
// with another shard count: on a work queue their filters would overlap
// this one's.
func (b *bus) dropStale(ctx context.Context, stream, prefix string, sh shard) error {
	s, err := b.js.Stream(ctx, stream)
	if err != nil {
		return err
	}
	mine, sameN := prefix+sh.String(), fmt.Sprintf("-of-%d", sh.n)
	for name := range s.ConsumerNames(ctx).Name() {
		// the other shards of the same count stay; an unsharded run has no others
		other := strings.HasPrefix(name, prefix) && name != mine
		if other && (sh.n == 1 || !strings.HasSuffix(name, sameN)) {
			slog.Warn("removing the consumer of another shard count", "stream", stream, "consumer", name)
			if err := s.DeleteConsumer(ctx, name); err != nil {
				return err
			}
		}
	}
	return nil
}

const (
	sentHeader = "Crawler-Sent"
	metaHeader = "Crawler-Meta"
)

// A message with raw bytes beside its fields (a Result's body) sends them
// as the payload, and its fields as JSON in metaHeader: no base64, and the
// payload limit holds the bytes themselves.
type (
	payloadOut interface{ payload() []byte }
	payloadIn  interface{ setPayload([]byte) }
)

// publish sends v as JSON to subject prefix.site, with ctx's trace context.
func (b *bus) publish(ctx context.Context, prefix, site string, v any) error {
	m := nats.NewMsg(prefix + "." + site)
	j, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if p, ok := v.(payloadOut); ok {
		m.Header.Set(metaHeader, string(j))
		m.Data = p.payload()
	} else {
		m.Data = j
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
// comes again after nakDelay. The durable consumer name keeps its place
// across restarts. The
// time each message waited is reported as stage bus.<queue>, its depth and
// the n slots as a queue and a resource.
func consume[T any](ctx context.Context, b *bus, stream, name string, n int, handle func(context.Context, string, T) error) error {
	return consumeOnly(ctx, b, stream, name, nil, n, handle)
}

// consumeOnly is consume for the subjects given (none: all of them).
func consumeOnly[T any](ctx context.Context, b *bus, stream, name string, subjects []string, n int, handle func(context.Context, string, T) error) error {
	c, err := b.js.CreateOrUpdateConsumer(ctx, stream, jetstream.ConsumerConfig{
		Durable: name, FilterSubjects: subjects, AckPolicy: jetstream.AckExplicitPolicy, MaxAckPending: n, AckWait: 2 * time.Minute})
	if err != nil {
		return fmt.Errorf("consumer %s: %w", name, err)
	}
	queue, sem := "bus."+strings.ToLower(stream), make(chan struct{}, n)
	str, err := b.js.Stream(ctx, stream)
	if err != nil {
		return err
	}
	trackQueue(queue, "", func(ctx context.Context) (pending, inFlight int64, oldest time.Time) {
		i, err := c.Info(ctx)
		if err != nil {
			return 0, 0, time.Time{}
		}
		// A work queue holds only what waits: its first message is the oldest.
		if si, err := str.Info(ctx); err == nil && si.Config.Retention == jetstream.WorkQueuePolicy && si.State.Msgs > 0 {
			oldest = si.State.FirstTime
		}
		return int64(i.NumPending), int64(i.NumAckPending), oldest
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
			data, meta := m.Data(), m.Headers().Get(metaHeader)
			if p, ok := any(&v).(payloadIn); ok && meta != "" {
				p.setPayload(data)
				data = []byte(meta)
			}
			if err := json.Unmarshal(data, &v); err != nil {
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
