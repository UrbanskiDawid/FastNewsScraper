// Package measure holds the rules that turn raw records into the numbers we
// judge the crawler by. The crawler, the report and the dashboards all use
// the same definitions (see METRICS.md).
package measure

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"exa-crawler/internal/page"
	"exa-crawler/internal/sites"
)

// Article classes. Only ClassNew counts as a discovery.
const (
	ClassNew        = "new"        // published at or after the run start
	ClassResurfaced = "resurfaced" // published before the run start: an old article that rotated onto a page after our baseline
	ClassFuture     = "future"     // published more than FutureSlack after we found it: the page's time is wrong
	ClassUnknown    = "unknown"    // no usable publish time: published_at is the fetch time (or only a day / a modified time is known)
	ClassStartup    = "startup"    // already on the homepage at the first poll: reported, never counted
	ClassDuplicate  = "duplicate"  // an article already fetched under another URL (redirect alias, query variant, edited slug): never counted
)

// dayLength is how long a bare date may span: the day plus up to 14 h of
// zone difference when the site's zone is unknown (dates are then read in
// UTC).
const dayLength = 38 * time.Hour

// FutureSlack tolerates small clock differences before a publish time is
// called impossible.
const FutureSlack = 10 * time.Minute

// Publish-time sources beyond the page's own (page.Src*).
const (
	SrcURL     = "url"     // a full timestamp in the URL (eastmoney /news/20261210105145…)
	SrcURLDay  = "url_day" // only a day in the URL (/2026/12/10/, t20261210): day precision
	SrcFetched = "fetched" // fallback: no usable date anywhere, published_at = fetch time
	SrcFeed    = "feed"    // the publish time a feed or sitemap gave for the link (zoned)
)

// rank orders the sources: the first candidate that yields a sane time wins.
// Structured data beats markup beats URL beats free text; a modified time is
// only an upper bound and comes last. The feed's own time for the link comes
// right after the page's structured data.
var rank = []string{page.SrcJSONLD, page.SrcMeta, SrcFeed, page.SrcTimePub, SrcURL, page.SrcTime, page.SrcText, SrcURLDay, page.SrcModified}

// Published is a resolved publish time.
type Published struct {
	At     time.Time // always set (fetch time on fallback)
	Source string    // page.Src*, SrcURL, SrcURLDay or SrcFetched
	Raw    string    // the value as written
	Day    bool      // only the day is known (At is its start, in the site's zone)
	Zoned  bool      // the value carried its own zone
	Zone   string    // when not Zoned: where the zone it was read in came from (Zone* below)
}

// Where the zone of a zoneless time comes from, in order of trust.
const (
	ZonePage   = "page"   // the offset of a zoned time on the same page
	ZoneConfig = "tz"     // tz in sites.yaml
	ZoneLocale = "locale" // the region of og:locale / <html lang>
	ZoneTLD    = "tld"    // the site's country-code TLD
)

// languageCountry gives the country of languages spoken (almost) only in
// one zone, for a locale without a region (<html lang="ko">).
var languageCountry = map[string]string{"ja": "jp", "ko": "kr", "tr": "tr", "id": "id", "th": "th", "vi": "vn",
	"pl": "pl", "he": "il", "el": "gr", "uk": "ua"}

// pickZone decides the zone for zoneless times on a page: the offset the
// page itself uses elsewhere (most common among its zoned dates), else
// the site's configured tz, else the page locale's region, else the TLD.
func pickZone(dates []page.Date, locale string, site sites.Site) (*time.Location, string) {
	count := map[int]int{}
	best, bestN := 0, 0
	for _, d := range dates {
		if t, ok := ParseTime(d.Value); ok {
			_, off := t.Zone()
			if count[off]++; count[off] > bestN {
				best, bestN = off, count[off]
			}
		}
	}
	if bestN > 0 {
		return time.FixedZone(fmt.Sprintf("page%+d", best/60), best), ZonePage
	}
	if loc := site.ConfiguredLocation(); loc != nil {
		return loc, ZoneConfig
	}
	if loc := localeZone(locale); loc != nil {
		return loc, ZoneLocale
	}
	if loc := site.TLDLocation(); loc != nil {
		return loc, ZoneTLD
	}
	return nil, ""
}

