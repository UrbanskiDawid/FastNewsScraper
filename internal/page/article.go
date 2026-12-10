package page

import (
	"strings"

	"golang.org/x/net/html"
)

// Article is the metadata read from an article page's <head>. Main text
// extraction is not done yet.
type Article struct {
	Canonical   string            `json:"canonical,omitempty"`
	Title       string            `json:"title,omitempty"`
	Description string            `json:"description,omitempty"`
	Published   string            `json:"published,omitempty"` // as written on the page
	Modified    string            `json:"modified,omitempty"`
	Social      map[string]string `json:"social,omitempty"` // og:* and twitter:*
}

// ParseArticle reads the metadata from an article page.
func ParseArticle(body []byte, contentType string) Article {
	var a Article
	z := html.NewTokenizer(decode(body, contentType))
	inTitle := false
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			if a.Title == "" {
				a.Title = a.Social["og:title"]
			}
			return a
		case html.TextToken:
			if inTitle && a.Title == "" {
				a.Title = strings.TrimSpace(string(z.Text()))
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); string(name) == "title" {
				inTitle = false
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, _ := z.TagName()
			switch string(name) {
			case "title":
				inTitle = tt == html.StartTagToken
			case "link":
				at := attrs(z)
				if strings.EqualFold(at["rel"], "canonical") && a.Canonical == "" {
					a.Canonical = at["href"]
				}
			case "meta":
				a.meta(attrs(z))
			case "body":
				// Everything we read lives in <head>; stop at the body to
				// skip parsing large pages to the end.
				if a.Title == "" {
					a.Title = a.Social["og:title"]
				}
				return a
			}
		}
	}
}

func (a *Article) meta(at map[string]string) {
	key := at["property"]
	if key == "" {
		key = at["name"]
	}
	if key == "" {
		key = at["itemprop"]
	}
	key = strings.ToLower(key)
	val := strings.TrimSpace(at["content"])
	if key == "" || val == "" {
		return
	}
	switch {
	case strings.HasPrefix(key, "og:") || strings.HasPrefix(key, "twitter:"):
		if a.Social == nil {
			a.Social = map[string]string{}
		}
		if _, dup := a.Social[key]; !dup {
			a.Social[key] = val
		}
	case key == "description" && a.Description == "":
		a.Description = val
	case (key == "article:published_time" || key == "datepublished" || key == "pubdate") && a.Published == "":
		a.Published = val
	case (key == "article:modified_time" || key == "datemodified") && a.Modified == "":
		a.Modified = val
	}
	if a.Description == "" && key == "og:description" {
		a.Description = val
	}
}

func attrs(z *html.Tokenizer) map[string]string {
	m := map[string]string{}
	for {
		k, v, more := z.TagAttr()
		m[strings.ToLower(string(k))] = string(v)
		if !more {
			return m
		}
	}
}
