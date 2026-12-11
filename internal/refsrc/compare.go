package refsrc

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"exa-crawler/internal/page"
)

// Ours is one record of the crawler's articles.jsonl, the fields the
// comparison needs.
type Ours struct {
	Site         string    `json:"site"`
	URL          string    `json:"url"`
	Canonical    string    `json:"canonical"`
	Title        string    `json:"title"`
	Class        string    `json:"class"`
	DiscoveredAt time.Time `json:"discovered_at"`
	FetchedAt    time.Time `json:"fetched_at"`
	ReportedAt   time.Time `json:"reported_at"`
	PublishedAt  time.Time `json:"published_at"`
}

// reported is when we delivered the article: reported_at, or the fetch time
// for records written before reported_at existed.
func (o Ours) reported() time.Time {
	switch {
	case !o.ReportedAt.IsZero():
		return o.ReportedAt
	case !o.FetchedAt.IsZero():
		return o.FetchedAt
	}
	return o.DiscoveredAt
}

// Row is one finalised article for one reference: the record behind every
// number on the Crawler · Reference dashboard (stream crawler_ref_compare).
type Row struct {
	// Time is the article's first sighting by either side: the dashboard's
	// time axis.
	Time time.Time `json:"time"`
	Site string    `json:"site"`
	Ref  string    `json:"ref"`
	// Side: both, ours_only (we reported it, the reference never listed
	// it within the settle window) or ref_only (we missed it).
	Side  string `json:"side"`
	Title string `json:"title"`
	// OurClass is our class (new, resurfaced, …) when we have it. Only
	// new articles are counted as ours; a reference article that matches
	// an older one of ours is still "both" (we have it).
	OurClass string `json:"our_class"`
	OurNew   bool   `json:"our_new"`
	OurURL   string `json:"our_url"`
	RefURL   string `json:"ref_url"`
	MatchBy  string `json:"match_by"` // url or title
	// PublishedAt is our publish time when we have the article, else the
	// reference's (gnews pubDate); absent for a GDELT-only article.
	PublishedAt     time.Time `json:"published_at,omitzero"`
	OurDiscoveredAt time.Time `json:"our_discovered_at,omitzero"`
	OurReportedAt   time.Time `json:"our_reported_at,omitzero"`
	RefSeenAt       time.Time `json:"ref_seen_at,omitzero"`
	// LeadS = ref_seen_at − our_reported_at (both only): positive = we
	// delivered it before the reference had it.
	LeadS *float64 `json:"lead_s,omitempty"`
	// Outcome (both only): we_first, tie or ref_first. A lead within the
	// reference's resolution (GDELT 15 min, gnews one poll interval) is a
	// tie; unknown when the reference listed it on a baseline poll.
	Outcome        string    `json:"outcome"`
	RefResolutionS float64   `json:"ref_resolution_s"`
	OurLatencyS    *float64  `json:"our_latency_s,omitempty"` // our_reported_at − published_at
	RefLatencyS    *float64  `json:"ref_latency_s,omitempty"` // ref_seen_at − published_at
	FinalisedAt    time.Time `json:"finalised_at"`
}

type ourEntry struct {
	Ours
	key   string          // page.Key of the URL
	ukeys []string        // URL keys: the URL and the same-site canonical
	tkeys []string        // TitleKeys
	done  map[string]bool // ref → finalised for it
}

type refEntry struct {
	Item
	ID   string `json:"id"`
	Done bool   `json:"done,omitempty"`
}

// siteIdx is one site's articles, ours and per reference, with their keys.
type siteIdx struct {
	ours    []*ourEntry
	ourKey  map[string]*ourEntry            // URL key → ours
	ourT    map[string]*ourEntry            // title key → ours
	refs    map[string]map[string]*refEntry // ref → id → item
	refKey  map[string]map[string]*refEntry // ref → URL key or title key → item
	coverAt map[string]time.Time            // ref → first poll − lookback: from when it watched the site
}

// Tracker matches the reference items to our articles and finalises each
// article once it is Settle old, so both sides have had the same time to
// list it. Safe for concurrent use.
type Tracker struct {
	RunStart time.Time
	Settle   time.Duration            // default 3 h
	Keep     time.Duration            // how long articles are kept for matching, default 48 h
	Res      map[string]time.Duration // ref → resolution of its seen time

	mu      sync.Mutex
	sites   map[string]*siteIdx
	oldDone map[string]map[string]bool // ref → our URL keys finalised before a restart
}

func NewTracker(runStart time.Time, settle time.Duration, res map[string]time.Duration) *Tracker {
	return &Tracker{RunStart: runStart, Settle: settle, Keep: 48 * time.Hour, Res: res,
		sites: map[string]*siteIdx{}, oldDone: map[string]map[string]bool{}}
}