// localeZone reads the region of zh_CN / pt-BR / zh-Hans-CN, or a
// single-country language (ko, ja).
func localeZone(locale string) *time.Location {
	parts := strings.FieldsFunc(strings.ToLower(locale), func(r rune) bool { return r == '_' || r == '-' })
	if len(parts) == 0 {
		return nil
	}
	for _, p := range parts[1:] {
		if len(p) == 2 {
			return sites.CountryZone(p)
		}
	}
	if cc := languageCountry[parts[0]]; cc != "" {
		return sites.CountryZone(cc)
	}
	return nil
}

// Real reports whether the time comes from the page or URL, not the fallback.
func (p Published) Real() bool { return p.Source != SrcFetched && p.Source != "" }

// ResolvePublished picks the publish time of an article from the dates on
// its page and its URL. Values without a zone are read in the zone pickZone
// finds (page offset, tz, locale, TLD); without one they are skipped. A candidate later than fetched +
// FutureSlack is wrong (a zone bug: youm7 labels Cairo time "Z") and skipped.
// When nothing is usable, the result is the fetch time with Source
// SrcFetched, and why lists what was tried: the caller logs it.
func ResolvePublished(dates []page.Date, locale, rawURL string, fetched time.Time, site sites.Site) (p Published, why string) {
	loc, zoneFrom := pickZone(dates, locale, site)
	dates = append(append([]page.Date(nil), dates...), urlDates(rawURL)...)
	var rejected []string
	for _, src := range rank {
		for _, d := range dates {
			if d.Source != src {
				continue
			}
			t, zoned, day, ok := parseAny(d.Value, loc)
			switch {
			case !ok:
				if loc == nil && looksZoneless(d.Value) {
					rejected = append(rejected, fmt.Sprintf("%s %q: no zone, and none on the page, in tz, locale or TLD", d.Source, d.Value))
				}
				continue
			case t.Year() < 1995:
				continue
			case !fetched.IsZero() && t.After(fetched.Add(FutureSlack)):
				rejected = append(rejected, fmt.Sprintf("%s %q: after fetch time", d.Source, d.Value))
				continue
			case day && !fetched.IsZero() && t.Add(dayLength).After(fetched):
				// Only a recent day: cannot tell when that day.
				continue
			}
			p := Published{At: t, Source: d.Source, Raw: d.Value, Day: day, Zoned: zoned}
			if !zoned {
				p.Zone = zoneFrom
			}
			if day {
				if r, ok := refineDay(p, dates, loc, zoneFrom, fetched); ok {
					return r, ""
				}
			}
			return p, ""
		}
	}
	why = fmt.Sprintf("%d dates on page", len(dates))
	if len(rejected) > 0 {
		why += "; rejected: " + strings.Join(rejected, "; ")
	}
	return Published{At: fetched, Source: SrcFetched}, why
}

// Modified is a resolved modification time.
type Modified struct {
	At     time.Time
	Raw    string // the value as written
	Source string // where on the page: ModJSONLD, ModMeta or ModTime
	Zone   string // set when the value had no zone: where the zone came from (Zone*)
}

// Where a modification time came from, in the order they are tried.
const (
	ModJSONLD = "jsonld" // schema.org dateModified
	ModMeta   = "meta"   // <meta> article:modified_time, og:updated_time, last-modified, …
	ModTime   = "time"   // <time itemprop="dateModified">
)

var modRank = []string{ModJSONLD, ModMeta, ModTime}

// modOrigin says where on the page a modified date (Source SrcModified) was
// found, from its Key.
func modOrigin(d page.Date) string {
	switch d.Key {
	case page.KeyLDModified:
		return ModJSONLD
	case page.KeyTimeModified:
		return ModTime
	}
	return ModMeta
}

