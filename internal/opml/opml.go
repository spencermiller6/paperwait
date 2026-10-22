// Package opml reads and writes feed subscription lists in OPML.
//
// Settings OPML has no place for are written in myfeed's own namespace,
// which other readers ignore: a feed's stories per source as
// <myfeed:maxPerSource> in the head, and a source's as a myfeed:maxPerSource
// attribute on its outline.
//
// Fields are declared in the head, as <myfeed:field name="Release day"
// attr="release-day"/>, and each source's values are attributes on its
// outline, like myfeed:release-day="Friday". An undeclared attribute is taken
// as a field named after it.
package opml

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/html/charset"

	"myfeed/internal/store"
	"myfeed/internal/textutil"
)

// Namespace is the XML namespace of myfeed's own elements and attributes.
const Namespace = "https://spencermiller.net/ns/myfeed"

// A Document is a whole OPML file.
type Document struct {
	Title        string
	MaxPerSource int      // the feed's stories per source; zero if not given
	Fields       []string // the names of the fields, in order
	Body         Folder
}

// A Subscription is one feed listed in an OPML file.
type Subscription struct {
	Title        string
	URL          string            // xmlUrl
	SiteURL      string            // htmlUrl
	MaxPerSource int               // zero if not given
	Fields       map[string]string // values by field name; nil if none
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
		Fields       []struct {
			Name string `xml:"name,attr"`
			Attr string `xml:"attr,attr"`
		} `xml:"https://spencermiller.net/ns/myfeed field"`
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

// fieldValues returns the outline's field values by name, given the names
// declared for each attribute.
func (o outline) fieldValues(names map[string]string) map[string]string {
	var out map[string]string
	for _, a := range o.Attrs {
		v := strings.TrimSpace(a.Value)
		if a.Name.Space != Namespace || a.Name.Local == "maxPerSource" || v == "" {
			continue
		}
		name := names[a.Name.Local]
		if name == "" {
			name = a.Name.Local
		}
		if out == nil {
			out = map[string]string{}
		}
		out[name] = v
	}
	return out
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
	out := Document{Title: strings.TrimSpace(doc.Head.Title), MaxPerSource: limit(strings.TrimSpace(doc.Head.MaxPerSource))}
	names := map[string]string{}
	for _, f := range doc.Head.Fields {
		if name := strings.TrimSpace(f.Name); name != "" && f.Attr != "" {
			names[f.Attr] = name
			out.Fields = append(out.Fields, name)
		}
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
					MaxPerSource: limit(o.ownAttr("maxPerSource")), Fields: o.fieldValues(names)})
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
	Fields   []xml.Attr    `xml:",any,attr"`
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
		Title        string     `xml:"title"`
		DateCreated  string     `xml:"dateCreated"`
		MaxPerSource int        `xml:"myfeed:maxPerSource,omitempty"`
		Fields       []outField `xml:"myfeed:field"`
	} `xml:"head"`
	Body []*outOutline `xml:"body>outline"`
}

type outField struct {
	Name string `xml:"name,attr"`
	Attr string `xml:"attr,attr"`
}

// fieldAttrs gives each field name an attribute name of its own: its slug,
// numbered if another field (or maxPerSource) has it already.
func fieldAttrs(names []string) map[string]string {
	out := map[string]string{}
	taken := map[string]bool{"maxPerSource": true}
	for _, name := range names {
		base := textutil.Slug(name)
		if base == "feed" && !strings.EqualFold(name, "feed") {
			base = "field" // what Slug falls back to for a name with no letters or digits
		}
		if r := []rune(base)[0]; !unicode.IsLetter(r) {
			base = "field-" + base // XML names can't start with a digit
		}
		attr := base
		for n := 2; taken[attr]; n++ {
			attr = base + "-" + strconv.Itoa(n)
		}
		taken[attr] = true
		out[name] = attr
	}
	return out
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
	attrs := fieldAttrs(d.Fields)
	for _, name := range d.Fields {
		doc.Head.Fields = append(doc.Head.Fields, outField{Name: name, Attr: attrs[name]})
	}
	doc.Body = outlines(d.Body, d.Fields, attrs)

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

// outlines writes a folder's subscriptions and folders, with the values of
// the given fields under their attribute names.
func outlines(f Folder, fields []string, attrs map[string]string) []*outOutline {
	var out []*outOutline
	for _, s := range f.Subs {
		text := s.Title
		if text == "" {
			text = s.URL
		}
		o := &outOutline{Text: text, Title: text, Type: "rss", XMLURL: s.URL, HTMLURL: s.SiteURL, Max: s.MaxPerSource}
		for _, name := range fields {
			if v := s.Fields[name]; v != "" {
				o.Fields = append(o.Fields, xml.Attr{Name: xml.Name{Local: "myfeed:" + attrs[name]}, Value: v})
			}
		}
		out = append(out, o)
	}
	for _, sub := range f.Folders {
		out = append(out, &outOutline{Text: sub.Title, Title: sub.Title, Children: outlines(sub, fields, attrs)})
	}
	return out
}

// FromFeed converts a feed, with its sections, sources and every field, for
// writing. Like titles, a field shows what the feed reports for it when a
// source has no value of its own.
func FromFeed(f store.Feed, o *store.Outline, fields []store.Field) Document {
	d := Document{Title: f.Name, MaxPerSource: f.MaxPerSource, Body: fromOutline(o, fields)}
	for _, field := range fields {
		d.Fields = append(d.Fields, field.Name)
	}
	return d
}

func fromOutline(o *store.Outline, fields []store.Field) Folder {
	f := Folder{Title: o.Section.Name}
	for _, src := range o.Sources {
		sub := Subscription{URL: src.URL, SiteURL: src.SiteURL, MaxPerSource: src.MaxPerSource}
		if name := src.DisplayName(); name != src.URL {
			sub.Title = name
		}
		for _, field := range fields {
			if v := src.Value(field); v != "" {
				if sub.Fields == nil {
					sub.Fields = map[string]string{}
				}
				sub.Fields[field.Name] = v
			}
		}
		f.Subs = append(f.Subs, sub)
	}
	for _, child := range o.Children {
		f.Folders = append(f.Folders, fromOutline(child, fields))
	}
	return f
}

// Import adds a document's subscriptions to a feed, creating a section for
// each folder (or reusing one with the same name). Sources already in the
// feed are left as they are, and the document's stories per source only
// applies if the feed doesn't have its own. Fields are matched by name,
// ignoring case, and added if they're new. It returns how many sources were
// added.
func Import(ctx context.Context, st *store.Store, f store.Feed, d Document) (added int, err error) {
	if d.MaxPerSource > 0 && f.MaxPerSource == 0 {
		if err := st.SetFeedMaxPerSource(ctx, f.ID, d.MaxPerSource); err != nil {
			return 0, err
		}
	}
	fieldIDs := map[string]int64{}
	field := func(name string) (int64, error) {
		if id, ok := fieldIDs[name]; ok {
			return id, nil
		}
		fl, err := st.EnsureField(ctx, name)
		fieldIDs[name] = fl.ID
		return fl.ID, err
	}
	for _, name := range d.Fields {
		if _, err := field(name); err != nil {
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
			var values map[int64]string
			for name, v := range sub.Fields {
				id, err := field(name)
				if err != nil {
					return err
				}
				if values == nil {
					values = map[int64]string{}
				}
				values[id] = v
			}
			ok, err := st.AddSource(ctx, feedID, store.SourceFields{
				URL: sub.URL, Title: sub.Title, Values: values, SiteURL: sub.SiteURL, SectionID: sectionID, MaxPerSource: sub.MaxPerSource})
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
