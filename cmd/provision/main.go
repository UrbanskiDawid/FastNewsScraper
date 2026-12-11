// provision creates or updates the crawler's OpenObserve dashboards. The
// dashboards are defined here, in code, and upserted by title on every
// deploy (docker compose runs this as a one-shot service), so they survive
// OpenObserve restarts, redeploys and even a wiped data directory. Edits
// made in the UI are overwritten on the next deploy: copy them here.
//
// Env: OO_URL, OO_ORG (default "default"), OO_USER, OO_PASSWORD.
// Flags: -dry-run prints the JSON instead of sending it.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func main() {
	dry := flag.Bool("dry-run", false, "print the dashboards as JSON, send nothing")
	flag.Parse()

	boards := []dashboard{workers(), overview(), siteDetail(), reference()}
	if *dry {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		for _, b := range boards {
			enc.Encode(b)
		}
		return
	}

	c := client{
		base: strings.TrimSuffix(os.Getenv("OO_URL"), "/"),
		org:  envOr("OO_ORG", "default"),
		user: os.Getenv("OO_USER"),
		pass: os.Getenv("OO_PASSWORD"),
		http: &http.Client{Timeout: 20 * time.Second},
	}
	if c.base == "" || c.user == "" || c.pass == "" {
		fail("OO_URL, OO_USER and OO_PASSWORD are required")
	}
	if err := c.waitReady(2 * time.Minute); err != nil {
		fail(err.Error())
	}
	existing, err := c.list()
	if err != nil {
		fail("list dashboards: " + err.Error())
	}
	for _, b := range boards {
		if cur, ok := existing[b.Title]; ok {
			err = c.update(cur, b)
			slog.Info("dashboard updated", "title", b.Title, "id", cur.ID, "err", err)
		} else {
			err = c.create(b)
			slog.Info("dashboard created", "title", b.Title, "err", err)
		}
		if err != nil {
			fail(err.Error())
		}
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func fail(msg string) {
	slog.Error("provision", "err", msg)
	os.Exit(1)
}

// ---- OpenObserve API ----

type client struct {
	base, org, user, pass string
	http                  *http.Client
}

type existingBoard struct {
	ID, Hash, Folder string
}

func (c client) do(method, path string, body any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(c.user, c.pass)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s %s: %s: %.300s", method, path, resp.Status, out)
	}
	return out, nil
}

func (c client) waitReady(max time.Duration) error {
	deadline := time.Now().Add(max)
	for {
		resp, err := c.http.Get(c.base + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("openobserve not ready after %s: %v", max, err)
		}
		time.Sleep(2 * time.Second)
	}
}

func (c client) list() (map[string]existingBoard, error) {
	raw, err := c.do("GET", "/api/"+c.org+"/dashboards", nil)
	if err != nil {
		return nil, err
	}
	var r struct {
		Dashboards []struct {
			ID     string `json:"dashboard_id"`
			Title  string `json:"title"`
			Hash   string `json:"hash"`
			Folder string `json:"folder_id"`
		} `json:"dashboards"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	m := map[string]existingBoard{}
	for _, d := range r.Dashboards {
		m[d.Title] = existingBoard{d.ID, d.Hash, d.Folder}
	}
	return m, nil
}

func (c client) create(b dashboard) error {
	_, err := c.do("POST", "/api/"+c.org+"/dashboards", b)
	return err
}

func (c client) update(cur existingBoard, b dashboard) error {
	b.DashboardID = cur.ID
	folder := cur.Folder
	if folder == "" {
		folder = "default"
	}
	q := url.Values{"folder": {folder}, "hash": {cur.Hash}}
	_, err := c.do("PUT", "/api/"+c.org+"/dashboards/"+cur.ID+"?"+q.Encode(), b)
	return err
}