// ResolveModified picks the article's last modification time from the
// modified dates on its page: structured data first (JSON-LD dateModified),
// then <meta>, then <time itemprop="dateModified">, as for the publish
// time. Values without a zone are read in the zone ResolvePublished uses.
// A candidate is skipped when it does not parse, is only a day, is later
// than fetched + FutureSlack (a zone bug: youm7 labels Cairo time "Z") or
// earlier than the publish time − FutureSlack. ok is false when the page
// gives none that holds.
func ResolveModified(dates []page.Date, locale string, fetched time.Time, pub Published, site sites.Site) (m Modified, ok bool) {
	loc, zoneFrom := pickZone(dates, locale, site)
	for _, origin := range modRank {
		for _, d := range dates {
			if d.Source != page.SrcModified || modOrigin(d) != origin {
				continue
			}
			t, zoned, day, parsed := parseAny(d.Value, loc)
			switch {
			case !parsed, day, t.Year() < 1995:
				continue
			case !fetched.IsZero() && t.After(fetched.Add(FutureSlack)):
				continue
			case pub.Real() && !pub.Day && t.Before(pub.At.Add(-FutureSlack)):
				continue
			}
			m = Modified{At: t, Raw: d.Value, Source: origin}
			if !zoned {
				m.Zone = zoneFrom
			}
			return m, true
		}
	}
	return Modified{}, false
}

// refineDay looks for the time of day of a publish day: a page often gives
// the day in its metadata (ce.cn <meta name="publishdate" content="2024-01-15">)
// and the full time only in a lower-ranked place (the byline text
// "2024-01-15 18:22"). The first candidate, in rank order, with a time on
// that same day wins. A modified time never does: it is only an upper bound.
func refineDay(p Published, dates []page.Date, loc *time.Location, zoneFrom string, fetched time.Time) (Published, bool) {
	for _, src := range rank {
		if src == page.SrcModified {
			continue
		}
		for _, d := range dates {
			if d.Source != src {
				continue
			}
			t, zoned, day, ok := parseAny(d.Value, loc)
			if !ok || day || t.Year() < 1995 || !fetched.IsZero() && t.After(fetched.Add(FutureSlack)) {
				continue
			}
			if !sameDay(t.In(p.At.Location()), p.At) {
				continue
			}
			r := Published{At: t, Source: d.Source, Raw: d.Value, Zoned: zoned}
			if !zoned {
				r.Zone = zoneFrom
			}
			return r, true
		}
	}
	return Published{}, false
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

var (
	zonedLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05Z0700", "2006-01-02T15:04Z07:00",
		"2006-01-02T15:04:05.999999999Z0700", "2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05 Z0700",
		"2006-01-02 15:04:05 -0700 MST", time.RFC1123Z, time.RFC1123, time.RFC822Z, time.RFC850,
		"Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST"}
	localLayouts = []string{"2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999",
		"2006-01-02T15:04", "2006-01-02 15:04", "2006/01/02 15:04:05", "2006/01/02 15:04", "2006.01.02 15:04:05", "2006.01.02 15:04"}
	dayLayouts = []string{"2006-01-02", "2006/01/02", "2006.01.02"}
)

