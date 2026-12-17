package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testServer(t *testing.T) (*httptest.Server, *http.Client) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/moved":
			http.Redirect(w, r, "/a", http.StatusMovedPermanently)
		case "/big":
			w.Write([]byte(strings.Repeat("x", bodyLimit+10)))
		default:
			w.Write([]byte("hello"))
		}
	}))
	t.Cleanup(srv.Close)
	c := newHTTPClient()
	c.Transport.(*http.Transport).TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig
	return srv, c
}

func TestFetchOneHop(t *testing.T) {
	srv, c := testServer(t)
	ctx := context.Background()
	if r := fetch(ctx, c, Task{URL: srv.URL + "/a", Granted: time.Now()}); r.Status != 200 || string(r.Body) != "hello" {
		t.Fatalf("got %d %q %s", r.Status, r.Body, r.Error)
	}
	r := fetch(ctx, c, Task{URL: srv.URL + "/moved", Granted: time.Now()})
	if r.Status != 301 || r.Header.Get("Location") != "/a" {
		t.Fatalf("a redirect must come back unfollowed: %d %q", r.Status, r.Header.Get("Location"))
	}
	if r := fetch(ctx, c, Task{URL: srv.URL + "/big", Granted: time.Now()}); !r.Truncated || len(r.Body) != bodyLimit {
		t.Fatalf("truncated=%v len=%d", r.Truncated, len(r.Body))
	}
}

// A grant that waited too long on the bus is void: sending it late could
// bunch requests closer than the budget allows.
func TestFetchExpiredGrant(t *testing.T) {
	srv, c := testServer(t)
	r := fetch(context.Background(), c, Task{URL: srv.URL + "/a", Granted: time.Now().Add(-time.Second)})
	if r.Error != "grant expired" || !r.Sent.IsZero() {
		t.Fatalf("an expired grant went out: %+v", r)
	}
}
