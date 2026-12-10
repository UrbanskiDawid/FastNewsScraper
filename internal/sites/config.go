// Package sites loads the site list (sites.yaml) and watches it for changes.
package sites

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"time"
	_ "time/tzdata" // zones without relying on the image's tzdata

	"gopkg.in/yaml.v3"
)

// Site is one entry of sites.yaml.
type Site struct {
	Domain string `yaml:"domain" json:"domain"` // registrable domain; covers all subdomains
	RPM    int    `yaml:"rpm" json:"rpm"`       // steady-state max requests/minute
	P10    int    `yaml:"p10" json:"p10"`       // expected publish volume, articles/hour (optional)
	P90    int    `yaml:"p90" json:"p90"`       // expected publish volume, articles/hour (optional)
	// CrawlDelay (seconds, optional) is a minimum gap between requests to
	// the site in every phase, setup included: for sites that block bursts
	// (zaobao: robots.txt Crawl-delay: 10).
	CrawlDelay float64 `yaml:"crawl_delay,omitempty" json:"crawl_delay,omitempty"`
	// TZ (IANA name, optional) overrides the zone read from the page for
	// times the site writes without one (eastmoney: no zone, and
	// <html lang="en">). See measure.ResolvePublished for the full order.
	TZ string `yaml:"tz,omitempty" json:"tz,omitempty"`
}

// countryZones maps a country code (ISO 3166 or ccTLD) to one zone, the
// capital's: enough to read a zoneless publish time to within the hour.
var countryZones = map[string]string{
	"cn": "Asia/Shanghai", "sg": "Asia/Singapore", "tw": "Asia/Taipei", "hk": "Asia/Hong_Kong",
	"jp": "Asia/Tokyo", "kr": "Asia/Seoul", "in": "Asia/Kolkata", "id": "Asia/Jakarta",
	"th": "Asia/Bangkok", "vn": "Asia/Ho_Chi_Minh", "my": "Asia/Kuala_Lumpur", "ph": "Asia/Manila",
	"tr": "Europe/Istanbul", "eg": "Africa/Cairo", "sa": "Asia/Riyadh", "ae": "Asia/Dubai", "il": "Asia/Jerusalem",
	"es": "Europe/Madrid", "fr": "Europe/Paris", "de": "Europe/Berlin", "it": "Europe/Rome",
	"uk": "Europe/London", "gb": "Europe/London", "ie": "Europe/Dublin", "pl": "Europe/Warsaw",
	"nl": "Europe/Amsterdam", "pt": "Europe/Lisbon", "gr": "Europe/Athens", "ru": "Europe/Moscow", "ua": "Europe/Kyiv",
	"cl": "America/Santiago", "br": "America/Sao_Paulo", "ar": "America/Argentina/Buenos_Aires",
	"mx": "America/Mexico_City", "co": "America/Bogota", "pe": "America/Lima",
	"za": "Africa/Johannesburg", "ng": "Africa/Lagos", "ke": "Africa/Nairobi", "au": "Australia/Sydney", "nz": "Pacific/Auckland",
}

// CountryZone is the zone of a country code (ISO 3166 or ccTLD, any case),
// or nil when unknown.
func CountryZone(cc string) *time.Location {
	name := countryZones[strings.ToLower(cc)]
	if name == "" {
		return nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil
	}
	return loc
}

// ConfiguredLocation is the zone set with tz in sites.yaml, or nil.
func (s Site) ConfiguredLocation() *time.Location {
	if s.TZ == "" {
		return nil
	}
	loc, err := time.LoadLocation(s.TZ)
	if err != nil {
		return nil
	}
	return loc
}

// TLDLocation guesses the site's zone from its country-code TLD, or nil
// (.com, .org, …).
func (s Site) TLDLocation() *time.Location {
	return CountryZone(s.Domain[strings.LastIndex(s.Domain, ".")+1:])
}

type file struct {
	Sites []Site `yaml:"sites"`
}

// Config is a parsed, validated sites.yaml.
type Config struct {
	Sites []Site
}

// Load reads and validates the config at path.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(raw)
}

// Parse validates raw YAML. Domains are normalised (lower case, no scheme,
// no "www.", no trailing dot or slash). Duplicates and rpm <= 0 are errors:
// a bad edit must never silently drop or zero a site's budget.
func Parse(raw []byte) (*Config, error) {
	var f file
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true) // typos like "rmp:" fail loudly
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("parse sites.yaml: %w", err)
	}
	seen := make(map[string]bool, len(f.Sites))
	for i := range f.Sites {
		s := &f.Sites[i]
		s.Domain = NormalizeDomain(s.Domain)
		switch {
		case s.Domain == "":
			return nil, fmt.Errorf("sites[%d]: empty domain", i)
		case strings.ContainsAny(s.Domain, "/ :"):
			return nil, fmt.Errorf("sites[%d]: invalid domain %q", i, s.Domain)
		case seen[s.Domain]:
			return nil, fmt.Errorf("sites[%d]: duplicate domain %q", i, s.Domain)
		case s.RPM <= 0:
			return nil, fmt.Errorf("sites[%d] %s: rpm must be > 0, got %d", i, s.Domain, s.RPM)
		case s.P10 < 0 || s.P90 < 0 || (s.P90 > 0 && s.P10 > s.P90):
			return nil, fmt.Errorf("sites[%d] %s: invalid p10/p90 %d/%d", i, s.Domain, s.P10, s.P90)
		case s.TZ != "" && !validTZ(s.TZ):
			return nil, fmt.Errorf("sites[%d] %s: unknown tz %q (want an IANA name like Asia/Shanghai)", i, s.Domain, s.TZ)
		case s.CrawlDelay < 0 || s.CrawlDelay > 600:
			return nil, fmt.Errorf("sites[%d] %s: crawl_delay must be 0-600 seconds, got %g", i, s.Domain, s.CrawlDelay)
		}
		seen[s.Domain] = true
	}
	return &Config{Sites: f.Sites}, nil
}

func validTZ(name string) bool {
	_, err := time.LoadLocation(name)
	return err == nil
}

// NormalizeDomain turns "https://www.BBC.com/" into "bbc.com".
func NormalizeDomain(d string) string {
	d = strings.ToLower(strings.TrimSpace(d))
	d = strings.TrimPrefix(d, "https://")
	d = strings.TrimPrefix(d, "http://")
	d = strings.TrimSuffix(d, "/")
	d = strings.TrimSuffix(d, ".")
	return strings.TrimPrefix(d, "www.")
}
