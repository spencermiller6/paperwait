// Package config exports a whole myfeed setup (settings, imported themes,
// feeds, their sections and sources) as JSON, and imports it again, for backups, moving
// between machines or keeping it in git. What myfeed learns by itself, such
// as fetched stories and editions, isn't included, except each source's own
// title, which keeps the file readable.
package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"myfeed/internal/builder"
	"myfeed/internal/builder/schedule"
	"myfeed/internal/reader/theme"
	"myfeed/internal/store"
)

// Version is written to every file, so the format can change later.
const Version = 1

// maxLimit bounds every stories-per-source value, as in the web UI.
const maxLimit = 100

type Config struct {
	Version  int      `json:"version"`
	Settings Settings `json:"settings"`
	Themes   []Theme  `json:"themes,omitempty"`
	Filters  []Filter `json:"filters,omitempty"` // every filter, available to every feed and source
	Fields   []Field  `json:"fields,omitempty"`  // every field, in order
	Feeds    []Feed   `json:"feeds,omitempty"`   // left out of a settings-only file
}

// SettingsOnly is cfg without its feeds: the settings, themes, filters and
// fields, to share how myfeed looks and works without the subscriptions.
func (cfg Config) SettingsOnly() Config {
	cfg.Feeds = nil
	return cfg
}

// A Field is something every source can have a value for. Fills is what a
// source shows without a value of its own: "author" for the author its feed
// reports, or empty for nothing.
type Field struct {
	Name  string `json:"name"`
	Fills string `json:"fills,omitempty"`
}

// Empty settings are left as they are on import.
type Settings struct {
	MaxPerSource int    `json:"maxPerSource,omitempty"`
	Theme        string `json:"theme,omitempty"` // "auto", a built-in theme or one of Themes, by its slug
	CustomCSS    string `json:"customCss,omitempty"`
}

// A Theme is an imported Base16 colour scheme, with its colours base00 to
// base0F. Its slug comes from its name.
type Theme struct {
	Name    string            `json:"name"`
	Author  string            `json:"author,omitempty"`
	Variant string            `json:"variant,omitempty"` // "light" or "dark"
	Palette map[string]string `json:"palette"`
}

// A Feed's sources and sections are its top level; a zero MaxPerSource
// means it uses Settings. FilterChoices turn filters, by name, on or off for
// the feed.
type Feed struct {
	Name          string          `json:"name"`
	Schedule      string          `json:"schedule,omitempty"` // 5-field cron; empty for daily at 06:00
	Timezone      string          `json:"timezone,omitempty"` // defaults to UTC
	MaxPerSource  int             `json:"maxPerSource,omitempty"`
	SortSources   string          `json:"sortSources,omitempty"`  // "name", or "field:" and a field's name; empty as listed
	SortSections  string          `json:"sortSections,omitempty"` // "name" for A–Z; empty as listed
	Layout        string          `json:"layout,omitempty"`       // "field:" and a field's name to group by it; empty for sections
	FilterChoices map[string]bool `json:"filterChoices,omitempty"`
	Sources       []Source        `json:"sources,omitempty"`
	Sections      []Section       `json:"sections,omitempty"`
}

type Section struct {
	Name     string    `json:"name"`
	Sources  []Source  `json:"sources,omitempty"`
	Sections []Section `json:"sections,omitempty"`
}

// A Source's Title is the name you gave it; FeedTitle is the one the source
// reports, which fetching keeps up to date. Fields are its own values, by
// field name; what the feed reports for them is left out, as fetching
// learns it again. A zero MaxPerSource means it uses
// its feed's. FilterChoices turn filters, by name, on or off for the source.
type Source struct {
	URL           string            `json:"url"`
	Title         string            `json:"title,omitempty"`
	FeedTitle     string            `json:"feedTitle,omitempty"`
	Fields        map[string]string `json:"fields,omitempty"`
	SiteURL       string            `json:"siteUrl,omitempty"`
	MaxPerSource  int               `json:"maxPerSource,omitempty"`
	FilterChoices map[string]bool   `json:"filterChoices,omitempty"`
}

