package oo

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestRetriesUntilServerUp(t *testing.T) {
	var mu sync.Mutex
	calls, got := 0, 0
	var user, pass string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable) // still starting
			return
		}
		user, pass, _ = r.BasicAuth()
		var recs []map[string]any
		json.NewDecoder(r.Body).Decode(&recs)
		got += len(recs)
	}))
	defer srv.Close()

	s := New(Config{URL: srv.URL, Org: "default", User: "u@x", Token: "tok"})
	log := slog.New(NewHandler(s, "logs", slog.NewTextHandler(io.Discard, nil)))
	for i := range 50 {
		log.Info("hello", "i", i)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		done := got == 50
		mu.Unlock()
		if done || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.Close()
	mu.Lock()
	defer mu.Unlock()
	if got != 50 || s.dropped.Load() != 0 {
		t.Fatalf("delivered %d/50, dropped %d", got, s.dropped.Load())
	}
	if user != "u@x" || pass != "tok" {
		t.Fatalf("auth = %q:%q", user, pass)
	}
}

func TestStampedAddsTimestamp(t *testing.T) {
	at := time.Date(2026, 12, 11, 1, 2, 3, 4000, time.UTC)
	b, err := json.Marshal(stamped{at: at.UnixMicro(), rec: struct {
		Site string `json:"site"`
	}{"bbc.com"}})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	if m["site"] != "bbc.com" || int64(m["_timestamp"].(float64)) != at.UnixMicro() {
		t.Fatalf("got %s", b)
	}
	if b, _ := json.Marshal(stamped{at: 1, rec: struct{}{}}); string(b) != `{"_timestamp":1}` {
		t.Fatalf("empty object: %s", b)
	}
}
