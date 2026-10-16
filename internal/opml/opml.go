// Package opml reads and writes feed subscription lists in OPML.
package opml

import (
	"encoding/xml"
	"fmt"
	"io"
	"strings"
	"time"

	"golang.org/x/net/html/charset"

	"myfeed/internal/store"
)

// A Subscription is one feed listed in an OPML file.
type Subscription struct {
	Title   string
	URL     string // xmlUrl
	SiteURL string // htmlUrl
	Folder  string // enclosing outlines, joined with FolderSep
}

// FolderSep joins nested folder names.
const FolderSep = " / "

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

// Parse returns every subscription in the document, remembering which
// folder (outline without an xmlUrl) each one sits in.
func Parse(r io.Reader) ([]Subscription, error) {
	dec := xml.NewDecoder(r)
	dec.CharsetReader = charset.NewReaderLabel
	var doc document
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("parse opml: %w", err)
	}
	var subs []Subscription
	var walk func(outs []outline, folders []string)
	walk = func(outs []outline, folders []string) {
		for _, o := range outs {
			title := o.attr("title")
			if title == "" {
				title = o.attr("text")
			}
			if url := o.attr("xmlUrl"); url != "" {
				subs = append(subs, Subscription{
					Title:   title,
					URL:     url,
					SiteURL: o.attr("htmlUrl"),
					Folder:  strings.Join(folders, FolderSep),
				})
			}
			inner := folders
			if o.attr("xmlUrl") == "" && title != "" {
				inner = append(folders[:len(folders):len(folders)], title)
			}
			walk(o.Children, inner)
		}
	}
	walk(doc.Outlines, nil)
	return subs, nil
}

// ---- writing ----

type outOutline struct {
	Text     string        `xml:"text,attr"`
	Title    string        `xml:"title,attr,omitempty"`
	Type     string        `xml:"type,attr,omitempty"`
	XMLURL   string        `xml:"xmlUrl,attr,omitempty"`
	HTMLURL  string        `xml:"htmlUrl,attr,omitempty"`
	Children []*outOutline `xml:"outline"`
}

type outDocument struct {
	XMLName xml.Name `xml:"opml"`
	Version string   `xml:"version,attr"`
	Head    struct {
		Title       string `xml:"title"`
		DateCreated string `xml:"dateCreated"`
	} `xml:"head"`
	Body []*outOutline `xml:"body>outline"`
}

// Write writes subs as an OPML 2.0 document titled title. Subscriptions are
// nested under folder outlines, which appear in the order first used.
func Write(w io.Writer, title string, subs []Subscription, created time.Time) error {
	var doc outDocument
	doc.Version = "2.0"
	doc.Head.Title = title
	doc.Head.DateCreated = created.UTC().Format(time.RFC1123Z)

	folders := map[string]*outOutline{}
	var folderFor func(path string) *[]*outOutline
	folderFor = func(path string) *[]*outOutline {
		if path == "" {
			return &doc.Body
		}
		if f, ok := folders[path]; ok {
			return &f.Children
		}
		parent, name := "", path
		if i := strings.LastIndex(path, FolderSep); i >= 0 {
			parent, name = path[:i], path[i+len(FolderSep):]
		}
		f := &outOutline{Text: name, Title: name}
		list := folderFor(parent)
		*list = append(*list, f)
		folders[path] = f
		return &f.Children
	}
	for _, s := range subs {
		list := folderFor(strings.TrimSpace(s.Folder))
		text := s.Title
		if text == "" {
			text = s.URL
		}
		*list = append(*list, &outOutline{Text: text, Title: text, Type: "rss", XMLURL: s.URL, HTMLURL: s.SiteURL})
	}

	if _, err := io.WriteString(w, xml.Header); err != nil {
		return err
	}
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return err
	}
	_, err := io.WriteString(w, "\n")
	return err
}

// FromSources converts a feed's sources to subscriptions for writing.
func FromSources(sources []store.Source) []Subscription {
	subs := make([]Subscription, len(sources))
	for i, src := range sources {
		subs[i] = Subscription{URL: src.URL, SiteURL: src.SiteURL, Folder: src.Folder}
		if name := src.DisplayName(); name != src.URL {
			subs[i].Title = name
		}
	}
	return subs
}
