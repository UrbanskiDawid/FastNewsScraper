// newscrawler finds new articles on a list of news sites as soon as they
// are published, within each site's request budget, and emits each one
// parsed. Its roles — scheduler, fetchers, parsers, sink — talk over NATS
// JetStream, so they run in one process or spread over many. Everything
// it does is traced and measured through OpenTelemetry. See README.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	_ "net/http/pprof"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"
)

func main() {
	var c config
	flag.StringVar(&c.sites, "sites", "sites.txt", "the site list: domain and requests/minute per line")
	flag.StringVar(&c.data, "data", "data", "where the embedded NATS server keeps its streams")
	flag.StringVar(&c.nats, "nats", "", "the NATS server's URL; empty: run one in this process, stored in <data>/nats")
	flag.StringVar(&c.roles, "roles", "scheduler,fetcher,parser,sink", "the roles this process runs")
	flag.IntVar(&c.fetchers, "fetchers", 512, "requests in flight at most")
	flag.IntVar(&c.parsers, "parsers", runtime.NumCPU(), "responses parsed at once at most")
	flag.StringVar(&c.clickhouse, "clickhouse", os.Getenv("CH_DSN"), "the article store, for the sink: clickhouse://user:password@host:9000/db")
	flag.StringVar(&c.live, "live", os.Getenv("LIVE_ADDR"), "address to serve the live view on, e.g. :8090; empty: none")
	flag.StringVar(&c.debug, "debug", "", "address to serve /debug/pprof on, e.g. 127.0.0.1:6060; empty: none")
	flag.Parse()
	if err := run(c); err != nil {
		slog.Error("crawler", "err", err)
		os.Exit(1)
	}
}

type config struct {
	sites, data, nats, roles, debug, live, clickhouse string
	fetchers, parsers                                 int
}

func run(c config) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	shutdown, err := setupTelemetry(ctx, c.roles)
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutdown(ctx)
	}()
	if c.debug != "" {
		go func() { slog.Error("debug server", "err", http.ListenAndServe(c.debug, nil)) }()
	}
	sites, err := readSites(c.sites)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(c.data, 0o755); err != nil {
		return err
	}
	b, err := openBus(ctx, c.nats, filepath.Join(c.data, "nats"))
	if err != nil {
		return err
	}
	defer b.Close()
	slog.Warn("crawler started", "sites", len(sites), "roles", c.roles)

	g, ctx := errgroup.WithContext(ctx)
	has := func(r string) bool { return slices.Contains(strings.Split(c.roles, ","), r) }
	if has("scheduler") {
		g.Go(func() error { return runScheduler(ctx, b, sites) })
	}
	if has("fetcher") {
		g.Go(func() error { return runFetchers(ctx, b, c.fetchers, newHTTPClient()) })
	}
	if has("parser") {
		g.Go(func() error { return runParsers(ctx, b, c.parsers) })
	}
	if c.live != "" {
		g.Go(func() error { return serveLive(ctx, b, c.live) })
	}
	if has("sink") {
		if c.clickhouse == "" {
			return errors.New("the sink role needs -clickhouse or CH_DSN")
		}
		write, err := openArticles(c.clickhouse)
		if err != nil {
			return err
		}
		g.Go(func() error { return runSink(ctx, b, write) })
	}
	return g.Wait()
}

// readSites reads the site list: "domain rpm" per line, # comments; further
// columns (the appendix's expected volumes) are for the reader.
func readSites(path string) ([]Site, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []Site
	for i, line := range strings.Split(string(b), "\n") {
		line, _, _ = strings.Cut(line, "#")
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		rpm := 0
		if len(f) >= 2 {
			rpm, _ = strconv.Atoi(f[1])
		}
		if rpm < 1 {
			return nil, fmt.Errorf("%s:%d: want: domain rpm", path, i+1)
		}
		home := strings.ToLower(f[0]) // as typed in a browser: www.x.com is x.com, its homepage on www
		out = append(out, Site{Domain: strings.TrimPrefix(home, "www."), Home: home, RPM: rpm})
	}
	return out, nil
}
