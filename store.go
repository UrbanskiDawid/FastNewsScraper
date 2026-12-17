package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/cockroachdb/pebble/v2"
)

// store is the scheduler's memory, in Pebble: what each site has learned,
// and every URL key a source has shown. It holds only what the
// run's own requests found, so a restart continues the run where it was.
//
//	site/<domain>       → the site's state (JSON)
//	seen/<domain>/<key> → when a source first showed the URL (RFC 3339)
type store struct{ db *pebble.DB }

func openStore(dir string) (*store, error) {
	db, err := pebble.Open(dir, &pebble.Options{Logger: pebbleLog{}})
	if err != nil {
		return nil, err
	}
	return &store{db}, nil
}

func (s *store) Close() error { return s.db.Close() }

// pebbleLog keeps Pebble's errors and drops its chatter.
type pebbleLog struct{}

func (pebbleLog) Infof(string, ...any)         {}
func (pebbleLog) Errorf(f string, args ...any) { slog.Error("pebble: " + fmt.Sprintf(f, args...)) }
func (pebbleLog) Fatalf(f string, args ...any) {
	slog.Error("pebble: " + fmt.Sprintf(f, args...))
	os.Exit(1)
}

// firstSeen marks URL key k of site as seen at t, and reports whether this
// is the first time. Not atomic: callers hold the site's lock.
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
