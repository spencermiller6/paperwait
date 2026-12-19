// Package reader is the half of Paperwait that presents: it renders a block of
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

	"paperwait/internal/builder"
	"paperwait/internal/store"
	"paperwait/internal/textutil"
)

//go:embed templates/*
var templates embed.FS

var (
	htmlTmpl = htmltemplate.Must(htmltemplate.ParseFS(templates, "templates/digest.html.tmpl", "templates/edition.html.tmpl",
		"templates/folders.html.tmpl"))
	textTmpl = texttemplate.Must(texttemplate.ParseFS(templates, "templates/digest.txt.tmpl"))
)

const summaryLen = 300

// Excerpt shortens a story's summary to what's shown of it.
func Excerpt(summary string) string { return textutil.Truncate(summary, summaryLen) }

// Entry is one story in a section, with display strings precomputed.
type Entry struct {
	ID      int64 // the stored story's
	Source  string
	Title   string
	Link    string
	Summary string
	Meta    string            // "Source · Author · Sep 19, 08:15"
	Actions htmltemplate.HTML // what can be done with it, beside its headline, if anything
	Note    string            // where it stands, like "Saved in Reading", added to its meta line
}

// Section is one of the feed's sections, with its sources' stories in one
// list: each source's in the order the feed keeps its sources.
type Section struct {
	ID      int64
	Name    string
	Entries []Entry
}

// Digest is a single edition of a feed.
type Digest struct {
	Feed      store.Feed
	Date      string
	Period    store.Period // when the stories in it were published
	Sections  []Section    // the ones with stories
	itemCount int
	dates     Dates // how its stories' times are shown

	// On the web: where the masthead links, and the editions either side.
	feedLink     string
	older, newer *Step
}

// A Step is a link to the edition before or after one.
type Step struct {
	URL   string
	Label string // "Tue Oct 20, 06:00"
}

// Around sets, for the web, where the feed's name in the masthead links.
// Older and newer are the editions either side, nil if there's none; they
// show as arrows either side of the date.
func (d *Digest) Around(feed string, older, newer *Step) {
	d.feedLink, d.older, d.newer = feed, older, newer
}

// Count is how many stories the edition has.
func (d *Digest) Count() int { return d.itemCount }

// Build collects the stories of feed's block ending at blockEnd into a
// Digest, dated by it.
func Build(ctx context.Context, st *store.Store, feed store.Feed, blockEnd time.Time) (*Digest, error) {
	settings, err := st.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	period := builder.Block(feed, settings.Timezone, blockEnd)
	in, err := load(ctx, st, feed, settings, period)
	if err != nil {
		return nil, err
	}
	d := &Digest{
		Feed:   feed,
		Date:   DatesOf(in.settings).Date(blockEnd),
		Period: period,
		dates:  DatesOf(in.settings),
	}
	for _, g := range in.groups {
		if sec := d.section(in, g); len(sec.Entries) > 0 {
			d.Sections = append(d.Sections, sec)
		}
	}
	return d, nil
}

// Nearest returns the end of the nearest block before the one ending at
// blockEnd, or after it unless older, in which the feed has a story the
// filters let through. It looks up to a year away, and returns zero if
// there's none in that time.
func Nearest(ctx context.Context, st *store.Store, feed store.Feed, blockEnd time.Time, older bool) (time.Time, error) {
	settings, err := st.GetSettings(ctx)
	if err != nil {
		return time.Time{}, err
	}
	from, limit := blockEnd, blockEnd.AddDate(1, 0, 0)
	if older {
		from = builder.Block(feed, settings.Timezone, blockEnd).Start
		limit = from.AddDate(-1, 0, 0)
	}
	// The year is looked through from the nearest end, a stretch at a time,
	// each four times as long as the last, so a story close by is found
	// without loading the whole year.
	for step := 24 * time.Hour; ; step *= 4 {
		to, period := from.Add(step), store.Period{}
		if older {
			to = from.Add(-step)
			to = to.Add(max(limit.Sub(to), 0))
			period = store.Period{Start: to, End: from}
		} else {
			to = to.Add(min(limit.Sub(to), 0))
			period = store.Period{Start: from, End: to}
		}
		nearest, err := nearestIn(ctx, st, feed, settings, period, older)
		if err != nil {
			return time.Time{}, err
		}
		if !nearest.IsZero() {
			return builder.BlockOf(feed, settings.Timezone, nearest), nil
		}
		if to.Equal(limit) {
			return time.Time{}, nil
		}
		from = to
	}
}

