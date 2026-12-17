// newscrawler finds new articles on a list of news sites as soon as they
// are published, within each site's request budget, and emits each one
// parsed. Its roles — scheduler, fetchers, parsers, sink — talk over NATS
// JetStream, so they run in one process or spread over many. Everything
// it does is traced and measured through OpenTelemetry. See README.md.
package main

import (
	"context"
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

	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/errgroup"
)

func main() {
	var c config
	flag.StringVar(&c.sites, "sites", "sites.txt", "the site list: domain and requests/minute per line")
	flag.StringVar(&c.data, "data", "data", "the run's directory: a restart continues the run kept there, an empty one starts a new run")
	flag.StringVar(&c.nats, "nats", "", "the NATS server's URL; empty: run one in this process, stored in <data>/nats")
	flag.StringVar(&c.roles, "roles", "scheduler,fetcher,parser,sink", "the roles this process runs")
	flag.IntVar(&c.fetchers, "fetchers", 512, "requests in flight at most")
	flag.IntVar(&c.parsers, "parsers", runtime.NumCPU(), "responses parsed at once at most")
	flag.StringVar(&c.debug, "debug", "", "address to serve /debug/pprof on, e.g. 127.0.0.1:6060; empty: none")
	flag.Parse()
	if err := run(c); err != nil {
		slog.Error("crawler", "err", err)
		os.Exit(1)
	}
}

type config struct {
	sites, data, nats, roles, debug string
	fetchers, parsers               int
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
	start, resumed, err := b.runStart(ctx, time.Now())
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%s run started %s (resumed %v), %d sites, roles %s\n", time.Now().Format(time.RFC3339), start.Format(time.RFC3339), resumed, len(sites), c.roles)

	g, ctx := errgroup.WithContext(ctx)
	has := func(r string) bool { return slices.Contains(strings.Split(c.roles, ","), r) }
	if has("scheduler") {
		st, err := openStore(filepath.Join(c.data, "pebble"))
		if err != nil {
			return err
		}
		defer st.Close()
		g.Go(func() error { return runScheduler(ctx, b, st, sites, start, resumed) })
	}
	if has("fetcher") {
		g.Go(func() error { return runFetchers(ctx, b, c.fetchers, newHTTPClient()) })
	}
	if has("parser") {
		g.Go(func() error { return runParsers(ctx, b, c.parsers) })
	}
	if has("sink") {
		ref, err := newRef(start, sites, c.data)
		if err != nil {
			return err
		}
		g.Go(func() error { ref.run(ctx, reportRef); return nil })
		g.Go(func() error { return runSink(ctx, b, c.data, ref) })
	}
	return g.Wait()
}

var (
	refFound, _ = meter.Float64Gauge("crawler.reference.found_ratio", metricDesc("Of the articles Google News listed, the share we reported too"))
	refLead, _  = meter.Float64Gauge("crawler.reference.lead", metric.WithUnit("min"), metricDesc("Median of Google News' first listing − our report; positive: we were faster"))
	refItems, _ = meter.Int64Gauge("crawler.reference.items", metricDesc("Google News articles in the comparison window"))
)

// reportRef reports one site's comparison with Google News.
func reportRef(st RefStats) {
	ctx, a := context.Background(), metric.WithAttributes(attrSite(st.Site))
	refItems.Record(ctx, int64(st.Items), a)
	if st.Items >= refMinItems {
		refFound.Record(ctx, st.FoundPct/100, a)
	}
	if st.LeadN >= refMinLead {
		refLead.Record(ctx, st.LeadMin, a)
	}
	slog.Info("reference", "site", st.Site, "items", st.Items, "found", st.Found, "found_pct", st.FoundPct,
		"lead_n", st.LeadN, "lead_p50_min", st.LeadMin, "pending", st.Pending)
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
		out = append(out, Site{Domain: strings.ToLower(f[0]), RPM: rpm})
	}
	return out, nil
}
