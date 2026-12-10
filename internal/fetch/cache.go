package fetch

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
)

// Cache stores responses on disk, one pair of files per URL:
//
//	<Dir>/<host>/<sha256(url)[:32]>.json  metadata (URL, status, headers, time)
//	<Dir>/<host>/<sha256(url)[:32]>.body  raw body
//
// Used as a Transport it serves only what is on disk and never touches the
// network. This is a development aid: the rules forbid a scored run from
// using anything fetched outside that run.
type Cache struct {
	Dir string
}

func (c Cache) paths(rawURL string) (meta, body string) {
	host := "_"
	if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
		host = u.Host
	}
	sum := sha256.Sum256([]byte(rawURL))
	base := filepath.Join(c.Dir, host, hex.EncodeToString(sum[:16]))
	return base + ".json", base + ".body"
}

// Has reports whether url is cached.
func (c Cache) Has(rawURL string) bool {
	meta, _ := c.paths(rawURL)
	_, err := os.Stat(meta)
	return err == nil
}

// Get implements Transport from disk.
func (c Cache) Get(_ context.Context, rawURL string) (*Response, error) {
	meta, body := c.paths(rawURL)
	raw, err := os.ReadFile(meta)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotCached
	}
	if err != nil {
		return nil, err
	}
	var r Response
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	if r.Body, err = os.ReadFile(body); err != nil {
		return nil, err
	}
	return &r, nil
}

// Put saves r under r.URL, and also under r.FinalURL after a redirect (a
// worker polls the redirect target once it knows it). The body is written first and the metadata last,
// each atomically, so a crash never leaves metadata without a body.
func (c Cache) Put(r *Response) error {
	if err := c.put(r.URL, r); err != nil {
		return err
	}
	if r.FinalURL != "" && r.FinalURL != r.URL {
		return c.put(r.FinalURL, r)
	}
	return nil
}

func (c Cache) put(key string, r *Response) error {
	meta, body := c.paths(key)
	if err := os.MkdirAll(filepath.Dir(meta), 0o755); err != nil {
		return err
	}
	if err := writeAtomic(body, r.Body); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(meta, raw)
}

func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Recorder fetches through Next and saves every response to Cache.
type Recorder struct {
	Next  Transport
	Cache Cache
}

func (r Recorder) Get(ctx context.Context, url string) (*Response, error) {
	resp, err := r.Next.Get(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := r.Cache.Put(resp); err != nil {
		return resp, err
	}
	return resp, nil
}

// Snapshot keeps one timestamped, gzipped copy of r that is never
// overwritten, so a page's history can be replayed later:
//
//	<Dir>/snapshots/<host>/<unix-nanos>.json     metadata
//	<Dir>/snapshots/<host>/<unix-nanos>.html.gz  body
func (c Cache) Snapshot(r *Response) error {
	host := "_"
	if u, err := url.Parse(r.FinalURL); err == nil && u.Host != "" {
		host = u.Host
	}
	dir := filepath.Join(c.Dir, "snapshots", host)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	base := filepath.Join(dir, strconv.FormatInt(r.FetchedAt.UnixNano(), 10))
	f, err := os.Create(base + ".html.gz.tmp")
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(f)
	_, err = zw.Write(r.Body)
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(base+".html.gz.tmp", base+".html.gz"); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(base+".json", raw)
}
