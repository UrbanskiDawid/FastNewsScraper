package crawl

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"exa-crawler/internal/fetch"
	"exa-crawler/internal/page"
)

// A run is continuous across restarts (task: "improve the system by
// changing the run in place, so it keeps what it has learned"). Each worker
// writes what it has learned to <StateDir>/<domain>.json every saveEvery
// and when it stops, and reads it back when it starts in the same run: the
// URLs seen (so nothing is baselined twice), every source and what was
// learned about it, the Learner's verdicts, discovery progress, the article
// queues and the cool-off. Only state from the run's own requests is ever
// loaded: the file lives in the run's directory.

// stateVersion changes when the file format does in a way old files cannot
// be read with; such a file is ignored (logged) and the worker starts fresh.
const stateVersion = 1

// saveEvery is how often a worker writes its state.
const saveEvery = 30 * time.Second

// restoredHomeFor: a homepage poll this recent, in state saved this
// recently, lets a restored worker start as "starting" rather than
// "unhealthy" (see restore).
const restoredHomeFor = 10 * time.Minute

type workerState struct {
	Version int       `json:"version"`
	Saved   time.Time `json:"saved"`
	Site    string    `json:"site"`

	Home         string         `json:"home"`
	HomeOK       bool           `json:"home_ok"`
	Tries        int            `json:"tries"`
	Polls        int            `json:"polls"`
	Turn         int            `json:"turn"`
	NewLinks     int            `json:"new_links"`
	Skipped      int            `json:"skipped"`
	LastPoll     time.Time      `json:"last_poll"`
	PollInterval float64        `json:"poll_interval"`
	LastNewLink  time.Time      `json:"last_new_link"`
	Classes      map[string]int `json:"classes"`
	BestURL      string         `json:"best_url"`

	BudgetUsed int64     `json:"budget_used"`
	CoolUntil  time.Time `json:"cool_until"`
	Strikes    int       `json:"strikes"`

	RobotsRead  bool    `json:"robots_read,omitempty"`
	RobotsDelay float64 `json:"robots_delay,omitempty"` // seconds

	Sources []sourceState  `json:"sources"` // srcs, in order: [0] is the homepage
	Seen    []seenState    `json:"seen"`
	Learner learnerState   `json:"learner"`
	Disc    *discState     `json:"disc,omitempty"`
	Queue   []pendingState `json:"queue"`
	Backlog []pendingState `json:"backlog"`

	// Dedupe (dedupe.go); absent in files from before it existed.
	Articles   map[string]articleRef `json:"articles,omitempty"`
	NoiseQuery map[string]int        `json:"noise_query,omitempty"`
	Duplicates int                   `json:"duplicates,omitempty"`
}

type sourceState struct {
	Source
	Val      fetch.Validators `json:"val"`
	NewD     float64          `json:"new_d"`
	HoursD   float64          `json:"hours_d"`
	FirstsD  float64          `json:"firsts_d"`
	SecondsD float64          `json:"seconds_d"`
	LeadN    int              `json:"lead_n"`
	LagN     int              `json:"lag_n"`
	// Known lists the URL keys this source has shown, for a source past
	// the 64th only: the first 64 are stored as bits in seenState.Known.
	Known []string `json:"known,omitempty"`
}

type seenState struct {
	Key      string    `json:"k"`
	Src      int       `json:"s"` // index of the first source in Sources
	At       time.Time `json:"at"`
	Baseline bool      `json:"b,omitempty"`
	Sources  int       `json:"n"`
	Counted  bool      `json:"c,omitempty"`
	Known    uint64    `json:"m,omitempty"` // bit i: Sources[i] has shown it
}

type learnerState struct {
	Templates map[string]templateStatsState `json:"templates"`
	Titles    page.SharedParts              `json:"titles"`
}

type templateStatsState struct {
	Articles    int `json:"a"`
	NotArticles int `json:"n"`
	Skipped     int `json:"s"`
}

type discState struct {
	Queue    []candidateState `json:"queue"`
	Tried    map[string]bool  `json:"tried"`
	Indexes  []string         `json:"indexes"`
	Useful   map[string]bool  `json:"useful,omitempty"`
	Robots   string           `json:"robots"`
	Probes   int              `json:"probes"`
	Total    int              `json:"total"`
	Round    int              `json:"round"`
	Started  time.Time        `json:"started"`
	FromHome bool             `json:"from_home"`
}

type candidateState struct {
	URL, Kind, Origin string
	Prio              int
	Parent            string `json:",omitempty"`
}

type pendingState struct {
	URL           string    `json:"url"`
	Source        string    `json:"source"`
	SourceKind    string    `json:"source_kind"`
	FeedPublished string    `json:"feed_published,omitempty"`
	Anchor        string    `json:"anchor,omitempty"`
	Baseline      bool      `json:"baseline,omitempty"`
	DiscoveredAt  time.Time `json:"discovered_at"`
	PrevSeen      time.Time `json:"prev_seen,omitzero"`
	Challenged    int       `json:"challenged,omitempty"`
	FirstRead     bool      `json:"first_read,omitempty"`
}