// Export reads the whole setup from the store.
func Export(ctx context.Context, st *store.Store) (Config, error) {
	cfg := Config{Version: Version}
	set, err := st.GetSettings(ctx)
	if err != nil {
		return cfg, err
	}
	cfg.Settings = Settings{MaxPerSource: set.MaxPerSource, Theme: set.Theme, CustomCSS: set.CustomCSS}
	themes, err := st.ListThemes(ctx)
	if err != nil {
		return cfg, err
	}
	for _, t := range themes {
		cfg.Themes = append(cfg.Themes, Theme{Name: t.Name, Author: t.Author, Variant: t.Variant, Palette: t.Palette})
	}
	filters, err := st.ListFilters(ctx)
	if err != nil {
		return cfg, err
	}
	byID := map[int64]store.Filter{}
	for _, fl := range filters {
		byID[fl.ID] = fl
		cfg.Filters = append(cfg.Filters, filterOf(fl))
	}
	// names turns choices into names.
	names := func(c store.Choices) map[string]bool {
		var out map[string]bool
		for id, on := range c {
			choose(&out, byID[id].Name, on)
		}
		return out
	}
	fields, err := st.ListFields(ctx)
	if err != nil {
		return cfg, err
	}
	fieldNames := map[int64]string{}
	for _, fl := range fields {
		fieldNames[fl.ID] = fl.Name
		cfg.Fields = append(cfg.Fields, Field{Name: fl.Name, Fills: string(fl.Fills)})
	}
	feeds, err := st.ListFeeds(ctx)
	if err != nil {
		return cfg, err
	}
	cfg.Feeds = []Feed{}
	for _, f := range feeds {
		sections, err := st.ListSections(ctx, f.ID)
		if err != nil {
			return cfg, err
		}
		sources, err := st.ListSources(ctx, f.ID)
		if err != nil {
			return cfg, err
		}
		feedChoices, err := st.FeedChoices(ctx, f.ID)
		if err != nil {
			return cfg, err
		}
		sourceChoices, err := st.SourceChoices(ctx, f.ID)
		if err != nil {
			return cfg, err
		}
		// decorate adds a source's filter choices.
		decorate := func(src store.Source, out *Source) {
			out.FilterChoices = names(sourceChoices[src.ID])
			for id, v := range src.Values {
				if out.Fields == nil {
					out.Fields = map[string]string{}
				}
				out.Fields[fieldNames[id]] = v
			}
		}
		body := section(store.BuildOutline(sections, sources), decorate)
		feed := Feed{Name: f.Name, Schedule: f.Schedule, Timezone: f.Timezone,
			MaxPerSource: f.MaxPerSource, SortSources: string(f.SortSources), SortSections: string(f.SortSections),
			Sources: body.Sources, Sections: body.Sections}
		feed.FilterChoices = names(feedChoices)
		if id, ok := f.SortSources.FieldID(); ok {
			feed.SortSources = "field:" + fieldNames[id]
		}
		if id, ok := f.Layout.FieldID(); ok {
			feed.Layout = "field:" + fieldNames[id]
		}
		cfg.Feeds = append(cfg.Feeds, feed)
	}
	return cfg, nil
}

func section(o *store.Outline, decorate func(store.Source, *Source)) Section {
	sec := Section{Name: o.Section.Name}
	for _, src := range o.Sources {
		out := Source{URL: src.URL, Title: src.Title, FeedTitle: src.FeedTitle,
			SiteURL: src.SiteURL, MaxPerSource: src.MaxPerSource}
		decorate(src, &out)
		sec.Sources = append(sec.Sources, out)
	}
	for _, child := range o.Children {
		sec.Sections = append(sec.Sections, section(child, decorate))
	}
	return sec
}

// Write writes cfg as indented JSON.
func Write(w io.Writer, cfg Config) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false) // keep URLs with & readable
	return enc.Encode(cfg)
}

