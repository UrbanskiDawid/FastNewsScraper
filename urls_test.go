package main

import "testing"

func TestLooksLikeArticle(t *testing.T) {
	for u, want := range map[string]bool{
		"https://www.bbc.com/news/articles/c39m1gwwdlgo":                 true,
		"https://news.sina.com.cn/c/2026-12-11/doc-inhaxyz1234.shtml":    true,
		"https://www.elmundo.es/espana/un-titular-largo-de-noticia.html": true,
		"https://www.bbc.com/news":                                       false,
		"https://www.bbc.com/news/world":                                 false,
		"https://x.com/img/20261211123456.jpg":                           false,
		"https://www.bbc.com/audio/play/p0prl521":                        false,
	} {
		if got := looksLikeArticle(u); got != want {
			t.Errorf("looksLikeArticle(%s) = %v", u, got)
		}
	}
}

func TestKey(t *testing.T) {
	same := [][2]string{
		{"https://www.bbc.com/news/x?at_medium=RSS&at_campaign=rss", "http://bbc.com/news/x"},
		{"https://x.com/a/?b=2&a=1#top", "https://X.com:443/a?a=1&b=2"},
		{"https://x.com/a/./b//c", "https://x.com/a/b/c"},
	}
	for _, c := range same {
		if a, b := key(c[0]), key(c[1]); a != b {
			t.Errorf("keys differ: %s, %s", a, b)
		}
	}
	if a, b := key("https://x.com/a?id=1"), key("https://x.com/a?id=2"); a == b {
		t.Error("a real query must stay in the key")
	}
	if a, b := key("https://x.com/A"), key("https://x.com/a"); a == b {
		t.Error("the path is case-sensitive")
	}
}
