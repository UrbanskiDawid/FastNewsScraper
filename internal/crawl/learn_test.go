package crawl

import (
	"fmt"
	"testing"

	"exa-crawler/internal/page"
)

func quotePage(i int) (string, page.Article) {
	u := fmt.Sprintf("https://quote.eastmoney.com/unify/r/0.%06d", i)
	return u, page.Article{Title: fmt.Sprintf("股票%d(%06d)_最新价格_行情_走势图—东方财富网", i, i)}
}

func TestLearnerBlocksNonArticleTemplate(t *testing.T) {
	l := NewLearner()
	for i := range BlockAfter {
		u, a := quotePage(i)
		if l.Skip(u, "股票") {
			t.Fatalf("skipped link %d before learning", i)
		}
		if k, props := l.Classify(u, a, page.Evidence{Anchor: "股票"}); k != page.KindNotArticle {
			t.Fatalf("quote page judged %s %v", k, props)
		}
	}
	u, _ := quotePage(99)
	if !l.Skip(u, "股票") {
		t.Fatal("template should be blocked")
	}
	if l.Skip(u, "中银香港上调港元最优惠贷款利率至5.125%") {
		t.Fatal("a link shown with a headline is always fetched")
	}
	if l.Skip("https://finance.eastmoney.com/a/202612103952281744.html", "x") {
		t.Fatal("other templates are not blocked")
	}
	if l.BlockedTemplates() != 1 {
		t.Fatalf("BlockedTemplates = %d", l.BlockedTemplates())
	}
}

func TestLearnerProbesAndUnblocks(t *testing.T) {
	l := NewLearner()
	for i := range BlockAfter {
		u, a := quotePage(i)
		l.Classify(u, a, page.Evidence{})
	}
	probed := -1
	for i := range ProbeEvery {
		u, _ := quotePage(100 + i)
		if !l.Skip(u, "") {
			probed = i
			break
		}
	}
	if probed != ProbeEvery-1 {
		t.Fatalf("probe after %d skips, want %d", probed+1, ProbeEvery)
	}
	// The probe turns out to be an article: the template is unblocked.
	u, _ := quotePage(200)
	l.Classify(u, page.Article{LDTypes: []string{"NewsArticle"}}, page.Evidence{})
	if l.Skip(u, "") || l.BlockedTemplates() != 0 {
		t.Fatal("an article should unblock the template")
	}
}
