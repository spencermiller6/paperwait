// Package digest assembles a period's stories into a newspaper-style edition and renders it.
package digest

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	htmltemplate "html/template"
	"strings"
	texttemplate "text/template"
	"time"

	"myfeed/internal/deliver"
	"myfeed/internal/schedule"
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

// Options tune how editions are built. How many stories each source gets
// is a setting in the store, for the app, a feed or a source.
type Options struct {
	// MaxAge is how far back an edition reaches when nothing else says:
	// for a feed without a schedule or past editions.
	MaxAge time.Duration
	Now    time.Time // defaults to time.Now()
}

// Grace is how far before its period an edition looks for stories that
// arrived too late for the edition before, as feeds often publish a story
// with an earlier time than it appears.
const Grace = time.Hour

// DefaultMaxAge is the MaxAge of Options that don't set one.
const DefaultMaxAge = 72 * time.Hour

func (o Options) withDefaults() Options {
	if o.MaxAge <= 0 {
		o.MaxAge = DefaultMaxAge
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	return o
}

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
	Created   time.Time
	Period    store.Period // when the stories in it were published
	Body      Section
	Hidden    int // stories left out by filters
	itemCount int
}

func (d *Digest) Empty() bool { return d.itemCount == 0 }

// Count is how many stories the edition has.
func (d *Digest) Count() int { return d.itemCount }

// Build collects the stories published in the feed's current period into a
// Digest.
func Build(ctx context.Context, st *store.Store, feed store.Feed, opt Options) (*Digest, error) {
	opt = opt.withDefaults()
	loc, err := time.LoadLocation(feed.Timezone)
	if err != nil {
		loc = time.UTC
	}
	last, _, err := st.LastPeriodEnd(ctx, feed.ID)
	if err != nil {
		return nil, err
	}
	period := Period(feed, last, opt.Now, opt.MaxAge)
	items, err := st.PeriodItems(ctx, feed.ID, period, Grace)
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
	fields, err := st.ListFields(ctx)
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
		Feed:    feed,
		Date:    opt.Now.In(loc).Format("Monday, 2 January 2006"),
		Created: opt.Now.In(loc),
		Period:  period,
	}
	// Filters come first, so a source's stories cap counts only stories shown.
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
	limit := func(src store.Source) int { return settings.PerSource(feed, src) }
	d.Body = d.section(store.Arrange(feed, sections, sources, fields), 0, bySource, limit, loc)
	return d, nil
}

// Period is what an edition of feed made at now covers: from the feed's
// last scheduled run before now, up to now. So an edition published on
// schedule covers the time since the run before, and one published early
// by hand covers the current period so far, even if that repeats stories.
// When last, the end of the feed's latest edition, is further back (runs
// were missed), the period starts there instead, so nothing is skipped. A
// feed with neither covers maxAge, or DefaultMaxAge if that isn't set.
func Period(feed store.Feed, last, now time.Time, maxAge time.Duration) store.Period {
	if maxAge <= 0 {
		maxAge = DefaultMaxAge
	}
	// A run fires a moment after its minute starts, and belongs to the
	// period that ends there, not the one it starts.
	start := schedule.Prev(feed.Schedule, feed.Timezone, now.Truncate(time.Minute))
	if !last.IsZero() && (start.IsZero() || last.Before(start)) {
		start = last
	}
	if start.IsZero() {
		start = now.Add(-maxAge)
	}
	return store.Period{Start: start, End: now}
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
// sources and sections with nothing to show.
func (d *Digest) section(node *store.Outline, level int, bySource map[int64][]store.Item, limit func(store.Source) int, loc *time.Location) Section {
	sec := Section{Name: node.Section.Name, Level: level}
	for _, src := range node.Sources {
		items := bySource[src.ID]
		if len(items) == 0 {
			continue
		}
		group := SourceGroup{Source: src.DisplayName()}
		for _, it := range items[:min(len(items), limit(src))] {
			group.Entries = append(group.Entries, Entry{
				Title:   it.Title,
				Link:    it.Link,
				Summary: textutil.Truncate(it.Summary, summaryLen),
				Meta:    meta(it, loc),
			})
			d.itemCount++
		}
		sec.Sources = append(sec.Sources, group)
	}
	for _, child := range node.Children {
		if c := d.section(child, level+1, bySource, limit, loc); len(c.Sources) > 0 || len(c.Sections) > 0 {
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

// Render produces the delivery-ready message.
func (d *Digest) Render() (deliver.Message, error) {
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
		return deliver.Message{}, fmt.Errorf("render html: %w", err)
	}
	if err := textTmpl.Execute(&textBuf, view); err != nil {
		return deliver.Message{}, fmt.Errorf("render text: %w", err)
	}
	return deliver.Message{
		Feed:    d.Feed.Name,
		Subject: d.Subject(),
		HTML:    htmlBuf.String(),
		Text:    textBuf.String(),
		Created: d.Created,
	}, nil
}
