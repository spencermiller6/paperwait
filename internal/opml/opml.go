// Package opml reads and writes feed subscription lists in OPML.
//
// Settings OPML has no place for are written in myfeed's own namespace,
// which other readers ignore: a feed's stories per source as
// <myfeed:maxPerSource> in the head, and a source's as a myfeed:maxPerSource
// attribute on its outline, beside its author as myfeed:author.
package opml

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html/charset"

	"myfeed/internal/store"
)

// Namespace is the XML namespace of myfeed's own elements and attributes.
const Namespace = "https://spencermiller.net/ns/myfeed"

// A Document is a whole OPML file.
type Document struct {
	Title        string
	MaxPerSource int // the feed's stories per source; zero if not given
	Body         Folder
}

// A Subscription is one feed listed in an OPML file.
type Subscription struct {
	Title        string
	URL          string // xmlUrl
	SiteURL      string // htmlUrl
	Author       string // empty if not given
	MaxPerSource int    // zero if not given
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
	Head struct {
		Title        string `xml:"title"`
		MaxPerSource string `xml:"https://spencermiller.net/ns/myfeed maxPerSource"`
	} `xml:"head"`
	Outlines []outline `xml:"body>outline"`
}

// attr returns an OPML attribute, ignoring case as some writers vary it.
func (o outline) attr(name string) string {
	for _, a := range o.Attrs {
		if a.Name.Space == "" && strings.EqualFold(a.Name.Local, name) {
			return strings.TrimSpace(a.Value)
		}
	}
	return ""
}

// ownAttr returns one of myfeed's own attributes.
func (o outline) ownAttr(name string) string {
	for _, a := range o.Attrs {
		if a.Name.Space == Namespace && a.Name.Local == name {
			return strings.TrimSpace(a.Value)
		}
	}
	return ""
}

// limit reads a stories-per-source value, ignoring anything unusable.
func limit(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// Parse reads a document, with its body as a tree of folders. An outline
// without a title or xmlUrl adds nothing of its own; its children join its
// parent.
func Parse(r io.Reader) (Document, error) {
	dec := xml.NewDecoder(r)
	dec.CharsetReader = charset.NewReaderLabel
	var doc document
	if err := dec.Decode(&doc); err != nil {
		return Document{}, fmt.Errorf("parse opml: %w", err)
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
				f.Subs = append(f.Subs, Subscription{Title: title, URL: url, SiteURL: o.attr("htmlUrl"),
					Author: o.ownAttr("author"), MaxPerSource: limit(o.ownAttr("maxPerSource"))})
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
	out := Document{Title: strings.TrimSpace(doc.Head.Title), MaxPerSource: limit(strings.TrimSpace(doc.Head.MaxPerSource))}
	fill(&out.Body, doc.Outlines)
	return out, nil
}

// ---- writing ----

type outOutline struct {
	Text     string        `xml:"text,attr"`
	Title    string        `xml:"title,attr,omitempty"`
	Type     string        `xml:"type,attr,omitempty"`
	XMLURL   string        `xml:"xmlUrl,attr,omitempty"`
	HTMLURL  string        `xml:"htmlUrl,attr,omitempty"`
	Author   string        `xml:"myfeed:author,attr,omitempty"`
	Max      int           `xml:"myfeed:maxPerSource,attr,omitempty"`
	Children []*outOutline `xml:"outline"`
}

// The myfeed prefix is declared once on <opml> and written literally, as
// encoding/xml would otherwise declare the namespace on every element.
type outDocument struct {
	XMLName xml.Name `xml:"opml"`
	Version string   `xml:"version,attr"`
	NS      string   `xml:"xmlns:myfeed,attr"`
	Head    struct {
		Title        string `xml:"title"`
		DateCreated  string `xml:"dateCreated"`
		MaxPerSource int    `xml:"myfeed:maxPerSource,omitempty"`
	} `xml:"head"`
	Body []*outOutline `xml:"body>outline"`
}

// Write writes d as an OPML 2.0 document. Within each folder, its
// subscriptions come before the folders inside it.
func Write(w io.Writer, d Document, created time.Time) error {
	var doc outDocument
	doc.Version = "2.0"
	doc.NS = Namespace
	doc.Head.Title = d.Title
	doc.Head.DateCreated = created.UTC().Format(time.RFC1123Z)
	doc.Head.MaxPerSource = d.MaxPerSource
	doc.Body = outlines(d.Body)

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
		out = append(out, &outOutline{Text: text, Title: text, Type: "rss", XMLURL: s.URL, HTMLURL: s.SiteURL,
			Author: s.Author, Max: s.MaxPerSource})
	}
	for _, sub := range f.Folders {
		out = append(out, &outOutline{Text: sub.Title, Title: sub.Title, Children: outlines(sub)})
	}
	return out
}

// FromFeed converts a feed, with its sections and sources, for writing.
func FromFeed(f store.Feed, o *store.Outline) Document {
	return Document{Title: f.Name, MaxPerSource: f.MaxPerSource, Body: fromOutline(o)}
}

func fromOutline(o *store.Outline) Folder {
	f := Folder{Title: o.Section.Name}
	for _, src := range o.Sources {
		sub := Subscription{URL: src.URL, SiteURL: src.SiteURL, Author: src.DisplayAuthor(), MaxPerSource: src.MaxPerSource}
		if name := src.DisplayName(); name != src.URL {
			sub.Title = name
		}
		f.Subs = append(f.Subs, sub)
	}
	for _, child := range o.Children {
		f.Folders = append(f.Folders, fromOutline(child))
	}
	return f
}

// Import adds a document's subscriptions to a feed, creating a section for
// each folder (or reusing one with the same name). Sources already in the
// feed are left as they are, and the document's stories per source only
// applies if the feed doesn't have its own. It returns how many sources were
// added.
func Import(ctx context.Context, st *store.Store, f store.Feed, d Document) (added int, err error) {
	if d.MaxPerSource > 0 && f.MaxPerSource == 0 {
		if err := st.SetFeedMaxPerSource(ctx, f.ID, d.MaxPerSource); err != nil {
			return 0, err
		}
	}
	feedID := f.ID
	var walk func(f Folder, path []string) error
	walk = func(f Folder, path []string) error {
		sectionID, err := st.EnsureSection(ctx, feedID, path)
		if err != nil {
			return err
		}
		for _, sub := range f.Subs {
			ok, err := st.AddSource(ctx, feedID, store.SourceFields{
				URL: sub.URL, Title: sub.Title, Author: sub.Author, SiteURL: sub.SiteURL, SectionID: sectionID, MaxPerSource: sub.MaxPerSource})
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
	err = walk(d.Body, nil)
	return added, err
}