func (w *Worker) statePath() string {
	return filepath.Join(w.cfg.StateDir, w.site.Domain+".json")
}

// saveState writes the worker's state atomically. Errors are logged: a
// failed save costs at most what was learned since the last good one.
func (w *Worker) saveState(now time.Time) {
	if w.cfg.StateDir == "" {
		return
	}
	w.lastSave = now
	raw, err := json.Marshal(w.snapshot(now))
	if err == nil {
		err = os.MkdirAll(w.cfg.StateDir, 0o755)
	}
	if err == nil {
		tmp := w.statePath() + ".tmp"
		if err = os.WriteFile(tmp, raw, 0o644); err == nil {
			err = os.Rename(tmp, w.statePath())
		}
	}
	if err != nil {
		slog.Error("save state", "site", w.site.Domain, "err", err)
	}
}

// loadState restores the state saved by an earlier process of this run, if
// any. It reports whether it did.
func (w *Worker) loadState() bool {
	if w.cfg.StateDir == "" {
		return false
	}
	raw, err := os.ReadFile(w.statePath())
	if os.IsNotExist(err) {
		return false
	}
	var st workerState
	if err == nil {
		err = json.Unmarshal(raw, &st)
	}
	if err == nil && st.Version != stateVersion {
		err = fmt.Errorf("state version %d, want %d", st.Version, stateVersion)
	}
	if err == nil && len(st.Sources) == 0 {
		err = fmt.Errorf("no sources in state")
	}
	if err != nil {
		slog.Error("state not loaded, starting fresh", "site", w.site.Domain, "path", w.statePath(), "err", err)
		return false
	}
	w.restore(st)
	slog.Info("state restored", "site", w.site.Domain, "saved", st.Saved.UTC().Format(time.RFC3339),
		"seen", len(w.seen), "sources", len(w.srcs), "queue", len(w.queue), "backlog", len(w.backlog))
	return true
}

func (w *Worker) snapshot(now time.Time) workerState {
	st := workerState{
		Version: stateVersion, Saved: now, Site: w.site.Domain,
		Home: w.home, HomeOK: w.homeOK, Tries: w.tries, Polls: w.polls, Turn: w.turn,
		NewLinks: w.newLinks, Skipped: w.skipped,
		LastPoll: w.lastPoll, PollInterval: w.pollInterval, LastNewLink: w.lastNewLink,
		Classes: w.classes, BestURL: w.bestURL,
		BudgetUsed: w.budget.Used(), CoolUntil: w.budget.CoolingUntil(), Strikes: w.strikes,
		RobotsRead: w.robotsRead, RobotsDelay: w.robotsDelay.Seconds(),
	}
	index := map[*Source]int{}
	for i, s := range w.srcs {
		index[s] = i
		ss := sourceState{Source: *s, Val: s.val, NewD: s.newD, HoursD: s.hoursD, FirstsD: s.firstsD,
			SecondsD: s.secondsD, LeadN: s.leadN, LagN: s.lagN}
		if i >= 64 {
			for k := range s.known {
				ss.Known = append(ss.Known, k)
			}
		}
		st.Sources = append(st.Sources, ss)
	}
	st.Seen = make([]seenState, 0, len(w.seen))
	for k, sg := range w.seen {
		st.Seen = append(st.Seen, seenState{Key: k, Src: index[sg.src], At: sg.at, Baseline: sg.baseline,
			Sources: sg.sources, Counted: sg.counted, Known: w.knownMask(k)})
	}
	st.Learner.Templates = map[string]templateStatsState{}
	for k, t := range w.learn.templates {
		st.Learner.Templates[k] = templateStatsState{t.articles, t.notArticles, t.skipped}
	}
	st.Learner.Titles = w.learn.titles
	if d := w.disc; d != nil {
		ds := &discState{Tried: d.tried, Indexes: d.indexes, Useful: d.useful, Robots: d.robots,
			Probes: d.probes, Total: d.total, Round: d.round, Started: d.started, FromHome: d.fromHome}
		for _, c := range d.queue {
			ds.Queue = append(ds.Queue, candidateState{c.url, c.kind, c.origin, c.prio, c.parent})
		}
		st.Disc = ds
	}
	st.Queue = pendingStates(w.queue)
	st.Backlog = pendingStates(w.backlog)
	st.Articles, st.NoiseQuery, st.Duplicates = w.articles, w.noiseQuery, w.duplicates
	return st
}