// ParseTime accepts ISO 8601 / RFC 1123 with a zone only.
func ParseTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, l := range zonedLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// parseAny reads a zoned time; else a zoneless one in loc (also
// "2026年12月10日 16:30"); else a bare day in loc. Unix seconds and
// milliseconds are accepted too.
func parseAny(s string, loc *time.Location) (t time.Time, zoned, day, ok bool) {
	s = strings.TrimSpace(s)
	if t, ok := ParseTime(s); ok {
		return t, true, false, true
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && len(s) >= 10 && len(s) <= 13 {
		if len(s) == 13 {
			return time.UnixMilli(n), true, false, true
		}
		return time.Unix(n, 0), true, false, true
	}
	if t, zoned, ok := parseEnglish(s, loc); ok {
		return t, zoned, false, true
	}
	if loc == nil {
		for _, l := range dayLayouts {
			if t, err := time.Parse(l, s); err == nil {
				return t, false, true, true // a bare day: dayLength covers the unknown zone
			}
		}
		return time.Time{}, false, false, false
	}
	if m := page.TextDate.FindStringSubmatch(s); m != nil && len(m[0]) >= len(s)-1 {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		h, _ := strconv.Atoi(m[4])
		mi, _ := strconv.Atoi(m[5])
		sec, _ := strconv.Atoi(m[6])
		if valid(y, mo, d, h, mi, sec) {
			return time.Date(y, time.Month(mo), d, h, mi, sec, 0, loc), false, false, true
		}
	}
	for _, l := range localLayouts {
		if t, err := time.ParseInLocation(l, s, loc); err == nil {
			return t, false, false, true
		}
	}
	for _, l := range dayLayouts {
		if t, err := time.ParseInLocation(l, s, loc); err == nil {
			return t, false, true, true
		}
	}
	return time.Time{}, false, false, false
}

func looksZoneless(s string) bool {
	return page.TextDate.MatchString(s) || (page.TextDateEN.MatchString(s) && page.TextDateEN.FindStringSubmatch(s)[10] == "")
}

// zoneAbbr gives the offset (hours) of common zone abbreviations. Ambiguous
// ones (IST: India/Ireland/Israel; CST: US Central/China) are first checked
// against the site's zone, which knows its own abbreviations; this table is
// the fallback.
var zoneAbbr = map[string]float64{
	"UTC": 0, "GMT": 0, "Z": 0, "WET": 0, "BST": 1, "IST": 5.5, "CET": 1, "CEST": 2, "EET": 2, "EEST": 3,
	"MSK": 3, "TRT": 3, "PKT": 5, "WIB": 7, "ICT": 7, "SGT": 8, "HKT": 8, "AWST": 8, "PHT": 8, "JST": 9, "KST": 9,
	"AEST": 10, "AEDT": 11, "NZST": 12, "NZDT": 13, "EST": -5, "EDT": -4, "CST": -6, "CDT": -5, "MST": -7,
	"MDT": -6, "PST": -8, "PDT": -7, "AKST": -9, "HST": -10, "BRT": -3, "ART": -3, "CLT": -4, "CLST": -3,
	"COT": -5, "PET": -5, "SAST": 2, "WAT": 1, "EAT": 3, "GST": 4,
}

var gmtOffset = regexp.MustCompile(`^(?:GMT|UTC)([+-])(\d{1,2})(?::?(\d{2}))?$`)

// parseEnglish reads "Dec 10, 2026, 12:01 IST" (page.TextDateEN). Without a
// zone it is read in loc (zoned false); with an unknown one, it fails.
func parseEnglish(s string, loc *time.Location) (time.Time, bool, bool) {
	m := page.TextDateEN.FindStringSubmatch(s)
	if m == nil || len(strings.TrimSpace(m[0])) < len(s)-1 {
		return time.Time{}, false, false
	}
	mon, day, year := m[1], m[2], m[3]
	if mon == "" {
		mon, day, year = m[5], m[4], m[6]
	}
	y, _ := strconv.Atoi(year)
	d, _ := strconv.Atoi(day)
	h, _ := strconv.Atoi(m[7])
	mi, _ := strconv.Atoi(m[8])
	mo := months[strings.ToLower(mon)[:3]]
	if ap := strings.ToLower(strings.ReplaceAll(m[9], ".", "")); ap != "" {
		if h < 1 || h > 12 {
			return time.Time{}, false, false
		}
		h %= 12
		if ap == "pm" {
			h += 12
		}
	}
	if !valid(y, mo, d, h, mi, 0) {
		return time.Time{}, false, false
	}
	abbr := strings.ToUpper(m[10])
	if abbr == "" {
		if loc == nil {
			return time.Time{}, false, false
		}
		return time.Date(y, time.Month(mo), d, h, mi, 0, 0, loc), false, true
	}
	if g := gmtOffset.FindStringSubmatch(abbr); g != nil {
		oh, _ := strconv.Atoi(g[2])
		om, _ := strconv.Atoi(g[3])
		off := oh*3600 + om*60
		if g[1] == "-" {
			off = -off
		}
		return time.Date(y, time.Month(mo), d, h, mi, 0, 0, time.FixedZone(abbr, off)), true, true
	}
	if loc != nil {
		if t := time.Date(y, time.Month(mo), d, h, mi, 0, 0, loc); zoneName(t) == abbr {
			return t, true, true // the site's zone uses this abbreviation: it settles IST / CST
		}
	}
	if hrs, ok := zoneAbbr[abbr]; ok {
		return time.Date(y, time.Month(mo), d, h, mi, 0, 0, time.FixedZone(abbr, int(hrs*3600))), true, true
	}
	return time.Time{}, false, false
}

func zoneName(t time.Time) string { n, _ := t.Zone(); return n }

func valid(y, mo, d, h, mi, s int) bool {
	return y >= 1995 && y <= 2100 && mo >= 1 && mo <= 12 && d >= 1 && d <= 31 && h <= 23 && mi <= 59 && s <= 59
}

var (
	urlStamp = regexp.MustCompile(`(?:^|\D)(20\d\d)(\d\d)(\d\d)(\d\d)(\d\d)(\d\d)`)
	urlDay   = []*regexp.Regexp{
		regexp.MustCompile(`/(20\d\d)/(\d{1,2})/(\d{1,2})(?:/|$)`),
		regexp.MustCompile(`/(20\d\d)-(\d{1,2})-(\d{1,2})(?:/|$|-)`),
		regexp.MustCompile(`(?:^|\D)(20\d\d)(\d\d)(\d\d)`),
	}
	urlDayMonthName = regexp.MustCompile(`/(20\d\d)/([A-Za-z]{3})/(\d{1,2})(?:/|$)`)
)

var months = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}

