package page

import (
	"slices"
	"testing"
)

func TestHeadline(t *testing.T) {
	yes := []string{
		"中银香港上调港元最优惠贷款利率至5.125%",
		"Dune: Part Three review sparks debate",
		"Piper Sandler将Adobe目标价从250美元下调",
		"Kemendikdasmen siap revitalisasi 100 ribu sekolah",
	}
	no := []string{"", "行情数据", "法国CAC40", "股价 18.54元 市值 2933亿", "Governo Lula", "más Nacional >", "飞天诚信(300386)", "300386 600198 000001"}
	for _, s := range yes {
		if !Headline(s) {
			t.Errorf("want headline: %q (score %d)", s, headlineScore(s))
		}
	}
	for _, s := range no {
		if Headline(s) {
			t.Errorf("want no headline: %q (score %d)", s, headlineScore(s))
		}
	}
}

func TestTitleHeadline(t *testing.T) {
	shared := func(p string) bool { return p == "La Red de Prensa Más Grande de Chile" || p == "东方财富网" }
	for title, want := range map[string]string{
		"中银香港上调港元最优惠贷款利率至5.125% _ 东方财富网":                     "中银香港上调港元最优惠贷款利率至5.125%",
		"飞天诚信(300386)_最新价格_行情_走势图—东方财富网":                     "飞天诚信(300386)",
		"BioBioChile - La Red de Prensa Más Grande de Chile": "BioBioChile",
		"Liga Italia | Sepakbola - ANTARA News":              "Liga Italia",
		"Bollore: la résistance s’organise | Mediapart":      "Bollore: la résistance s’organise",
	} {
		if got := TitleHeadline(title, shared); got != want {
			t.Errorf("TitleHeadline(%q) = %q, want %q", title, got, want)
		}
	}
}

func TestSharedParts(t *testing.T) {
	var s SharedParts
	for _, title := range []string{"A story _ 东方财富网", "Another story _ 东方财富网", "Third one _ 东方财富网"} {
		s.Add(title, "")
	}
	if !s.Shared("东方财富网") || s.Shared("A story") {
		t.Fatal("site name should be shared, a headline not")
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		html string
		ev   Evidence
		want Kind
	}{
		{"declared: JSON-LD NewsArticle, og:type website", `<html><head><title>Dirut Bulog sidak dua pasar - ANTARA News</title>
			<meta property="og:type" content="website">
			<script type="application/ld+json">{"@context":"https://schema.org","@type":"NewsArticle","headline":"x"}</script></head><body></body></html>`,
			Evidence{}, KindArticle},
		{"declared: video", `<html><head><title>Watch</title><meta property="og:type" content="video.other"></head></html>`,
			Evidence{}, KindArticle},
		{"no metadata news flash: headline title and link, dated URL", `<html><head><title>中银香港上调港元最优惠贷款利率至5.125% _ 东方财富网</title></head>
			<body><div>香港汇丰银行今日宣布上调港元最优惠利率。</div></body></html>`,
			Evidence{Anchor: "中银香港上调港元最优惠贷款利率至5.125%", URLDated: true}, KindArticle},
		{"byline date under the h1", `<html><head><title>Short</title></head><body>
			<h1>我国汽车1至11月出口量首次突破千万辆</h1><div class="info">2026年12月10日 09:12 来源：经济日报</div></body></html>`,
			Evidence{}, KindArticle},
		{"quote page: label link, name title, text", `<html><head><title>飞天诚信(300386)_最新价格_行情_走势图—东方财富网</title></head>
			<body><div>风险提示：本页面数据仅供参考，不构成投资建议，投资者据此操作风险自担。市场有风险，投资需谨慎。请注意数据更新时间。</div></body></html>`,
			Evidence{Anchor: "飞天诚信"}, KindNotArticle},
		{"title and text alone are not enough", `<html><head><title>大唐电信(600198)盘口异动_行情_走势图—东方财富网</title></head>
			<body><div>风险提示：本页面数据仅供参考，不构成投资建议，投资者据此操作风险自担。市场有风险，投资需谨慎。请注意数据更新时间。</div></body></html>`,
			Evidence{Anchor: "大唐电信"}, KindNotArticle},
		{"listing: ProfilePage", `<html><head><title>Mercedes López San Miguel writes about Latin America - elDiario.es</title>
			<script type="application/ld+json">{"@type":"ProfilePage"}</script></head><body><h1>Mercedes López San Miguel writes about things</h1></body></html>`,
			Evidence{Anchor: "Mercedes López San Miguel"}, KindNotArticle},
		{"listing: og:type article:section", `<html><head><title>Hoodline Far South Side Chicago News: Food, Arts</title>
			<meta property="og:type" content="article:section"></head></html>`,
			Evidence{Anchor: "Far South Side Chicago news and more"}, KindNotArticle},
	}
	for _, c := range cases {
		a, _ := ParseArticleTimed([]byte(c.html), "text/html; charset=utf-8")
		if got, props := Classify(a, c.ev); got != c.want {
			t.Errorf("%s: got %s %v, want %s", c.name, got, props, c.want)
		}
	}
}

func TestParseArticleShape(t *testing.T) {
	a, _ := ParseArticleTimed([]byte(`<html><head><script type="application/ld+json">[{"@type":"WebPage"},{"@type":["NewsArticle","Article"]}]</script></head>
		<body><nav><a href="/">Home</a> <a href="/x">A very long link text that is not body text at all, no matter how long</a></nav>
		<h1> The <b>headline</b> </h1><p class="byline">By Someone, Dec 10, 2026</p>
		<p>Twelve words of body text that are long enough to count as a block of text here.</p></body></html>`), "text/html")
	if !slices.Equal(a.LDTypes, []string{"WebPage", "NewsArticle", "Article"}) {
		t.Errorf("LDTypes = %v", a.LDTypes)
	}
	if a.H1 != "The headline" {
		t.Errorf("H1 = %q", a.H1)
	}
	if !a.DatedNearH1 {
		t.Error("DatedNearH1 = false")
	}
	if a.LongestText != len("Twelve words of body text that are long enough to count as a block of text here.") {
		t.Errorf("LongestText = %d", a.LongestText)
	}
}
