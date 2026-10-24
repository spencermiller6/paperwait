// Package reader is the half of myfeed that presents: it renders a block of
// a feed's stored stories into a newspaper-style edition, with the feed's
// settings as they are when it's read. It only reads what the builder stores.
package reader

import (
	"bytes"
	"cmp"
	"context"
	"embed"
	"fmt"
	htmltemplate "html/template"
	"slices"
	"strings"
	texttemplate "text/template"
	"time"

	"myfeed/internal/builder"
	"myfeed/internal/store"
	"myfeed/internal/textutil"
)

//go:embed templates/*
var templates embed.FS

var (
	htmlTmpl = htmltemplate.Must(htmltemplate.ParseFS(templates, "templates/digest.html.tmpl"))
	textTmpl = texttemplate.Must(texttemplate.New("digest.txt.tmpl").
			Funcs(texttemplate.FuncMap{"upper": strings.ToUpper, "repeat": strings.Repeat}).
			ParseFS(templates, "templates/digest.txt.tmpl"))
)

const summaryLen = 300

// Entry is one story in a section, with display strings precomputed.
type Entry struct {
	Title   string
	Link    string
	Summary string
	Meta    string // "Author · Sep 19, 08:15"
}

// SourceGroup holds the entries of one source.
type SourceGroup struct {
	Source  string
	Entries []Entry
}

// Section is one of the feed's sections: its own sources' stories, then the
// sections inside it. The top of the feed is a Section with Level 0 and no
// Name; its children have Level 1, and so on.
type Section struct {
	Name     string
	Level    int
	Sources  []SourceGroup
	Sections []Section
}

// Digest is a single edition of a feed.
type Digest struct {
	Feed      store.Feed
	Date      string
	Period    store.Period // when the stories in it were published
	Body      Section
	Hidden    int // stories left out by filters
	itemCount int
}

// Count is how many stories the edition has.
func (d *Digest) Count() int { return d.itemCount }

// Build collects the stories of feed's block ending at blockEnd into a
// Digest, dated by it.
func Build(ctx context.Context, st *store.Store, feed store.Feed, blockEnd time.Time) (*Digest, error) {
	period := builder.Block(feed, blockEnd)
	loc, err := time.LoadLocation(feed.Timezone)
	if err != nil {
		loc = time.UTC
	}
	items, err := st.PeriodItems(ctx, feed.ID, period)
	if err != nil {
		return nil, err
	}
	sections, err := st.ListSections(ctx, feed.ID)
	if err != nil {
		return nil, err
	}
	sources, err := st.ListSources(ctx, feed.ID)
	if err != nil {
		return nil, err
	}
	settings, err := st.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	filters, err := st.ListFilters(ctx)
	if err != nil {
		return nil, err
	}
	feedChoices, err := st.FeedChoices(ctx, feed.ID)
	if err != nil {
		return nil, err
	}
	sourceChoices, err := st.SourceChoices(ctx, feed.ID)
	if err != nil {
		return nil, err
	}
	bySource := map[int64][]store.Item{}
	for _, it := range items {
		bySource[it.SourceID] = append(bySource[it.SourceID], it)
	}

	d := &Digest{
		Feed:   feed,
		Date:   blockEnd.In(loc).Format("Monday, 2 January 2006"),
		Period: period,
	}
	// Filters come first, so the caps count only stories that would be shown.
	for _, src := range sources {
		active := store.Active(filters, feedChoices, sourceChoices[src.ID])
		if len(active) == 0 {
			continue
		}
		var kept []store.Item
		for _, it := range bySource[src.ID] {
			if passes(active, it) {
				kept = append(kept, it)
			} else {
				d.Hidden++
			}
		}
		bySource[src.ID] = kept
	}
	d.Body = d.section(store.Arrange(feed, sections, sources), 0, bySource, settings.MaxPerSection, loc)
	return d, nil
}

// passes reports whether a story gets past every filter.
func passes(filters []store.Filter, it store.Item) bool {
	for _, f := range filters {
		if !f.Keeps(it) {
			return false
		}
	}
	return true
}

// section turns one node of the feed's outline into a Section, leaving out
// sources and sections with nothing to show. Each source is capped at its own
// number first; then the section keeps its newest perSection stories (zero
// for every one), whichever of its sources they're from. The sections inside
// it count their own.
func (d *Digest) section(node *store.Outline, level int, bySource map[int64][]store.Item, perSection int, loc *time.Location) Section {
	sec := Section{Name: node.Section.Name, Level: level}
	var all []store.Item
	for _, src := range node.Sources {
		if items := bySource[src.ID]; src.MaxPerSource > 0 {
			bySource[src.ID] = items[:min(len(items), src.MaxPerSource)]
		}
		all = append(all, bySource[src.ID]...)
	}
	keep := func(store.Item) bool { return true }
	if perSection > 0 && len(all) > perSection {
		slices.SortFunc(all, func(a, b store.Item) int {
			return cmp.Or(b.PublishedAt.Compare(a.PublishedAt), cmp.Compare(b.ID, a.ID))
		})
		kept := map[int64]bool{}
		for _, it := range all[:perSection] {
			kept[it.ID] = true
		}
		keep = func(it store.Item) bool { return kept[it.ID] }
	}
	for _, src := range node.Sources {
		group := SourceGroup{Source: src.DisplayName()}
		for _, it := range bySource[src.ID] {
			if !keep(it) {
				continue
			}
			group.Entries = append(group.Entries, Entry{
				Title:   it.Title,
				Link:    it.Link,
				Summary: textutil.Truncate(it.Summary, summaryLen),
				Meta:    meta(it, loc),
			})
			d.itemCount++
		}
		if len(group.Entries) > 0 {
			sec.Sources = append(sec.Sources, group)
		}
	}
	for _, child := range node.Children {
		if c := d.section(child, level+1, bySource, perSection, loc); len(c.Sources) > 0 || len(c.Sections) > 0 {
			sec.Sections = append(sec.Sections, c)
		}
	}
	return sec
}

func meta(it store.Item, loc *time.Location) string {
	when := it.PublishedAt.In(loc).Format("Jan 2, 15:04")
	if it.Author != "" {
		return it.Author + " · " + when
	}
	return when
}

// Subject is the title used for the email subject line and HTML <title>.
func (d *Digest) Subject() string {
	return fmt.Sprintf("%s — %s", d.Feed.Name, d.Date)
}

// A Rendered digest is an edition ready to read, as HTML with a plain-text
// alternative.
type Rendered struct {
	Subject string
	HTML    string
	Text    string
}

// Render renders the digest.
func (d *Digest) Render() (Rendered, error) {
	view := struct {
		Feed    string
		Subject string
		Date    string
		Count   int
		Hidden  int
		Body    Section
	}{d.Feed.Name, d.Subject(), d.Date, d.itemCount, d.Hidden, d.Body}

	var htmlBuf, textBuf bytes.Buffer
	if err := htmlTmpl.Execute(&htmlBuf, view); err != nil {
		return Rendered{}, fmt.Errorf("render html: %w", err)
	}
	if err := textTmpl.Execute(&textBuf, view); err != nil {
		return Rendered{}, fmt.Errorf("render text: %w", err)
	}
	return Rendered{Subject: d.Subject(), HTML: htmlBuf.String(), Text: textBuf.String()}, nil
}