// urlDates finds dates in an article URL: a full yyyymmddhhmmss stamp
// (SrcURL), else a day (SrcURLDay).
func urlDates(rawURL string) []page.Date {
	path := rawURL
	if i := strings.Index(path, "://"); i >= 0 {
		if j := strings.Index(path[i+3:], "/"); j >= 0 {
			path = path[i+3+j:]
		}
	}
	var out []page.Date
	for _, m := range urlStamp.FindAllStringSubmatch(path, -1) {
		n := make([]int, 6)
		for i := range n {
			n[i], _ = strconv.Atoi(m[i+1])
		}
		if valid(n[0], n[1], n[2], n[3], n[4], n[5]) {
			out = append(out, page.Date{Source: SrcURL, Key: "url", Value: fmt.Sprintf("%04d-%02d-%02d %02d:%02d:%02d", n[0], n[1], n[2], n[3], n[4], n[5])})
		}
	}
	day := func(y, mo, d int) {
		if valid(y, mo, d, 0, 0, 0) {
			out = append(out, page.Date{Source: SrcURLDay, Key: "url", Value: fmt.Sprintf("%04d-%02d-%02d", y, mo, d)})
		}
	}
	if m := urlDayMonthName.FindStringSubmatch(path); m != nil {
		y, _ := strconv.Atoi(m[1])
		d, _ := strconv.Atoi(m[3])
		day(y, months[strings.ToLower(m[2])], d)
	}
	for _, re := range urlDay {
		if m := re.FindStringSubmatch(path); m != nil {
			y, _ := strconv.Atoi(m[1])
			mo, _ := strconv.Atoi(m[2])
			d, _ := strconv.Atoi(m[3])
			day(y, mo, d)
		}
	}
	return out
}

// Classify sorts an article by its resolved publish time. delay (discovered
// − published) is set for ClassNew only. Only a real, minute-precise publish
// time can make an article new: a fallback, a bare day or a modified time
// can only show that it is old.
func Classify(p Published, discovered, runStart time.Time) (class string, delay time.Duration) {
	switch {
	case !p.Real():
		return ClassUnknown, 0
	case p.Day:
		if !p.At.Add(dayLength).After(runStart) {
			return ClassResurfaced, 0
		}
		return ClassUnknown, 0
	case p.At.After(discovered.Add(FutureSlack)):
		return ClassFuture, 0
	case p.At.Before(runStart):
		return ClassResurfaced, 0
	case p.Source == page.SrcModified:
		return ClassUnknown, 0 // modified after the start says nothing about when it was published
	default:
		return ClassNew, discovered.Sub(p.At)
	}
}

// URLDated reports whether an article URL carries its publish day.
func URLDated(rawURL string) bool { return len(urlDates(rawURL)) > 0 }

// LateAfter: a new article found more than this after its publish time is
// late (Record.Late): every source we watch showed it late, or the one that
// showed it was missed while it was up.
const LateAfter = 30 * time.Minute
