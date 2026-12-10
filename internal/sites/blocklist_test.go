package sites

import (
	"os"
	"testing"
)

func TestBlocklist(t *testing.T) {
	b, err := ParseBlocklist([]byte(`
# comment
quote.eastmoney.com/*
*://fund.eastmoney.com/??????.html*
https://example.com/only-https/*
`))
	if err != nil {
		t.Fatal(err)
	}
	if b.Len() != 3 {
		t.Fatalf("len %d", b.Len())
	}
	for url, want := range map[string]bool{
		"https://quote.eastmoney.com/unify/r/0.000536":            true,
		"http://quote.eastmoney.com/changes/stocks/sh600243.html": true,
		"https://quote.eastmoney.com.evil.com/x":                  false, // the host must end where the pattern says
		"http://fund.eastmoney.com/000001.html?spm=100015.lw.2":   true,
		"https://fund.eastmoney.com/a/202612093950452953.html":    false,
		"https://finance.eastmoney.com/a/202401302976481293.html": false,
		"https://example.com/only-https/a":                        true,
		"http://example.com/only-https/a":                         false,
		"https://www.bbc.com/news/articles/c39m1gwwdlgo":          false,
	} {
		if got := b.Blocked(url); got != want {
			t.Errorf("Blocked(%s) = %v, want %v", url, got, want)
		}
	}
	var none *Blocklist
	if none.Blocked("https://quote.eastmoney.com/x") {
		t.Error("nil blocklist blocks")
	}
	if _, err := ParseBlocklist([]byte("a b\n")); err == nil {
		t.Error("pattern with a space accepted")
	}
}

// The shipped file must parse, and must not block real articles.
func TestShippedBlocklist(t *testing.T) {
	raw, err := os.ReadFile("../../blocklist.txt")
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseBlocklist(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{
		"https://finance.eastmoney.com/a/202612103952183534.html",
		"https://stock.eastmoney.com/a/202612093951131456.html",
		"https://fund.eastmoney.com/a/202612093950452953.html",
		"https://caifuhao.eastmoney.com/news/20261124164718054777540",
	} {
		if b.Blocked(u) {
			t.Errorf("article blocked: %s", u)
		}
	}
	for _, u := range []string{
		"https://quote.eastmoney.com/unify/r/0.300750",
		"https://quote.eastmoney.com/changes/stocks/sz300750.html",
		"http://acttg.eastmoney.com/pub/web_app_dcsy_tsfw_01_01_01_1",
		"https://i.eastmoney.com/1025625214480390",
		"http://guba.eastmoney.com/list,300059.html",
		"http://fund.eastmoney.com/000001.html?spm=100015.lw.2",
		"https://data.eastmoney.com/stockdata/603345.html",
	} {
		if !b.Blocked(u) {
			t.Errorf("not blocked: %s", u)
		}
	}
}