func (t *Tracker) site(s string) *siteIdx {
	x := t.sites[s]
	if x == nil {
		x = &siteIdx{ourKey: map[string]*ourEntry{}, ourT: map[string]*ourEntry{},
			refs: map[string]map[string]*refEntry{}, refKey: map[string]map[string]*refEntry{}, coverAt: map[string]time.Time{}}
		t.sites[s] = x
	}
	return x
}

// Polled records a successful poll of site by ref: the first one fixes from
// when the reference watched it (the poll minus its lookback). Our articles
// found before that are not counted as ours_only for that reference.
func (t *Tracker) Polled(ref, site string, at time.Time, lookback time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	x := t.site(site)
	if _, ok := x.coverAt[ref]; !ok {
		x.coverAt[ref] = at.Add(-lookback)
	}
}

// AddRef adds what a reference listed; items it already had keep their
// first seen time. An item without SeenAt is stamped at (the poll's time),
// unless baseline: the poll followed no recent one, so the item may have
// been listed long before; it is then marked Baseline and stamped with its
// publish time when it has one. It returns the items that were new.
func (t *Tracker) AddRef(items []Item, at time.Time, baseline bool) []Item {
	t.mu.Lock()
	defer t.mu.Unlock()
	var fresh []Item
	for _, it := range items {
		id := refID(it)
		if id == "" {
			continue
		}
		x := t.site(it.Site)
		if x.refs[it.Ref] == nil {
			x.refs[it.Ref] = map[string]*refEntry{}
			x.refKey[it.Ref] = map[string]*refEntry{}
		}
		if _, ok := x.refs[it.Ref][id]; ok {
			continue
		}
		if it.SeenAt.IsZero() {
			it.SeenAt = at
			if baseline {
				it.Baseline = true
				if !it.PublishedAt.IsZero() && it.PublishedAt.Before(at) {
					it.SeenAt = it.PublishedAt
				}
			}
		}
		e := &refEntry{Item: it, ID: id}
		x.indexRef(e)
		fresh = append(fresh, it)
	}
	return fresh
}

func refID(it Item) string {
	if it.ByURL {
		return page.Key(it.URL)
	}
	if k := TitleKeys(it.Title); len(k) > 0 {
		return k[0]
	}
	return ""
}

func (x *siteIdx) indexRef(e *refEntry) {
	x.refs[e.Ref][e.ID] = e
	if e.ByURL {
		x.refKey[e.Ref][e.ID] = e
	}
	for _, k := range TitleKeys(e.Title) {
		if _, taken := x.refKey[e.Ref][k]; !taken {
			x.refKey[e.Ref][k] = e
		}
	}
}

// AddOurs adds one of our records (any class). A URL already known is
// ignored: the first record of an article is the one that counts.
func (t *Tracker) AddOurs(o Ours) {
	if o.Site == "" || o.URL == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	x := t.site(o.Site)
	key := page.Key(o.URL)
	if _, ok := x.ourKey[key]; ok {
		return
	}
	e := &ourEntry{Ours: o, key: key, ukeys: []string{key}, tkeys: TitleKeys(o.Title), done: map[string]bool{}}
	if c, err := url.Parse(o.Canonical); err == nil && o.Canonical != "" && page.SameSite(c, o.Site) {
		if ck := page.Key(o.Canonical); ck != key {
			e.ukeys = append(e.ukeys, ck)
		}
	}
	for ref, keys := range t.oldDone {
		if keys[key] {
			e.done[ref] = true
		}
	}
	x.ours = append(x.ours, e)
	x.indexOurs(e)
}

func (x *siteIdx) indexOurs(e *ourEntry) {
	for _, k := range e.ukeys {
		if _, taken := x.ourKey[k]; !taken {
			x.ourKey[k] = e
		}
	}
	for _, k := range e.tkeys {
		if _, taken := x.ourT[k]; !taken {
			x.ourT[k] = e
		}
	}
}

// findOurs is our article for a reference item: by URL first, then title.
func (x *siteIdx) findOurs(e *refEntry) (*ourEntry, string) {
	if e.ByURL {
		if o := x.ourKey[e.ID]; o != nil {
			return o, "url"
		}
	}
	for _, k := range TitleKeys(e.Title) {
		if o := x.ourT[k]; o != nil {
			return o, "title"
		}
	}
	return nil, ""
}

// findRef is the reference's item for one of our articles.
func (x *siteIdx) findRef(ref string, o *ourEntry) (*refEntry, string) {
	idx := x.refKey[ref]
	for _, k := range o.ukeys {
		if e := idx[k]; e != nil && e.ByURL {
			return e, "url"
		}
	}
	for _, k := range o.tkeys {
		if e := idx[k]; e != nil {
			return e, "title"
		}
	}
	return nil, ""
}