// nearestIn returns when feed's story in period that the filters let
// through was published: its oldest, or newest if older. It's zero if
// there's none.
func nearestIn(ctx context.Context, st *store.Store, feed store.Feed, settings store.Settings, period store.Period, older bool) (time.Time, error) {
	in, err := load(ctx, st, feed, settings, period)
	if err != nil {
		return time.Time{}, err
	}
	var nearest time.Time
	for _, g := range in.groups {
		for _, src := range g.Sources {
			for _, it := range in.bySource[src.ID] {
				if nearest.IsZero() || older == it.PublishedAt.After(nearest) {
					nearest = it.PublishedAt
				}
			}
		}
	}
	return nearest, nil
}

// Latest returns the end of feed's latest block that has ended by now with
// a story in it the filters let through. Like Nearest, it looks back up to
// a year, and returns zero if there's none in that time.
func Latest(ctx context.Context, st *store.Store, feed store.Feed, now time.Time) (time.Time, error) {
	settings, err := st.GetSettings(ctx)
	if err != nil {
		return time.Time{}, err
	}
	last := builder.LastRun(feed, settings.Timezone, now)
	if last.IsZero() {
		return time.Time{}, nil
	}
	// The nearest block before the one after it is the latest, or older.
	return Nearest(ctx, st, feed, builder.BlockOf(feed, settings.Timezone, last.Add(time.Second)), true)
}

// stories are a feed's stories in a period that the filters let through,
// with its layout and settings.
type stories struct {
	groups    []store.Group // the feed's sections, with their sources
	settings  store.Settings
	bySource  map[int64][]store.Item // each source's, newest first
	preferred map[int64]bool         // the IDs of stories a prefer filter matches
}

// load gets feed's stories in period that the filters let through, with
// the account's settings.
func load(ctx context.Context, st *store.Store, feed store.Feed, settings store.Settings, period store.Period) (*stories, error) {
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
	in := &stories{groups: store.Arrange(feed, sections, sources), settings: settings,
		bySource: map[int64][]store.Item{}, preferred: map[int64]bool{}}
	for _, it := range items {
		in.bySource[it.SourceID] = append(in.bySource[it.SourceID], it)
	}
	// Filters come first, so the caps count only stories that would be shown.
	for _, src := range sources {
		active := store.Active(filters, feedChoices, sourceChoices[src.ID])
		if len(active) == 0 {
			continue
		}
		var kept []store.Item
		for _, it := range in.bySource[src.ID] {
			if passes(active, it) {
				kept = append(kept, it)
				if slices.ContainsFunc(active, func(f store.Filter) bool { return f.Prefers(it) }) {
					in.preferred[it.ID] = true
				}
			}
		}
		in.bySource[src.ID] = kept
	}
	return in, nil
}

