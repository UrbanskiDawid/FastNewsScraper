package page

import (
	"net/url"
	"testing"
)

// Cases from the recorded homepages of the sites in sites.yaml.
func TestLooksLikeArticle(t *testing.T) {
	yes := []string{
		"https://www.bbc.com/news/articles/c39m1gwwdlgo",
		"https://www.bbc.com/sport/football/articles/cq8e083wdly0o",
		"https://www.bbc.com/culture/article/20261209-dune-part-three-review",
		"https://www.elmundo.es/como/2026/12/10/6b198148fdddff71518b45ac.html",
		"https://www.mediapart.fr/journal/france/081226/bollore-la-resistance-s-organise",
		"https://www.zaobao.com.sg/news/china/story20261210-10133571",
		"https://udn.com/news/story/6656/9931964",
		"https://www.hurriyet.com.tr/gundem/dogu-buz-kesti-43408494",
		"https://www.ce.cn/xwzx/gnsz/gdxw/202612/t20261210_3326151.shtml",
		"https://www.cnnbrasil.com.br/politica/o-grande-debate-stf-sera-capaz-de-julgar-eventuais-crimes-de-ministros/",
		"https://www.hoodline.com/2026/12/procare-adds-garland-site-to-its-texas-clinic-network/",
		"http://www1.youm7.com/News.asp?NewsID=121354", // id in the query (old youm7)
		"https://example.com/view.php?article_id=88213",
	}
	no := []string{
		"https://www.bbc.com/",
		"https://www.bbc.com/news",
		"https://www.bbc.com/business/technology-of-business",
		"https://www.bbc.com/audio/play/p0prl521",
		"https://www.bbc.com/c39m1gwwdlgo", // top level: not below a section
		"https://quote.eastmoney.com/center/gridlist2.html",
		"https://topic.eastmoney.com/detail/MG10YTCCYQ.html",
		"https://www.example.com/account/ProcessLogout",
		"https://www.bbc.com/news/articles/c39m1gwwdlgo.jpg",
		"https://example.com/list.php?id=123456",       // bare id: listings use it too
		"https://example.com/News.asp?NewsID=12",       // too short for an article id
		"https://example.com/News.asp?NewsID=abc12345", // not all digits
		"https://example.com/?NewsID=121354",           // the homepage
	}
	for _, s := range yes {
		u, _ := url.Parse(s)
		if !LooksLikeArticle(u) {
			t.Errorf("want article: %s", s)
		}
	}
	for _, s := range no {
		u, _ := url.Parse(s)
		if LooksLikeArticle(u) {
			t.Errorf("want not article: %s", s)
		}
	}
}

func TestLinksText(t *testing.T) {
	body := `<a href="/a/1.html"><img src="x.jpg" alt="Teaser"></a>
		<a href="/a/1.html">  The full   headline of the story </a>
		<a href="/b">Label<script>var x = "not text";</script></a>
		<a href="/c">unclosed <a href="/d">next</a>`
	got := map[string]string{}
	for _, l := range LinksText("https://example.com/", []byte(body), "text/html") {
		got[l.URL] = l.Text
	}
	want := map[string]string{
		"https://example.com/a/1.html": "The full headline of the story",
		"https://example.com/b":        "Label",
		"https://example.com/c":        "unclosed",
		"https://example.com/d":        "next",
	}
	for u, w := range want {
		if got[u] != w {
			t.Errorf("%s: got %q, want %q", u, got[u], w)
		}
	}
}