// refTime is when the reference says the article is from: its publish time
// when it gives one, else when it saw it.
func refTime(it Item) time.Time {
	if !it.PublishedAt.IsZero() {
		return it.PublishedAt
	}
	return it.SeenAt
}

// Finalise judges every article whose first sighting is Settle old, for
// every reference that has polled its site, and returns one row per
// article and reference. Each article is judged once per reference.
func (t *Tracker) Finalise(now time.Time) []Row {
	t.mu.Lock()
	defer t.mu.Unlock()
	settle := t.Settle
	if settle <= 0 {
		settle = 3 * time.Hour
	}
	cut := now.Add(-settle)
	var rows []Row
	for site, x := range t.sites {
		// Every reference that has polled the site, even one that never
		// listed anything for it: then all our new articles are ours_only.
		for ref, cover := range x.coverAt {
			items := x.refs[ref]
			// The reference's items, oldest first, so a title shared by two
			// items is matched in time order.
			list := make([]*refEntry, 0, len(items))
			for _, e := range items {
				if !e.Done && !e.SeenAt.After(cut) {
					list = append(list, e)
				}
			}
			sort.Slice(list, func(i, j int) bool { return list[i].SeenAt.Before(list[j].SeenAt) })
			for _, e := range list {
				o, by := x.findOurs(e)
				if o != nil && o.done[ref] {
					e.Done = true // we already judged our copy (the reference was > Settle later)
					continue
				}
				if o != nil && o.Class != "new" && refTime(e.Item).Before(t.RunStart) {
					continue // an old article on both sides: not part of the run
				}
				if o != nil {
					rows = append(rows, t.both(site, ref, o, e, by, now))
					o.done[ref], e.Done = true, true
					continue
				}
				if refTime(e.Item).Before(t.RunStart) {
					continue // from before the run: never ours to find; may still match an old one of ours
				}
				rows = append(rows, t.refOnly(site, e, now))
				e.Done = true
			}
			// Our new articles the reference never listed.
			for _, o := range x.ours {
				if o.done[ref] || o.Class != "new" || o.DiscoveredAt.After(cut) || o.DiscoveredAt.Before(cover) {
					continue
				}
				e, by := x.findRef(ref, o)
				switch {
				case e != nil && e.Done:
					o.done[ref] = true // the reference listed it > Settle before we found it: already a ref_only row
				case e != nil:
					rows = append(rows, t.both(site, ref, o, e, by, now))
					o.done[ref], e.Done = true, true
				default:
					rows = append(rows, t.oursOnly(site, ref, o, now))
					o.done[ref] = true
				}
			}
		}
	}
	return rows
}

func secs(d time.Duration) *float64 { s := d.Seconds(); return &s }

func (t *Tracker) both(site, ref string, o *ourEntry, e *refEntry, by string, now time.Time) Row {
	res := t.Res[ref]
	r := Row{Site: site, Ref: ref, Side: "both", Title: o.Title, OurClass: o.Class, OurNew: o.Class == "new",
		OurURL: o.URL, RefURL: e.URL, MatchBy: by, OurDiscoveredAt: o.DiscoveredAt, OurReportedAt: o.reported(),
		RefSeenAt: e.SeenAt, RefResolutionS: res.Seconds(), FinalisedAt: now}
	r.Time = earliest(o.DiscoveredAt, e.SeenAt)
	lead := e.SeenAt.Sub(r.OurReportedAt)
	if !e.Baseline {
		r.LeadS = secs(lead)
	}
	switch {
	case e.Baseline:
		r.Outcome = "unknown" // when the reference got it is not known
	case lead > res:
		r.Outcome = "we_first"
	case lead < -res:
		r.Outcome = "ref_first"
	default:
		r.Outcome = "tie"
	}
	r.PublishedAt = e.PublishedAt
	if o.Class != "unknown" && !o.PublishedAt.IsZero() {
		r.PublishedAt = o.PublishedAt
	}
	if !r.PublishedAt.IsZero() {
		r.OurLatencyS = secs(r.OurReportedAt.Sub(r.PublishedAt))
		if !e.Baseline {
			r.RefLatencyS = secs(e.SeenAt.Sub(r.PublishedAt))
		}
	}
	return r
}

func (t *Tracker) refOnly(site string, e *refEntry, now time.Time) Row {
	r := Row{Time: e.SeenAt, Site: site, Ref: e.Ref, Side: "ref_only", Title: e.Title, RefURL: e.URL,
		PublishedAt: e.PublishedAt, RefSeenAt: e.SeenAt, RefResolutionS: t.Res[e.Ref].Seconds(), FinalisedAt: now}
	if !e.PublishedAt.IsZero() && !e.Baseline {
		r.RefLatencyS = secs(e.SeenAt.Sub(e.PublishedAt))
	}
	return r
}

