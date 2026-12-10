package page

import (
	"strings"
	"testing"
)

const para1 = "The council voted on Tuesday to approve the new budget, ending weeks of debate over spending on roads and schools."
const para2 = "Opponents said the plan would raise taxes for most residents, while supporters argued it was long overdue for the city."

func TestMainText(t *testing.T) {
	tests := []struct {
		name, html string
		want       []string // paragraphs that must be there, in order
		not        []string // text that must not be there
	}{
		{"paragraphs win over chrome",
			`<html><body><nav><a href="/">Home</a> <a href="/world">World news section link</a></nav>
			<header class="site-header">Breaking: subscribe to our newsletter today for updates</header>
			<div class="story-body"><h1>Budget passes</h1><p>` + para1 + `</p><p>` + para2 + `</p></div>
			<div class="related-articles"><p><a href="/x">A related story you might like to read next time</a></p></div>
			<footer>Copyright 2026 The Example Times, all rights reserved worldwide.</footer></body></html>`,
			[]string{para1, para2}, []string{"subscribe", "Copyright", "related story"}},
		{"itemprop articleBody is the container",
			`<html><body><div class="teasers"><p>` + strings.Repeat("Teaser text that is long enough to score well. ", 6) + `</p></div>
			<div itemprop="articleBody"><p>` + para1 + `</p><p>` + para2 + `</p></div></body></html>`,
			[]string{para1, para2}, []string{"Teaser"}},
		{"link-dense blocks dropped",
			`<html><body><article><p>` + para1 + `</p><p><a href="/a">Read more about the council and its long history here</a></p><p>` + para2 + `</p></article></body></html>`,
			[]string{para1, para2}, []string{"Read more"}},
		{"text in a script only (client-rendered page)",
			`<html><body><div id="app"></div><script>window.state={"content_elements":[{"content":"` + para1 + `","type":"text"},{"content":"https://img.example.com/a.jpg","type":"image"},{"content":"` + para2 + `","type":"text"}]}</script></body></html>`,
			[]string{para1, para2}, []string{"img.example.com"}},
		{"JSON-LD articleBody",
			`<html><head><script type="application/ld+json">{"@type":"NewsArticle","articleBody":"` + para1 + ` ` + para2 + `"}</script></head><body><div id="root"></div></body></html>`,
			[]string{para1}, nil},
		{"CJK paragraphs",
			`<html><body><div class="article-content"><p>大陸國防部8日下午例行性針對近期涉軍問題發布消息，其中涉及解放軍攻台議題，引來大陸網友熱議。</p><p>民進黨下午舉行中執會，立委會前受訪時指出，他對相關說法持保留態度，並認為仍有討論空間。</p></div></body></html>`,
			[]string{"大陸國防部8日下午", "民進黨下午舉行中執會"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := MainText([]byte(tt.html), "text/html; charset=utf-8")
			at := 0
			for _, w := range tt.want {
				i := strings.Index(got[at:], w)
				if i < 0 {
					t.Fatalf("missing %q (in order) in:\n%s", w, got)
				}
				at += i + len(w)
			}
			for _, n := range tt.not {
				if strings.Contains(got, n) {
					t.Errorf("should not contain %q:\n%s", n, got)
				}
			}
		})
	}
}

func TestMainTextListingIsEmpty(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<html><body><ul>`)
	for range 20 {
		b.WriteString(`<li><a href="/story">A headline that links to a story on another page</a></li>`)
	}
	b.WriteString(`</ul></body></html>`)
	if got := MainText([]byte(b.String()), "text/html"); got != "" {
		t.Errorf("listing page gave text:\n%s", got)
	}
}
