package page

import "testing"

func TestTemplate(t *testing.T) {
	for u, want := range map[string]string{
		"https://quote.eastmoney.com/unify/r/0.300386":                   "quote.eastmoney.com/unify/r/#.#",
		"https://quote.eastmoney.com/unify/r/100.N225":                   "quote.eastmoney.com/unify/r/#.#",
		"https://finance.eastmoney.com/a/202612103952281744.html":        "finance.eastmoney.com/a/#.html",
		"http://www.ce.cn/xwzx/gnsz/gdxw/202612/t20261210_3326151.shtml": "www.ce.cn/xwzx/gnsz/gdxw/#/…",
		"http://intl.ce.cn/qqss/202612/t20261210_3326204.shtml":          "intl.ce.cn/qqss/#/#_#.shtml",
		"https://www.eldiario.es/autores/ignacio_escolar/":               "www.eldiario.es/autores/{slug}",
		"https://www.hurriyet.com.tr/gundem/dogu-buz-kesti-43408494":     "www.hurriyet.com.tr/gundem/{slug}",
		"https://www.hurriyet.com.tr/haberleri/saglik":                   "www.hurriyet.com.tr/haberleri/{slug}",
		"https://www.zaobao.com.sg/news/china/story20261210-10133571":    "www.zaobao.com.sg/news/china/#-#",
		"https://www.bbc.com/news/articles/c39m1gwwdlgo?at_medium=x":     "www.bbc.com/news/articles/#",
		"https://acttg.eastmoney.com/pub/web_dfcfsy_wzl_dhl_02_01_19_0":  "acttg.eastmoney.com/pub/web_dfcfsy_wzl_dhl_#_#_#_#",
		"https://www.biobiochile.cl/bbcl-en-5-minutos/":                  "www.biobiochile.cl/bbcl-en-#-minutos",
	} {
		if got := Template(u); got != want {
			t.Errorf("Template(%s) = %q, want %q", u, got, want)
		}
	}
}
