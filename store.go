package main

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/cockroachdb/pebble/v2"
)

// store is the run's memory, in Pebble: the run's start, what each site has
// learned, and every URL key a source has shown. It holds only what the
// run's own requests found, so a restart continues the run where it was.
//
//	run                 → the run's start (RFC 3339)
//	site/<domain>       → the site's state (JSON)
//	seen/<domain>/<key> → when a source first showed the URL (unix s)
type store struct{ db *pebble.DB }

func openStore(dir string) (*store, error) {
	db, err := pebble.Open(dir, &pebble.Options{})
	if err != nil {
		return nil, err
	}
	return &store{db}, nil
}

func (s *store) Close() error { return s.db.Close() }

// runStart returns the run's start, or starts a run at now. The start is
// the "new article" cut-off: a restart must not move it.
func (s *store) runStart(now time.Time) (start time.Time, resumed bool, err error) {
	v, err := s.get("run")
	if err == nil {
		start, err = time.Parse(time.RFC3339Nano, string(v))
		return start, true, err
	}
	if !errors.Is(err, pebble.ErrNotFound) {
		return time.Time{}, false, err
	}
	return now, false, s.db.Set([]byte("run"), []byte(now.UTC().Format(time.RFC3339Nano)), pebble.Sync)
}

// firstSeen marks URL key k of site as seen at t, and reports whether this
// is the first time. Not atomic: one goroutine owns each site.
func (s *store) firstSeen(site, k string, t time.Time) (bool, error) {
	id := "seen/" + site + "/" + k
	if _, err := s.get(id); !errors.Is(err, pebble.ErrNotFound) {
		return false, err
	}
	return true, s.db.Set([]byte(id), []byte(t.UTC().Format(time.RFC3339)), pebble.NoSync)
}

// load reads site's state into v; false if there is none yet.
func (s *store) load(site string, v any) (bool, error) {
	b, err := s.get("site/" + site)
	if errors.Is(err, pebble.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(b, v)
}

// save writes site's state.
func (s *store) save(site string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.db.Set([]byte("site/"+site), b, pebble.Sync)
}

func (s *store) get(k string) ([]byte, error) {
	v, c, err := s.db.Get([]byte(k))
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return append([]byte(nil), v...), nil
}
