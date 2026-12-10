package sites

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

// Blocklist is the global list of URL patterns never to fetch (blocklist.txt):
// one glob per line, matched against the whole URL without its #fragment.
//
// "*" matches any run of characters, "/" included; "?" exactly one character.
//
// A pattern without "://" gets "*://" in front, so it matches http and https.
// Blank lines and lines starting with # are ignored. Matching is case-sensitive
// except for the host, which links already carry in lower case.
//
// The zero value blocks nothing. Safe for concurrent use; WatchBlocklist swaps the
// patterns in place when the file changes.
type Blocklist struct {
	re atomic.Pointer[blockRules]
}

type blockRules struct {
	re       *regexp.Regexp // all patterns as one alternation; nil = empty
	patterns []string
}

// Blocked reports whether url matches any pattern.
func (b *Blocklist) Blocked(url string) bool {
	if b == nil {
		return false
	}
	r := b.re.Load()
	return r != nil && r.re != nil && r.re.MatchString(url)
}

// Len is the number of patterns in use.
func (b *Blocklist) Len() int {
	if r := b.re.Load(); r != nil {
		return len(r.patterns)
	}
	return 0
}

// ParseBlocklist compiles the file's content.
func ParseBlocklist(raw []byte) (*Blocklist, error) {
	r, err := parseRules(raw)
	if err != nil {
		return nil, err
	}
	b := &Blocklist{}
	b.re.Store(r)
	return b, nil
}

func parseRules(raw []byte) (*blockRules, error) {
	var alts, patterns []string
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for n := 1; sc.Scan(); n++ {
		p := strings.TrimSpace(sc.Text())
		if p == "" || strings.HasPrefix(p, "#") {
			continue
		}
		if strings.ContainsAny(p, " \t") {
			return nil, fmt.Errorf("line %d: %q: a pattern cannot contain spaces", n, p)
		}
		if !strings.Contains(p, "://") {
			p = "*://" + p
		}
		patterns = append(patterns, p)
		alts = append(alts, globToRegexp(p))
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	r := &blockRules{patterns: patterns}
	if len(alts) > 0 {
		r.re = regexp.MustCompile(`^(?:` + strings.Join(alts, "|") + `)$`)
	}
	return r, nil
}

func globToRegexp(p string) string {
	var b strings.Builder
	for _, c := range p {
		switch c {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return b.String()
}

// WatchBlocklist loads path into a Blocklist and re-reads it every interval,
// swapping the patterns in when the content changes. A missing file is an
// empty list (it may be created later); an invalid one is an error at startup
// and is logged and ignored after that.
func WatchBlocklist(ctx context.Context, path string, interval time.Duration) (*Blocklist, error) {
	b := &Blocklist{}
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	r, err := parseRules(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	b.re.Store(r)
	slog.Info("blocklist loaded", "path", path, "patterns", len(r.patterns))

	go func() {
		var bad []byte
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			next, err := os.ReadFile(path)
			if err != nil && !os.IsNotExist(err) {
				continue
			}
			if bytes.Equal(next, raw) || (bad != nil && bytes.Equal(next, bad)) {
				continue
			}
			r, err := parseRules(next)
			if err != nil {
				bad = next // log each bad version once
				slog.Error("blocklist invalid, keeping current patterns", "path", path, "err", err)
				continue
			}
			raw = next
			b.re.Store(r)
			slog.Info("blocklist reloaded", "path", path, "patterns", len(r.patterns))
		}
	}()
	return b, nil
}
