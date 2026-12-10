package fetch

import (
	"bytes"
	"strconv"
	"strings"
	"time"
)

// challengeMarkers are found in the small interstitial pages bot walls
// serve instead of content (AWS WAF, Cloudflare, generic captchas).
var challengeMarkers = [][]byte{
	[]byte("awsWafCookieDomainList"), []byte("gokuProps"), // AWS WAF (zaobao)
	[]byte("challenge-platform"), []byte("cf-chl-"), []byte("Just a moment..."), // Cloudflare
	[]byte("captcha"),
}

// Challenge reports whether r is the site pushing back: rate limited,
// overloaded, or a bot-wall challenge instead of the page. why says which.
//
// Always a challenge: 429, 503, a Cloudflare "cf-mitigated: challenge" or an
// AWS WAF "x-amzn-waf-action" header. A 202 or 403 is one when its (small)
// body carries a challenge marker, or when home is set: a homepage never
// legitimately answers 202 or 403.
func Challenge(r *Response, home bool) (why string, ok bool) {
	switch {
	case r == nil:
		return "", false
	case r.Status == 429 || r.Status == 503:
		return "status " + strconv.Itoa(r.Status), true
	case strings.EqualFold(r.Header.Get("Cf-Mitigated"), "challenge"):
		return "cloudflare challenge", true
	case r.Header.Get("X-Amzn-Waf-Action") != "":
		return "aws waf " + r.Header.Get("X-Amzn-Waf-Action"), true
	case r.Status != 202 && r.Status != 403:
		return "", false
	}
	if len(r.Body) < 64<<10 {
		for _, m := range challengeMarkers {
			if bytes.Contains(r.Body, m) {
				return "status " + strconv.Itoa(r.Status) + " challenge page", true
			}
		}
	}
	if home {
		return "status " + strconv.Itoa(r.Status) + " on homepage", true
	}
	return "", false
}

// RetryAfter reads a Retry-After header (seconds or HTTP date); 0 if absent.
func RetryAfter(r *Response, now time.Time) time.Duration {
	if r == nil {
		return 0
	}
	v := strings.TrimSpace(r.Header.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if s, err := strconv.Atoi(v); err == nil && s > 0 {
		return time.Duration(s) * time.Second
	}
	if t, err := time.Parse(time.RFC1123, v); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}