// Read parses and checks a file. A misspelled field is an error rather than
// being silently ignored. All problems are reported together.
func Read(r io.Reader) (Config, error) {
	var cfg Config
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("the file isn't valid: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
	if dec.More() {
		return cfg, errors.New("the file isn't valid: it has more than one JSON value")
	}
	if cfg.Version != Version {
		return cfg, fmt.Errorf("configuration version %d isn't supported (expected %d)", cfg.Version, Version)
	}
	if problems := cfg.check(); len(problems) > 0 {
		return cfg, errors.New(strings.Join(problems, "; "))
	}
	return cfg, nil
}

// check normalises the config (trimming names, defaulting time zones) and
// lists everything wrong with it.
func (cfg *Config) check() []string {
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	limit := func(where string, n int) {
		if n < 0 || n > maxLimit {
			fail("%s: maxPerSource should be from 1 to %d, or left out", where, maxLimit)
		}
	}
	limit("settings", cfg.Settings.MaxPerSource)
	if err := theme.CheckCSS(cfg.Settings.CustomCSS); err != nil {
		fail("settings: %v", err)
	}
	for i := range cfg.Themes {
		t := &cfg.Themes[i]
		s := theme.Scheme{Name: t.Name, Author: t.Author, Variant: t.Variant, Palette: t.Palette}
		if err := s.Check(); err != nil {
			fail("theme %q: %v", t.Name, err)
			continue
		}
		*t = Theme{Name: s.Name, Author: strings.TrimSpace(s.Author), Variant: s.Variant, Palette: s.Palette}
	}

	problems = append(problems, checkFilters("filters", cfg.Filters)...)
	fieldNames := map[string]bool{}
	for i := range cfg.Fields {
		fl := &cfg.Fields[i]
		fl.Name = strings.TrimSpace(fl.Name)
		switch key := strings.ToLower(fl.Name); {
		case fl.Name == "":
			fail("field #%d has no name", i+1)
		case fieldNames[key]:
			fail("field %q is listed twice", fl.Name)
		default:
			fieldNames[key] = true
		}
		if !store.Fill(fl.Fills).Valid() {
			fail("field %q: unknown fills %q", fl.Name, fl.Fills)
		}
	}
	feedNames := map[string]bool{}
	for i := range cfg.Feeds {
		f := &cfg.Feeds[i]
		f.Name = strings.TrimSpace(f.Name)
		where := fmt.Sprintf("feed %q", f.Name)
		if f.Name == "" {
			where = fmt.Sprintf("feed #%d", i+1)
			fail("%s has no name", where)
		} else if feedNames[f.Name] {
			fail("%s is listed twice", where)
		}
		feedNames[f.Name] = true
		if f.Timezone = strings.TrimSpace(f.Timezone); f.Timezone == "" {
			f.Timezone = "UTC"
		}
		// Files from before every feed had a schedule leave it out.
		if f.Schedule = strings.TrimSpace(f.Schedule); f.Schedule == "" {
			f.Schedule = schedule.Default
		}
		if err := builder.Validate(f.Schedule, f.Timezone); err != nil {
			fail("%s: %v", where, err)
		}
		limit(where, f.MaxPerSource)
		if name, byField := strings.CutPrefix(f.SortSources, "field:"); byField {
			if f.SortSources = "field:" + strings.TrimSpace(name); f.SortSources == "field:" {
				fail("%s: sortSources names no field", where)
			}
		} else if f.SortSources != "" && f.SortSources != string(store.SortName) {
			fail("%s: unknown sortSources %q", where, f.SortSources)
		}
		if f.SortSections != "" && f.SortSections != string(store.SortName) {
			fail("%s: unknown sortSections %q", where, f.SortSections)
		}
		if name, byField := strings.CutPrefix(f.Layout, "field:"); byField {
			if f.Layout = "field:" + strings.TrimSpace(name); f.Layout == "field:" {
				fail("%s: layout names no field", where)
			}
		} else if f.Layout != "" {
			fail("%s: unknown layout %q", where, f.Layout)
		}

		urls := map[string]bool{}
		var walk func(sources []Source, sections []Section)
		walk = func(sources []Source, sections []Section) {
			for j := range sources {
				src := &sources[j]
				src.URL, src.Title, src.SiteURL = strings.TrimSpace(src.URL), strings.TrimSpace(src.Title), strings.TrimSpace(src.SiteURL)
				src.FeedTitle = strings.TrimSpace(src.FeedTitle)
				if len(src.Fields) > 0 {
					trimmed := map[string]string{}
					for name, v := range src.Fields {
						if name, v = strings.TrimSpace(name), strings.TrimSpace(v); name == "" {
							fail("%s: source %s has a value for a field with no name", where, src.URL)
						} else if v != "" {
							trimmed[name] = v
						}
					}
					src.Fields = trimmed
				}
				switch {
				case !isWebURL(src.URL):
					fail("%s: source %q isn't an http:// or https:// address", where, src.URL)
				case urls[src.URL]:
					fail("%s: source %s is listed twice", where, src.URL)
				}
				urls[src.URL] = true
				if src.SiteURL != "" && !isWebURL(src.SiteURL) {
					fail("%s: the website of %s isn't an http:// or https:// address", where, src.URL)
				}
				limit(where+": source "+src.URL, src.MaxPerSource)
			}
			names := map[string]bool{}
			for j := range sections {
				sec := &sections[j]
				sec.Name = strings.TrimSpace(sec.Name)
				switch key := strings.ToLower(sec.Name); {
				case sec.Name == "":
					fail("%s: a section has no name", where)
				case names[key]:
					fail("%s: section %q is listed twice in the same place", where, sec.Name)
				default:
					names[key] = true
				}
				walk(sec.Sources, sec.Sections)
			}
		}
		walk(f.Sources, f.Sections)
	}
	return problems
}

func isWebURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// Result counts what an import changed.
type Result struct {
	FeedsAdded, FeedsUpdated     int
	SourcesAdded, SourcesUpdated int
}

func (r Result) String() string {
	if r == (Result{}) {
		return "settings, themes, filters and fields; the file has no feeds"
	}
	return fmt.Sprintf("%d %s added, %d updated; %d %s added, %d updated",
		r.FeedsAdded, plural(r.FeedsAdded, "feed", "feeds"), r.FeedsUpdated,
		r.SourcesAdded, plural(r.SourcesAdded, "source", "sources"), r.SourcesUpdated)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// Import makes the store match cfg (as returned by Read) for everything cfg
// lists: the settings, each theme (matched by name), each feed (matched by
// name) and each of its sources
// (matched by URL), along with the sections they're in. It adds and updates
// but never deletes; feeds and sources the file doesn't mention are left as
// they are, and new sources are added after a feed's others. A source's
// FeedTitle is only used until it has been fetched.
func Import(ctx context.Context, st *store.Store, cfg Config) (Result, error) {
	var res Result
	// The chosen theme must be one there will be, which only the store can
	// tell, so check it before changing anything.
	set, err := st.GetSettings(ctx)
	if err != nil {
		return res, err
	}
	if slug := cfg.Settings.Theme; slug != "" && slug != theme.Auto {
		known := false
		if _, builtIn := theme.Find(slug, nil); builtIn {
			known = true
		}
		for _, t := range cfg.Themes {
			known = known || theme.SlugFor(t.Name) == slug
		}
		saved, err := st.ListThemes(ctx)
		if err != nil {
			return res, err
		}
		for _, t := range saved {
			known = known || t.Slug == slug
		}
		if !known {
			return res, fmt.Errorf("settings: there's no theme %q", slug)
		}
	}
	// So must every filter a choice is about.
	fi, err := newFilterImport(ctx, st)
	if err != nil {
		return res, err
	}
	if problems := fi.checkChoices(cfg); len(problems) > 0 {
		return res, errors.New(strings.Join(problems, "; "))
	}
	if err := fi.saveFilters(ctx, cfg.Filters); err != nil {
		return res, err
	}

	for _, t := range cfg.Themes {
		if err := st.SaveTheme(ctx, store.Theme{Slug: theme.SlugFor(t.Name), Name: t.Name, Author: t.Author,
			Variant: t.Variant, Palette: t.Palette}); err != nil {
			return res, err
		}
	}
	if cfg.Settings.MaxPerSource > 0 {
		set.MaxPerSource = cfg.Settings.MaxPerSource
	}
	if cfg.Settings.Theme != "" {
		set.Theme = cfg.Settings.Theme
	}
	if cfg.Settings.CustomCSS != "" {
		set.CustomCSS = cfg.Settings.CustomCSS
	}
	if err := st.SaveSettings(ctx, set); err != nil {
		return res, err
	}
	// Fields are matched by name, ignoring case. A new one fills what the
	// file says, unless another field already does.
	saved, err := st.ListFields(ctx)
	if err != nil {
		return res, err
	}
	fieldIDs, filled := map[string]int64{}, map[store.Fill]bool{}
	for _, fl := range saved {
		fieldIDs[strings.ToLower(fl.Name)] = fl.ID
		filled[fl.Fills] = true
	}
	for _, fc := range cfg.Fields {
		if _, ok := fieldIDs[strings.ToLower(fc.Name)]; ok {
			continue
		}
		fills := store.Fill(fc.Fills)
		if filled[fills] {
			fills = store.FillNone
		}
		fl, err := st.CreateField(ctx, fc.Name, fills)
		if err != nil {
			return res, err
		}
		fieldIDs[strings.ToLower(fl.Name)], filled[fills] = fl.ID, true
	}
	// field finds a field by name, adding it if the file only uses it.
	field := func(name string) (int64, error) {
		if id, ok := fieldIDs[strings.ToLower(name)]; ok {
			return id, nil
		}
		fl, err := st.EnsureField(ctx, name)
		fieldIDs[strings.ToLower(name)] = fl.ID
		return fl.ID, err
	}

	for _, fc := range cfg.Feeds {
		f, err := st.GetFeed(ctx, fc.Name)
		switch {
		case errors.Is(err, store.ErrNotFound):
			if f, err = st.CreateFeed(ctx, fc.Name, fc.Schedule, fc.Timezone); err != nil {
				return res, err
			}
			res.FeedsAdded++
		case err != nil:
			return res, err
		default:
			if err := st.UpdateFeed(ctx, f.ID, fc.Name, fc.Schedule, fc.Timezone); err != nil {
				return res, err
			}
			res.FeedsUpdated++
		}
		if err := st.SetFeedMaxPerSource(ctx, f.ID, fc.MaxPerSource); err != nil {
			return res, err
		}
		sortSources := store.SortOrder(fc.SortSources)
		if name, byField := strings.CutPrefix(fc.SortSources, "field:"); byField {
			id, err := field(name)
			if err != nil {
				return res, err
			}
			sortSources = store.SortByField(id)
		}
		if err := st.SetFeedSort(ctx, f.ID, sortSources, store.SortOrder(fc.SortSections)); err != nil {
			return res, err
		}
		layout := store.LayoutSections
		if name, byField := strings.CutPrefix(fc.Layout, "field:"); byField {
			id, err := field(name)
			if err != nil {
				return res, err
			}
			layout = store.GroupByField(id)
		}
		if err := st.SetFeedLayout(ctx, f.ID, layout); err != nil {
			return res, err
		}
		if len(fc.FilterChoices) > 0 {
			saved, err := st.FeedChoices(ctx, f.ID)
			if err == nil {
				err = st.SetFeedChoices(ctx, f.ID, merge(saved, fi.resolve(fc.FilterChoices)))
			}
			if err != nil {
				return res, err
			}
		}

		saved, err := st.ListSources(ctx, f.ID)
		if err != nil {
			return res, err
		}
		byURL := map[string]int64{}
		for _, src := range saved {
			byURL[src.URL] = src.ID
		}
		feedTitles := map[string]string{}
		var walk func(path []string, sources []Source, sections []Section) error
		walk = func(path []string, sources []Source, sections []Section) error {
			sectionID, err := st.EnsureSection(ctx, f.ID, path)
			if err != nil {
				return err
			}
			for _, sc := range sources {
				if sc.FeedTitle != "" {
					feedTitles[sc.URL] = sc.FeedTitle
				}
				var values map[int64]string
				for name, v := range sc.Fields {
					id, err := field(name)
					if err != nil {
						return err
					}
					if values == nil {
						values = map[int64]string{}
					}
					values[id] = v
				}
				fields := store.SourceFields{URL: sc.URL, Title: sc.Title, Values: values, SiteURL: sc.SiteURL,
					SectionID: sectionID, MaxPerSource: sc.MaxPerSource}
				if id, ok := byURL[sc.URL]; ok {
					if _, err := st.EditSources(ctx, f.ID, []store.SourceEdit{{ID: id, SourceFields: fields}}); err != nil {
						return err
					}
					res.SourcesUpdated++
				} else {
					if _, err := st.AddSource(ctx, f.ID, fields); err != nil {
						return err
					}
					res.SourcesAdded++
				}
			}
			for _, sec := range sections {
				if err := walk(append(path[:len(path):len(path)], sec.Name), sec.Sources, sec.Sections); err != nil {
					return err
				}
			}
			return nil
		}
		if err := walk(nil, fc.Sources, fc.Sections); err != nil {
			return res, fmt.Errorf("feed %q: %w", fc.Name, err)
		}
		if err := fi.importSources(ctx, f, fc, feedTitles); err != nil {
			return res, fmt.Errorf("feed %q: %w", fc.Name, err)
		}
	}
	return res, nil
}
