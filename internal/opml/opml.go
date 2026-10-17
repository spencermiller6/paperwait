// Package opml reads and writes feed subscription lists in OPML.
package opml

import (
	"context"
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
}

// A Folder is an outline without an xmlUrl, which groups subscriptions and
// further folders. A document's body is the root Folder, with no Title.
type Folder struct {
	Title   string
	Subs    []Subscription
	Folders []Folder
}

// Count is the number of subscriptions in f and every folder inside it.
func (f Folder) Count() int {
	n := len(f.Subs)
	for _, sub := range f.Folders {
		n += sub.Count()
	}
	return n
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

// Parse returns the document's body as a tree of folders. An outline without
// a title or xmlUrl adds nothing of its own; its children join its parent.
func Parse(r io.Reader) (Folder, error) {
	dec := xml.NewDecoder(r)
	dec.CharsetReader = charset.NewReaderLabel
	var doc document
	if err := dec.Decode(&doc); err != nil {
		return Folder{}, fmt.Errorf("parse opml: %w", err)
	}
	var fill func(f *Folder, outs []outline)
	fill = func(f *Folder, outs []outline) {
		for _, o := range outs {
			title := o.attr("title")
			if title == "" {
				title = o.attr("text")
			}
			switch url := o.attr("xmlUrl"); {
			case url != "":
				f.Subs = append(f.Subs, Subscription{Title: title, URL: url, SiteURL: o.attr("htmlUrl")})
				fill(f, o.Children)
			case title != "":
				sub := Folder{Title: title}
				fill(&sub, o.Children)
				f.Folders = append(f.Folders, sub)
			default:
				fill(f, o.Children)
			}
		}
	}
	var root Folder
	fill(&root, doc.Outlines)
	return root, nil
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

// Write writes root as an OPML 2.0 document titled title. Within each
// folder, its subscriptions come before the folders inside it.
func Write(w io.Writer, title string, root Folder, created time.Time) error {
	var doc outDocument
	doc.Version = "2.0"
	doc.Head.Title = title
	doc.Head.DateCreated = created.UTC().Format(time.RFC1123Z)
	doc.Body = outlines(root)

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

func outlines(f Folder) []*outOutline {
	var out []*outOutline
	for _, s := range f.Subs {
		text := s.Title
		if text == "" {
			text = s.URL
		}
		out = append(out, &outOutline{Text: text, Title: text, Type: "rss", XMLURL: s.URL, HTMLURL: s.SiteURL})
	}
	for _, sub := range f.Folders {
		out = append(out, &outOutline{Text: sub.Title, Title: sub.Title, Children: outlines(sub)})
	}
	return out
}

// FromOutline converts a feed's sections and sources for writing.
func FromOutline(o *store.Outline) Folder {
	f := Folder{Title: o.Section.Name}
	for _, src := range o.Sources {
		sub := Subscription{URL: src.URL, SiteURL: src.SiteURL}
		if name := src.DisplayName(); name != src.URL {
			sub.Title = name
		}
		f.Subs = append(f.Subs, sub)
	}
	for _, child := range o.Children {
		f.Folders = append(f.Folders, FromOutline(child))
	}
	return f
}

// Import adds root's subscriptions to a feed, creating a section for each
// folder (or reusing one with the same name). Sources already in the feed
// are left where they are. It returns how many sources were added.
func Import(ctx context.Context, st *store.Store, feedID int64, root Folder) (added int, err error) {
	var walk func(f Folder, path []string) error
	walk = func(f Folder, path []string) error {
		sectionID, err := st.EnsureSection(ctx, feedID, path)
		if err != nil {
			return err
		}
		for _, sub := range f.Subs {
			ok, err := st.AddSource(ctx, feedID, store.SourceFields{
				URL: sub.URL, Title: sub.Title, SiteURL: sub.SiteURL, SectionID: sectionID})
			if err != nil {
				return err
			}
			if ok {
				added++
			}
		}
		for _, child := range f.Folders {
			if err := walk(child, append(path[:len(path):len(path)], child.Title)); err != nil {
				return err
			}
		}
		return nil
	}
	err = walk(root, nil)
	return added, err
}
