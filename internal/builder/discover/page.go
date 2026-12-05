package discover

import (
	"bytes"
	"cmp"
	"context"
	"strings"

	"golang.org/x/net/html"
)

// A Page is what a web page says about itself, to save it as a story.
// Anything it doesn't say is empty.
type Page struct {
	Title       string // og:title, or its <title>
	Site        string // og:site_name
	Description string // og:description, or its meta description
}

// Describe returns link's title, its site's name and its description. A link
// on a site in the oEmbed provider list is asked about there, which gives no
// description; any other link, or one oEmbed can't answer for, has its page
// downloaded and read. (Some sites, like YouTube, send servers in data
// centres a page with nothing in it, but answer oEmbed.)
func (f *Finder) Describe(ctx context.Context, link string) (Page, error) {
	if p, ok := provider(providers, link); ok {
		if page, err := f.oembed(ctx, p, link); err == nil {
			return page, nil
		}
	}
	body, _, err := f.get(ctx, link)
	if err != nil {
		return Page{}, err
	}
	return describe(body), nil
}

func describe(page []byte) Page {
	doc, err := html.Parse(bytes.NewReader(page))
	if err != nil {
		return Page{}
	}
	var p Page
	var title, description string
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		switch n.Data {
		case "title":
			if title == "" && n.FirstChild != nil && n.FirstChild.Type == html.TextNode {
				title = oneLine(n.FirstChild.Data)
			}
		case "meta":
			attr := map[string]string{}
			for _, a := range n.Attr {
				attr[strings.ToLower(a.Key)] = a.Val
			}
			content := oneLine(attr["content"])
			key := strings.ToLower(cmp.Or(attr["property"], attr["name"]))
			switch {
			case key == "og:title" && p.Title == "":
				p.Title = content
			case key == "og:site_name" && p.Site == "":
				p.Site = content
			case key == "og:description" && p.Description == "":
				p.Description = content
			case key == "description" && description == "":
				description = content
			}
		}
	}
	if p.Title == "" {
		p.Title = title
	}
	if p.Description == "" {
		p.Description = description
	}
	return p
}

// oneLine collapses s's runs of whitespace into single spaces.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
