// Package opml extracts feed subscriptions from OPML files.
package opml

import (
	"encoding/xml"
	"fmt"
	"io"
	"strings"

	"golang.org/x/net/html/charset"
)

// A Subscription is one feed listed in an OPML file.
type Subscription struct {
	Title string
	URL   string
}

type outline struct {
	Attrs    []xml.Attr `xml:",any,attr"`
	Children []outline  `xml:"outline"`
}

type document struct {
	Outlines []outline `xml:"body>outline"`
}

func (o outline) attr(name string) string {
	for _, a := range o.Attrs {
		if strings.EqualFold(a.Name.Local, name) {
			return strings.TrimSpace(a.Value)
		}
	}
	return ""
}

// Parse returns every subscription in the document, flattening any folders.
func Parse(r io.Reader) ([]Subscription, error) {
	dec := xml.NewDecoder(r)
	dec.CharsetReader = charset.NewReaderLabel
	var doc document
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("parse opml: %w", err)
	}
	var subs []Subscription
	var walk func([]outline)
	walk = func(outs []outline) {
		for _, o := range outs {
			if url := o.attr("xmlUrl"); url != "" {
				title := o.attr("title")
				if title == "" {
					title = o.attr("text")
				}
				subs = append(subs, Subscription{Title: title, URL: url})
			}
			walk(o.Children)
		}
	}
	walk(doc.Outlines)
	return subs, nil
}
