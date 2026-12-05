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
	Meta    string // "Author · Sep 19, 08:15"
	Save    string // where its Save button posts to, if it has one
	Saved   bool
	Folder  string   // the one it's saved in, if it's saved
	Folders []string // every folder, to file it in
}

// Menu is the story's folder menu, for once it's saved.
func (e Entry) Menu() FolderMenu {
	return FolderMenu{Action: e.Save, Current: e.Folder, Folders: e.Folders, Unsave: true}
}

// SourceGroup holds the entries of one source.
type SourceGroup struct {
	ID      int64
	Source  string
	Link    string // where its heading links to, if anywhere
	Entries []Entry
}

// Section is one of the feed's sections: its own sources' stories, then the
// sections inside it. The top of the feed is a Section with Level 0 and no
// Name; its children have Level 1, and so on.
type Section struct {
	ID       int64
	Name     string
	Link     string // where its heading links to, if anywhere
	Level    int
	Sources  []SourceGroup
	Sections []Section
}

// Digest is a single edition of a feed.
type Digest struct {
	Feed      store.Feed
	Part      string // the section or source it's an edition of, if only one
	Date      string
	Period    store.Period // when the stories in it were published
	Body      Section
	itemCount int
	dates     Dates // how its stories' times are shown

	// On the web: where the masthead links, and the editions either side.
	feedLink, dateLink string
	older, newer       *Step
}

// A Step is a link to the edition before or after one.
type Step struct {
	URL   string
	Label string // "Tue Oct 20, 06:00"
}

// Around sets, for the web, where the masthead links: feed for the feed's
// name, and date for the date line ("" for none, as in email). Older and
// newer are the editions either side, nil if there's none; they show as
// arrows either side of the date.
func (d *Digest) Around(feed, date string, older, newer *Step) {
	d.feedLink, d.dateLink, d.older, d.newer = feed, date, older, newer
}

// Count is how many stories the edition has.
func (d *Digest) Count() int { return d.itemCount }

// A Part is one section or source of a feed, to make an edition of just
// that: every story it has in the block, with no caps. A section's includes
// the sections inside it.
type Part struct {
	SectionID int64
	SourceID  int64
}

// Build collects the stories of feed's block ending at blockEnd into a
// Digest, dated by it.
func Build(ctx context.Context, st *store.Store, feed store.Feed, blockEnd time.Time) (*Digest, error) {
	return build(ctx, st, feed, blockEnd, Part{})
}

// BuildPart is Build for one part of the feed. It returns store.ErrNotFound
// if the feed has no such section or source.
func BuildPart(ctx context.Context, st *store.Store, feed store.Feed, blockEnd time.Time, part Part) (*Digest, error) {
	return build(ctx, st, feed, blockEnd, part)
}

func build(ctx context.Context, st *store.Store, feed store.Feed, blockEnd time.Time, part Part) (*Digest, error) {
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
	if part == (Part{}) {
		d.Body = d.section(in.outline, 0, in.bySource, in.settings.MaxPerSection, loc)
		return d, nil
	}
	// One part has every story, with no caps.
	node, name, err := in.part(part)
	if err != nil {
		return nil, err
	}
	node.Walk(func(n *store.Outline, _ int) { clearCaps(n) })
	clearCaps(node)
	d.Part = name
	if part.SectionID != 0 {
		d.Body.Sections = []Section{d.section(node, 1, in.bySource, 0, loc)}
	} else {
		d.Body = d.section(node, 0, in.bySource, 0, loc)
	}
	return d, nil
}

// clearCaps takes away the caps of a section's own sources.
func clearCaps(n *store.Outline) {
	for i := range n.Sources {
		n.Sources[i].MaxPerSource = 0
	}
}

// Nearest returns the end of the nearest block before the one ending at
// blockEnd, or after it unless older, in which the feed (or just one part of
// it, unless part is zero) has a story the filters let through. It looks up
// to a year away, and returns zero if there's none in that time.
func Nearest(ctx context.Context, st *store.Store, feed store.Feed, blockEnd time.Time, part Part, older bool) (time.Time, error) {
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
	if part != (Part{}) {
		if node, _, err = in.part(part); err != nil {
			return time.Time{}, err
		}
	}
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
	outline  *store.Outline
	settings store.Settings
	bySource map[int64][]store.Item // each source's, newest first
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
	in := &stories{outline: store.Arrange(feed, sections, sources), settings: settings, bySource: map[int64][]store.Item{}}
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
			}
		}
		in.bySource[src.ID] = kept
	}
	return in, nil
}

// part finds a part of the feed in its outline, as a section with what's
// inside it or a source on its own, and names it. It returns
// store.ErrNotFound if the feed has no such section or source.
func (in *stories) part(part Part) (*store.Outline, string, error) {
	var found *store.Outline
	name := ""
	check := func(n *store.Outline) {
		if part.SectionID != 0 && n.Section.ID == part.SectionID {
			found, name = n, n.Section.Name
		}
		for i, src := range n.Sources {
			if part.SourceID != 0 && src.ID == part.SourceID {
				found, name = &store.Outline{Sources: n.Sources[i : i+1]}, src.DisplayName()
			}
		}
	}
	check(in.outline)
	in.outline.Walk(func(n *store.Outline, _ int) { check(n) })
	if found == nil {
		return nil, "", fmt.Errorf("part %+v: %w", part, store.ErrNotFound)
	}
	return found, name, nil
}

// Link sets where the headings link to: section and source give the
// address for a section's or a source's ID, or "" for none.
func (d *Digest) Link(section, source func(id int64) string) {
	var walk func(s *Section)
	walk = func(s *Section) {
		if s.Level > 0 {
			s.Link = section(s.ID)
		}
		for i := range s.Sources {
			s.Sources[i].Link = source(s.Sources[i].ID)
		}
		for i := range s.Sections {
			walk(&s.Sections[i])
		}
	}
	walk(&d.Body)
}

// Saving gives each story a button to save it for later, and once it's
// saved a menu to file it in a folder or unsave it: action gives the
// address they post to for a story's ID, saved says which stories are
// saved already and in which folder, and folders are every folder.
func (d *Digest) Saving(saved map[int64]string, folders []string, action func(id int64) string) {
	var walk func(s *Section)
	walk = func(s *Section) {
		for i := range s.Sources {
			for j := range s.Sources[i].Entries {
				e := &s.Sources[i].Entries[j]
				e.Save, e.Folders = action(e.ID), folders
				e.Folder, e.Saved = saved[e.ID]
			}
		}
		for i := range s.Sections {
			walk(&s.Sections[i])
		}
	}
	walk(&d.Body)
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
	sec := Section{ID: node.Section.ID, Name: node.Section.Name, Level: level}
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
		group := SourceGroup{ID: src.ID, Source: src.DisplayName()}
		for _, it := range bySource[src.ID] {
			if !keep(it) {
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
		if c := d.section(child, level+1, bySource, perSection, loc); len(c.Sources) > 0 || len(c.Sections) > 0 {
			sec.Sections = append(sec.Sections, c)
		}
	}
	return sec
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
	if d.Part != "" {
		return fmt.Sprintf("%s — %s — %s", d.Feed.Name, d.Part, d.Date)
	}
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
	Part    string
	Subject string
	Date    string
	Count   int
	Body    Section

	FeedLink, DateLink string
	Older, Newer       *Step
}

func (d *Digest) view() view {
	return view{d.Feed.Name, d.Part, d.Subject(), d.Date, d.itemCount, d.Body, d.feedLink, d.dateLink, d.older, d.newer}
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
