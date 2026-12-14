// Package reader is the half of paperwait that presents: it renders a block of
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
	textTmpl = texttemplate.Must(texttemplate.New("digest.txt.tmpl").
			Funcs(texttemplate.FuncMap{"upper": strings.ToUpper, "repeat": strings.Repeat}).
			ParseFS(templates, "templates/digest.txt.tmpl"))
)

const summaryLen = 300

// Excerpt shortens a story's summary to what's shown of it.
func Excerpt(summary string) string { return textutil.Truncate(summary, summaryLen) }

// Entry is one story in a section, with display strings precomputed.
type Entry struct {
	ID      int64 // the stored story's
	Title   string
	Link    string
	Summary string
	Meta    string            // "Author · Sep 19, 08:15"
	Actions htmltemplate.HTML // what can be done with it, beside its headline, if anything
	Note    string            // where it stands, like "Saved in Reading", added to its meta line
}

// SourceGroup holds the entries of one source.
type SourceGroup struct {
	ID      int64
	Source  string
	Entries []Entry
}

// Section is one of the feed's sections: its own sources' stories, then the
// sections inside it. The top of the feed is a Section with Level 0 and no
// Name; its children have Level 1, and so on.
type Section struct {
	ID       int64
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
	period := builder.Block(feed, blockEnd)
	loc, err := time.LoadLocation(feed.Timezone)
	if err != nil {
		loc = time.UTC
	}
	in, err := load(ctx, st, feed, period)
	if err != nil {
		return nil, err
	}
	d := &Digest{
		Feed:   feed,
		Date:   DatesOf(in.settings).Date(blockEnd.In(loc)),
		Period: period,
		dates:  DatesOf(in.settings),
	}
	d.Body = d.section(in, in.outline, 0, loc)
	return d, nil
}

// Nearest returns the end of the nearest block before the one ending at
// blockEnd, or after it unless older, in which the feed has a story the
// filters let through. It looks up to a year away, and returns zero if
// there's none in that time.
func Nearest(ctx context.Context, st *store.Store, feed store.Feed, blockEnd time.Time, older bool) (time.Time, error) {
	period := store.Period{Start: blockEnd, End: blockEnd.AddDate(1, 0, 0)}
	if older {
		start := builder.Block(feed, blockEnd).Start
		period = store.Period{Start: start.AddDate(-1, 0, 0), End: start}
	}
	in, err := load(ctx, st, feed, period)
	if err != nil {
		return time.Time{}, err
	}
	node := in.outline
	var nearest time.Time
	consider := func(n *store.Outline) {
		for _, src := range n.Sources {
			for _, it := range in.bySource[src.ID] {
				if nearest.IsZero() || older == it.PublishedAt.After(nearest) {
					nearest = it.PublishedAt
				}
			}
		}
	}
	consider(node)
	node.Walk(func(n *store.Outline, _ int) { consider(n) })
	if nearest.IsZero() {
		return time.Time{}, nil
	}
	return builder.BlockOf(feed, nearest), nil
}

// stories are a feed's stories in a period that the filters let through,
// with its layout and settings.
type stories struct {
	outline   *store.Outline
	settings  store.Settings
	bySource  map[int64][]store.Item // each source's, newest first
	preferred map[int64]bool         // the IDs of stories a Prefer filter matches
}

func load(ctx context.Context, st *store.Store, feed store.Feed, period store.Period) (*stories, error) {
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
	in := &stories{outline: store.Arrange(feed, sections, sources), settings: settings,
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
	var walk func(s *Section) error
	walk = func(s *Section) error {
		for i := range s.Sources {
			for j := range s.Sources[i].Entries {
				e := &s.Sources[i].Entries[j]
				var err error
				if e.Actions, e.Note, err = act(*e); err != nil {
					return err
				}
			}
		}
		for i := range s.Sections {
			if err := walk(&s.Sections[i]); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(&d.Body)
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
// number first; then the section keeps the settings' MaxPerSection stories
// (zero for every one), whichever of its sources they're from. Either way the
// stories kept are those that come first (see first). The sections inside it
// count their own.
func (d *Digest) section(in *stories, node *store.Outline, level int, loc *time.Location) Section {
	sec := Section{ID: node.Section.ID, Name: node.Section.Name, Level: level}
	var all []store.Item
	for _, src := range node.Sources {
		if src.MaxPerSource > 0 {
			in.bySource[src.ID] = first(in.bySource[src.ID], src.MaxPerSource, in.preferred)
		}
		all = append(all, in.bySource[src.ID]...)
	}
	kept := map[int64]bool{}
	for _, it := range first(all, in.settings.MaxPerSection, in.preferred) {
		kept[it.ID] = true
	}
	for _, src := range node.Sources {
		group := SourceGroup{ID: src.ID, Source: src.DisplayName()}
		for _, it := range in.bySource[src.ID] {
			if !kept[it.ID] {
				continue
			}
			group.Entries = append(group.Entries, Entry{
				ID:      it.ID,
				Title:   it.Title,
				Link:    it.Link,
				Summary: Excerpt(it.Summary),
				Meta:    d.meta(it, loc),
			})
			d.itemCount++
		}
		if len(group.Entries) > 0 {
			sec.Sources = append(sec.Sources, group)
		}
	}
	for _, child := range node.Children {
		if c := d.section(in, child, level+1, loc); len(c.Sources) > 0 || len(c.Sections) > 0 {
			sec.Sections = append(sec.Sections, c)
		}
	}
	return sec
}

// first returns the n stories of items that come first, in their order in
// items, or all of them if n is zero. Stories a Prefer filter matches come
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

func (d *Digest) meta(it store.Item, loc *time.Location) string {
	when := d.dates.DateTime(it.PublishedAt.In(loc))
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

// view is what the digest's templates receive.
type view struct {
	Feed    string
	Subject string
	Date    string
	Count   int
	Body    Section

	FeedLink     string
	Older, Newer *Step
}

func (d *Digest) view() view {
	return view{d.Feed.Name, d.Subject(), d.Date, d.itemCount, d.Body, d.feedLink, d.older, d.newer}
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