func (t *Tracker) oursOnly(site, ref string, o *ourEntry, now time.Time) Row {
	r := Row{Time: o.DiscoveredAt, Site: site, Ref: ref, Side: "ours_only", Title: o.Title, OurClass: o.Class, OurNew: true,
		OurURL: o.URL, PublishedAt: o.PublishedAt, OurDiscoveredAt: o.DiscoveredAt, OurReportedAt: o.reported(),
		RefResolutionS: t.Res[ref].Seconds(), FinalisedAt: now}
	if !o.PublishedAt.IsZero() {
		r.OurLatencyS = secs(r.OurReportedAt.Sub(o.PublishedAt))
	}
	return r
}

func earliest(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

// Prune forgets articles older than Keep, ours and the references'.
func (t *Tracker) Prune(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	keep := t.Keep
	if keep <= 0 {
		keep = 48 * time.Hour
	}
	cut := now.Add(-keep)
	for _, x := range t.sites {
		ours := x.ours[:0]
		for _, o := range x.ours {
			if !o.DiscoveredAt.Before(cut) {
				ours = append(ours, o)
			}
		}
		x.ours = ours
		x.ourKey, x.ourT = map[string]*ourEntry{}, map[string]*ourEntry{}
		for _, o := range x.ours {
			x.indexOurs(o)
		}
		for ref, items := range x.refs {
			x.refKey[ref] = map[string]*refEntry{}
			for id, e := range items {
				if e.SeenAt.Before(cut) {
					delete(items, id)
				}
			}
			for _, e := range items {
				x.indexRef(e)
			}
		}
	}
	t.oldDone = map[string]map[string]bool{} // every restored article has been re-read by now
}

// state is what survives a restart. Our articles are re-read from
// articles.jsonl; only which of them were judged is kept.
type state struct {
	Cover map[string]map[string]time.Time `json:"cover"`     // site → ref → watched since
	Refs  []refEntry                      `json:"refs"`      // every reference item still kept
	Done  map[string][]string             `json:"ours_done"` // ref → our URL keys already judged
}

// Save writes the state to path (atomically).
func (t *Tracker) Save(path string) error {
	t.mu.Lock()
	st := state{Cover: map[string]map[string]time.Time{}, Done: map[string][]string{}}
	for site, x := range t.sites {
		if len(x.coverAt) > 0 {
			st.Cover[site] = x.coverAt
		}
		for _, items := range x.refs {
			for _, e := range items {
				st.Refs = append(st.Refs, *e)
			}
		}
		for _, o := range x.ours {
			for ref := range o.done {
				st.Done[ref] = append(st.Done[ref], o.key)
			}
		}
	}
	for ref, keys := range t.oldDone { // restored but not re-read yet
		for k := range keys {
			st.Done[ref] = append(st.Done[ref], k)
		}
	}
	raw, err := json.Marshal(st)
	t.mu.Unlock()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Load restores a state written by Save. Call it before adding our articles.
func (t *Tracker) Load(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var st state
	if err := json.Unmarshal(raw, &st); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for site, refs := range st.Cover {
		for ref, at := range refs {
			t.site(site).coverAt[ref] = at
		}
	}
	for i := range st.Refs {
		e := st.Refs[i]
		x := t.site(e.Site)
		if x.refs[e.Ref] == nil {
			x.refs[e.Ref] = map[string]*refEntry{}
			x.refKey[e.Ref] = map[string]*refEntry{}
		}
		x.indexRef(&e)
	}
	for ref, keys := range st.Done {
		m := map[string]bool{}
		for _, k := range keys {
			m[k] = true
		}
		t.oldDone[ref] = m
	}
	return nil
}

// SchemaRow is a row with every field of crawler_ref_compare set, sent once
// at startup. OpenObserve fails any query that names a field no row has had
// yet ("Schema error: No field named ref_latency_s"), and lead_s,
// our_latency_s and ref_latency_s are absent from many rows (ours_only,
// ref_only, baseline), so a young stream would break the dashboard. Its site
// and ref are empty and its side is "schema": every panel filters on site
// and ref, so it is never counted.
func SchemaRow(now time.Time) Row {
	zero := 0.0
	return Row{Time: now, Side: "schema", Title: "schema", OurClass: "schema", OurURL: "schema", RefURL: "schema",
		MatchBy: "schema", PublishedAt: now, OurDiscoveredAt: now, OurReportedAt: now, RefSeenAt: now,
		LeadS: &zero, Outcome: "schema", OurLatencyS: &zero, RefLatencyS: &zero, FinalisedAt: now}
}
