package fetch

import (
	"net/http"
	"testing"
	"time"
)

func TestChallenge(t *testing.T) {
	resp := func(status int, h http.Header, body string) *Response {
		if h == nil {
			h = http.Header{}
		}
		return &Response{Status: status, Header: h, Body: []byte(body)}
	}
	waf := `<script>window.awsWafCookieDomainList = []; window.gokuProps = {}</script>`
	for name, c := range map[string]struct {
		r    *Response
		home bool
		want bool
	}{
		"zaobao 202 waf page":      {resp(202, nil, waf), false, true},
		"429":                      {resp(429, nil, ""), false, true},
		"503":                      {resp(503, nil, ""), false, true},
		"cloudflare header":        {resp(403, http.Header{"Cf-Mitigated": {"challenge"}}, ""), false, true},
		"aws waf header":           {resp(202, http.Header{"X-Amzn-Waf-Action": {"challenge"}}, ""), false, true},
		"403 on homepage":          {resp(403, nil, "forbidden"), true, true},
		"403 article, no marker":   {resp(403, nil, "paywall"), false, false},
		"200":                      {resp(200, nil, "captcha mentioned in an article"), true, false},
		"404":                      {resp(404, nil, ""), true, false},
		"418 article (sina video)": {resp(418, nil, ""), false, false},
	} {
		if _, got := Challenge(c.r, c.home); got != c.want {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	r := &Response{Header: http.Header{"Retry-After": {"120"}}}
	if d := RetryAfter(r, now); d != 2*time.Minute {
		t.Errorf("seconds: %v", d)
	}
	r.Header.Set("Retry-After", now.Add(5*time.Minute).Format(time.RFC1123))
	if d := RetryAfter(r, now); d != 5*time.Minute {
		t.Errorf("date: %v", d)
	}
	if d := RetryAfter(&Response{Header: http.Header{}}, now); d != 0 {
		t.Errorf("absent: %v", d)
	}
}

func TestBudgetCrawlDelayAndCoolOff(t *testing.T) {
	now := time.Now()
	b := NewBudget("x", 60, now.Add(time.Hour)) // setup: 1s spacing
	b.last = now
	if at := b.earliest(now); at.Sub(now) != time.Second {
		t.Fatalf("setup spacing: %v", at.Sub(now))
	}
	b.SetCrawlDelay(10 * time.Second)
	if at := b.earliest(now); at.Sub(now) != 10*time.Second {
		t.Fatalf("crawl delay in setup: %v", at.Sub(now))
	}
	b.CoolOff(now.Add(time.Minute))
	if at := b.earliest(now); at.Sub(now) != time.Minute {
		t.Fatalf("cool-off: %v", at.Sub(now))
	}
}