// knownMask has bit i set when source i (i < 64) has shown the URL key k.
func (w *Worker) knownMask(k string) uint64 {
	var m uint64
	for i, s := range w.srcs[:min(len(w.srcs), 64)] {
		if s.known[k] {
			m |= 1 << i
		}
	}
	return m
}

func (w *Worker) restore(st workerState) {
	w.home, w.homeOK, w.tries, w.polls, w.turn = st.Home, st.HomeOK, st.Tries, st.Polls, st.Turn
	w.newLinks, w.skipped = st.NewLinks, st.Skipped
	w.lastPoll, w.pollInterval, w.lastNewLink = st.LastPoll, st.PollInterval, st.LastNewLink
	w.bestURL = st.BestURL
	if st.Classes != nil {
		w.classes = st.Classes
	}
	w.strikes = st.Strikes
	w.budget.Restore(st.BudgetUsed, st.CoolUntil)
	w.robotsRead = st.RobotsRead
	w.setRobotsDelay(st.RobotsDelay)

	// all keeps the saved order, which sightings and Known masks index.
	// Section pages are no longer polled (state from before they were
	// dropped): they stay only as the first sighting's source.
	w.srcs = w.srcs[:0]
	all := make([]*Source, 0, len(st.Sources))
	for i, ss := range st.Sources {
		s := ss.Source
		s.val, s.newD, s.hoursD, s.firstsD, s.secondsD = ss.Val, ss.NewD, ss.HoursD, ss.FirstsD, ss.SecondsD
		s.leadN, s.lagN = ss.LeadN, ss.LagN
		s.known = map[string]bool{}
		if i >= 64 {
			for _, k := range ss.Known {
				s.known[k] = true
			}
		}
		all = append(all, &s)
		if s.Kind != "section" {
			w.srcs = append(w.srcs, &s)
		}
	}
	w.homeSrc = w.srcs[0]
	w.seen = make(map[string]*sighting, len(st.Seen))
	for _, sn := range st.Seen {
		src := w.homeSrc
		if sn.Src >= 0 && sn.Src < len(all) {
			src = all[sn.Src]
		}
		w.seen[sn.Key] = &sighting{src: src, at: sn.At, baseline: sn.Baseline, sources: sn.Sources, counted: sn.Counted}
		for i := range min(len(all), 64) {
			if sn.Known&(1<<i) != 0 {
				all[i].known[sn.Key] = true
			}
		}
	}
	w.learn = NewLearner()
	for k, t := range st.Learner.Templates {
		w.learn.templates[k] = &templateStats{t.Articles, t.NotArticles, t.Skipped}
	}
	w.learn.titles = st.Learner.Titles
	if w.disc != nil && st.Disc != nil {
		d := st.Disc
		w.disc = &discovery{tried: d.Tried, indexes: d.Indexes, useful: d.Useful, robots: d.Robots,
			probes: d.Probes, total: d.Total, round: d.Round, started: d.Started, fromHome: d.FromHome}
		if w.disc.tried == nil {
			w.disc.tried = map[string]bool{}
		}
		if w.disc.useful == nil {
			w.disc.useful = map[string]bool{}
		}
		for _, c := range d.Queue {
			w.disc.queue = append(w.disc.queue, candidate{c.URL, c.Kind, c.Origin, c.Prio, c.Parent})
		}
	}
	w.queue = pendings(st.Queue)
	w.backlog = pendings(st.Backlog)
	if st.Articles != nil {
		w.articles = st.Articles
	}
	if st.NoiseQuery != nil {
		w.noiseQuery = st.NoiseQuery
	}
	w.duplicates = st.Duplicates
	// A homepage that answered just before the restart is not a problem:
	// report "starting" until the next poll decides, not "unhealthy: no
	// homepage poll yet", which needs no fault and never logged a warning
	// (several minutes at low rpm: the first polls go to the other sources).
	if st.HomeOK && st.Saved.Sub(st.LastPoll) < restoredHomeFor && time.Since(st.Saved) < restoredHomeFor {
		w.homeProblem = ""
		w.healthState, w.healthReason = HealthStarting, "restored, waiting for the first homepage poll"
	}
	w.restored = true
}

func pendingStates(ps []pending) []pendingState {
	out := make([]pendingState, len(ps))
	for i, p := range ps {
		out[i] = pendingState{p.url, p.source, p.sourceKind, p.feedPublished, p.anchor, p.baseline, p.discoveredAt, p.prevSeen, p.challenged, p.firstRead}
	}
	return out
}

func pendings(ps []pendingState) []pending {
	out := make([]pending, len(ps))
	for i, p := range ps {
		out[i] = pending{url: p.URL, source: p.Source, sourceKind: p.SourceKind, feedPublished: p.FeedPublished,
			anchor: p.Anchor, baseline: p.Baseline, discoveredAt: p.DiscoveredAt, prevSeen: p.PrevSeen, challenged: p.Challenged, firstRead: p.FirstRead}
	}
	return out
}