// Act gives each story what can be done with it, beside its headline, and a
// note on where it stands for its meta line: act returns both for a story,
// given it, and stops at the first error.
func (d *Digest) Act(act func(e Entry) (htmltemplate.HTML, string, error)) error {
	for _, sec := range d.Sections {
		for j := range sec.Entries {
			e := &sec.Entries[j]
			var err error
			if e.Actions, e.Note, err = act(*e); err != nil {
				return err
			}
		}
	}
	return nil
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

// section turns one of the feed's sections into a Section. Each source is
// capped at its own number, keeping the stories that come first (see first),
// and the section's stories are in the account's story order (see order).
func (d *Digest) section(in *stories, g store.Group) Section {
	sec := Section{ID: g.Section.ID, Name: g.Section.Name}
	var shown []placed
	for i, src := range g.Sources {
		for _, it := range first(in.bySource[src.ID], src.MaxPerSource, in.preferred) {
			shown = append(shown, placed{it, i, src.DisplayName()})
		}
	}
	order(shown, in.settings.StoryOrder, in.preferred)
	for _, p := range shown {
		sec.Entries = append(sec.Entries, Entry{
			ID:      p.item.ID,
			Source:  p.source,
			Title:   p.item.Title,
			Link:    p.item.Link,
			Summary: Excerpt(p.item.Summary),
			Meta:    d.meta(p.source, p.item),
		})
		d.itemCount++
	}
	return sec
}

// placed is a story to show in a section, with its source's place in the
// section and its name.
type placed struct {
	item   store.Item
	at     int
	source string
}

// order sorts a section's stories by the keys of the story order that are
// on, the first deciding and each next one breaking its ties. Stories still
// tied stay as they are: each source's in turn, newest first.
func order(stories []placed, keys []store.SortKey, preferred map[int64]bool) {
	rank := func(p placed) int {
		if preferred[p.item.ID] {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(stories, func(a, b placed) int {
		for _, k := range keys {
			if !k.On {
				continue
			}
			var c int
			switch k.Key {
			case store.ByPrefer:
				c = cmp.Compare(rank(a), rank(b))
			case store.BySource:
				c = cmp.Compare(a.at, b.at)
			case store.NewestFirst:
				c = b.item.PublishedAt.Compare(a.item.PublishedAt)
			case store.OldestFirst:
				c = a.item.PublishedAt.Compare(b.item.PublishedAt)
			}
			if c != 0 {
				return c
			}
		}
		return 0
	})
}

// first returns the n stories of items that come first, in their order in
// items, or all of them if n is zero. Stories a prefer filter matches come
// before the rest, and the newest come first within each.
func first(items []store.Item, n int, preferred map[int64]bool) []store.Item {
	if n == 0 || len(items) <= n {
		return items
	}
	rank := func(it store.Item) int {
		if preferred[it.ID] {
			return 0
		}
		return 1
	}
	ranked := slices.Clone(items)
	slices.SortFunc(ranked, func(a, b store.Item) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), b.PublishedAt.Compare(a.PublishedAt), cmp.Compare(b.ID, a.ID))
	})
	kept := map[int64]bool{}
	for _, it := range ranked[:n] {
		kept[it.ID] = true
	}
	return slices.DeleteFunc(slices.Clone(items), func(it store.Item) bool { return !kept[it.ID] })
}

// meta is a story's meta line: its source, its author if it has one, and when
// it was published.
func (d *Digest) meta(source string, it store.Item) string {
	parts := []string{source}
	if it.Author != "" {
		parts = append(parts, it.Author)
	}
	return strings.Join(append(parts, d.dates.DateTime(it.PublishedAt)), " · ")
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

// view is what the digest's templates receive.
type view struct {
	Feed     string
	Subject  string
	Date     string
	Count    int
	Sections []Section

	FeedLink     string
	Older, Newer *Step
}

func (d *Digest) view() view {
	return view{d.Feed.Name, d.Subject(), d.Date, d.itemCount, d.Sections, d.feedLink, d.older, d.newer}
}

// Render renders the digest as a whole page, for email.
func (d *Digest) Render() (Rendered, error) {
	var htmlBuf, textBuf bytes.Buffer
	if err := htmlTmpl.Execute(&htmlBuf, d.view()); err != nil {
		return Rendered{}, fmt.Errorf("render html: %w", err)
	}
	if err := textTmpl.Execute(&textBuf, d.view()); err != nil {
		return Rendered{}, fmt.Errorf("render text: %w", err)
	}
	return Rendered{Subject: d.Subject(), HTML: htmlBuf.String(), Text: textBuf.String()}, nil
}

// Content renders just the edition's content, without the page or styles
// the email wraps it in, to show inside another page.
func (d *Digest) Content() (htmltemplate.HTML, error) {
	var buf bytes.Buffer
	if err := htmlTmpl.ExecuteTemplate(&buf, "edition", d.view()); err != nil {
		return "", fmt.Errorf("render html: %w", err)
	}
	return htmltemplate.HTML(buf.String()), nil
}
