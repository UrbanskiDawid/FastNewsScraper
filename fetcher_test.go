package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// One round trip: a page comes back whole, a redirect unfollowed.
func TestFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, "/a", http.StatusMovedPermanently)
			return
		}
		w.Write([]byte("hello"))
	}))
	defer srv.Close()
	c, ctx := newHTTPClient(), context.Background()
	if r := fetch(ctx, c, Task{URL: srv.URL + "/a"}); r.Status != 200 || string(r.Body) != "hello" {
		t.Fatalf("got %d %q %s", r.Status, r.Body, r.Error)
	}
	if r := fetch(ctx, c, Task{URL: srv.URL + "/moved"}); r.Status != 301 || r.Header.Get("Location") != "/a" {
		t.Fatalf("a redirect must come back unfollowed: %d %q", r.Status, r.Header.Get("Location"))
	}
}
