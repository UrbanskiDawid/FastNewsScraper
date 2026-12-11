package sites

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	c, err := Parse([]byte("sites:\n  - { domain: 'https://www.BBC.com/', rpm: 5, p10: 8, p90: 50 }\n  - { domain: ce.cn, rpm: 3 }\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Sites) != 2 || c.Sites[0] != (Site{Domain: "bbc.com", RPM: 5, P10: 8, P90: 50}) || c.Sites[1].Domain != "ce.cn" {
		t.Fatalf("got %+v", c.Sites)
	}
}

func TestParseErrors(t *testing.T) {
	for name, y := range map[string]string{
		"dup":     "sites:\n  - {domain: a.com, rpm: 1}\n  - {domain: www.a.com, rpm: 2}\n",
		"zeroRPM": "sites:\n  - {domain: a.com}\n",
		"typo":    "sites:\n  - {domain: a.com, rmp: 3}\n",
		"empty":   "sites:\n  - {domain: '', rpm: 3}\n",
		"path":    "sites:\n  - {domain: a.com/news, rpm: 3}\n",
		"p10>p90": "sites:\n  - {domain: a.com, rpm: 3, p10: 9, p90: 1}\n",
		"delay":   "sites:\n  - {domain: a.com, rpm: 3, crawl_delay: 10}\n", // read from robots.txt, never set by hand
		"syntax":  "sites: [\n",
	} {
		if _, err := Parse([]byte(y)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestRepoSitesYAML(t *testing.T) {
	raw, err := os.ReadFile("../../sites.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Sites) != 19 {
		t.Fatalf("want 19 sites, got %d", len(c.Sites))
	}
}

func TestWatcher(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sites.yaml")
	write := func(s string) {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("sites:\n  - {domain: a.com, rpm: 1}\n")

	var mu sync.Mutex
	var got []string
	onChange := func(c *Config) {
		var ds []string
		for _, s := range c.Sites {
			ds = append(ds, s.Domain)
		}
		mu.Lock()
		got = append(got, strings.Join(ds, ","))
		mu.Unlock()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := Watch(ctx, p, 10*time.Millisecond, onChange); err != nil {
		t.Fatal(err)
	}
	waitFor := func(n int) []string {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			g := append([]string(nil), got...)
			mu.Unlock()
			if len(g) >= n {
				return g
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %d reloads, got %v", n, got)
		return nil
	}
	waitFor(1)

	future := func(d time.Duration) { _ = os.Chtimes(p, time.Now().Add(d), time.Now().Add(d)) }
	write("sites: [\n") // invalid: must be ignored
	future(time.Second)
	time.Sleep(50 * time.Millisecond)
	write("sites:\n  - {domain: a.com, rpm: 1}\n") // same content: no callback
	future(2 * time.Second)
	time.Sleep(50 * time.Millisecond)
	write("sites:\n  - {domain: a.com, rpm: 1}\n  - {domain: b.com, rpm: 2}\n")
	future(3 * time.Second)

	g := waitFor(2)
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || g[0] != "a.com" || g[1] != "a.com,b.com" {
		t.Fatalf("callbacks: %v", got)
	}
}
