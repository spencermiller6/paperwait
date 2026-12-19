// Package config exports a whole Paperwait setup (settings, imported color
// and CSS themes, feeds, their sections and sources) as JSON, and imports it again, for backups, moving
// between machines or keeping it in git. What Paperwait learns by itself, such
// as fetched stories and editions, isn't included, except each source's own
// title, which keeps the file readable.
package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"paperwait/internal/builder"
	"paperwait/internal/builder/schedule"
	"paperwait/internal/reader/site"
	"paperwait/internal/reader/theme"
	"paperwait/internal/store"
)

// Version is written to every file, so the format can change later.
const Version = 1

// maxLimit bounds every stories value, as in the web UI.
const maxLimit = 100

type Config struct {
	Version  int      `json:"version"`
	Settings Settings `json:"settings"`
	Themes   []Theme  `json:"themes,omitempty"`
	Designs  []Design `json:"designs,omitempty"`
	Filters  []Filter `json:"filters,omitempty"` // every filter, available to every feed and source
	Feeds    []Feed   `json:"feeds,omitempty"`   // left out of a settings-only file

	unknown string // the first field Read didn't recognize, if any
}

// Warning says what Read ignored in the file, if anything.
func (cfg Config) Warning() string {
	if cfg.unknown == "" {
		return ""
	}
	return fmt.Sprintf("This file has fields %s doesn't recognize, such as %s. They were ignored; everything else was imported.",
		site.Name, cfg.unknown)
}

// SettingsOnly is cfg without its feeds: the settings, themes, designs and filters,
// to share how Paperwait looks and works without the subscriptions.
func (cfg Config) SettingsOnly() Config {
	cfg.Feeds = nil
	// A home that's one of the feeds goes with them.
	if strings.HasPrefix(cfg.Settings.Home, store.HomeFeedPrefix) {
		cfg.Settings.Home = ""
	}
	return cfg
}

// Empty settings are left as they are on import.
type Settings struct {
	Theme      string `json:"theme,omitempty"`      // "auto", a built-in color theme or one of Themes, by its slug
	Design     string `json:"design,omitempty"`     // a built-in CSS theme or one of Designs, by its slug
	Home       string `json:"home,omitempty"`       // "editions", "saved", "feeds", "filters", "settings" or "feed:" and a pinned feed's name: the page the site's address opens
	Help       string `json:"help,omitempty"`       // "show" or "hide": whether the web UI shows its help text
	Handles    string `json:"handles,omitempty"`    // "show" or "hide": whether items that can be dragged show their handles
	Backdrop   string `json:"backdrop,omitempty"`   // "off", "blur" or "dim": what happens to the page behind a popup
	DateOrder  string `json:"dateOrder,omitempty"`  // "mdy", "dmy" or "ymd": the order dates are shown in
	Clock      string `json:"clock,omitempty"`      // "12" or "24": how times are shown
	NewSaved   string `json:"newSaved,omitempty"`   // "top" or "bottom": where a newly saved story goes
	PickFolder string `json:"pickFolder,omitempty"` // "on" or "off": whether saving a story opens its folder menu
	Timezone   string `json:"timezone,omitempty"`   // an IANA zone, such as "Europe/Berlin": the one schedules run in
	// Pinned are the item actions shown on items instead of in ⋯ menus, such
	// as "delete". Left out (null), they're left as they are; an empty list
	// unpins them all, so it's always exported.
	Pinned []string `json:"pinned"`
	// StoryOrder is how stories are ordered in each section of an edition:
	// "prefer", "source" and "newest" or "oldest", each once, the first
	// deciding and each next one breaking its ties, after "-" if it's off,
	// like ["source", "newest", "-prefer"].
	StoryOrder []string `json:"storyOrder,omitempty"`
}

// A Theme is an imported Base16 color scheme, with its colors base00 to
// base0F. Its slug comes from its name.
type Theme struct {
	Name    string            `json:"name"`
	Author  string            `json:"author,omitempty"`
	Variant string            `json:"variant,omitempty"` // "light" or "dark"
	Palette map[string]string `json:"palette"`
}

// A Design is an imported CSS theme: its stylesheet, as imported. Its
// slug comes from its name.
type Design struct {
	Name   string `json:"name"`
	Author string `json:"author,omitempty"`
	CSS    string `json:"css"`
}

// A Feed's sections are its top level. FilterChoices turn filters, by name, on or off for
// the feed.
type Feed struct {
	Name          string          `json:"name"`
	Schedule      string          `json:"schedule,omitempty"`     // 5-field cron; empty for daily at 06:00
	SortSources   string          `json:"sortSources,omitempty"`  // "name" for A–Z; empty as listed
	SortSections  string          `json:"sortSections,omitempty"` // "name" for A–Z; empty as listed
	FilterChoices map[string]bool `json:"filterChoices,omitempty"`
	Pinned        bool            `json:"pinned,omitempty"` // pinned to the site's links, in the sidebar
	Sources       []Source        `json:"sources,omitempty"`
	Sections      []Section       `json:"sections,omitempty"`
}

// A Section's Sections are only in files from before sections stopped
// nesting; importing one makes it a section named for both, like "Tech – Go"
// (see store.SectionName).
type Section struct {
	Name     string    `json:"name"`
	Sources  []Source  `json:"sources,omitempty"`
	Sections []Section `json:"sections,omitempty"`
}

// A Source's Title is the name you gave it; FeedTitle is the one the source
// reports, which fetching keeps up to date. MaxPerSource caps its stories
// per edition; zero for no cap of its own. FilterChoices turn filters, by name, on or off for the source.
type Source struct {
	URL           string          `json:"url"`
	Title         string          `json:"title,omitempty"`
	FeedTitle     string          `json:"feedTitle,omitempty"`
	SiteURL       string          `json:"siteUrl,omitempty"`
	MaxPerSource  int             `json:"maxPerSource,omitempty"`
	FilterChoices map[string]bool `json:"filterChoices,omitempty"`
}

// Export reads the whole setup from the store.
func Export(ctx context.Context, st *store.Store) (Config, error) {
	cfg := Config{Version: Version}
	set, err := st.GetSettings(ctx)
	if err != nil {
		return cfg, err
	}
	cfg.Settings = Settings{Theme: set.Theme, Design: set.Design,
		Home: set.Home, Help: set.Help, Handles: set.Handles, Backdrop: set.Backdrop, DateOrder: set.DateOrder, Clock: set.Clock,
		NewSaved: set.NewSaved, PickFolder: set.PickFolder, Pinned: set.Pinned, Timezone: set.Timezone}
	for _, k := range set.StoryOrder {
		cfg.Settings.StoryOrder = append(cfg.Settings.StoryOrder, k.String())
	}
	if cfg.Settings.Pinned == nil {
		cfg.Settings.Pinned = []string{}
	}
	themes, err := st.ListThemes(ctx)
	if err != nil {
		return cfg, err
	}
	for _, t := range themes {
		cfg.Themes = append(cfg.Themes, Theme{Name: t.Name, Author: t.Author, Variant: t.Variant, Palette: t.Palette})
	}
	designs, err := st.ListDesigns(ctx)
	if err != nil {
		return cfg, err
	}
	for _, d := range designs {
		cfg.Designs = append(cfg.Designs, Design{Name: d.Name, Author: d.Author, CSS: d.CSS})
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
	feeds, err := st.ListFeeds(ctx)
	if err != nil {
		return cfg, err
	}
	pins, err := st.PinnedFeeds(ctx)
	if err != nil {
		return cfg, err
	}
	pinned := map[int64]bool{}
	for _, f := range pins {
		pinned[f.ID] = true
	}
	// A pinned feed that's home is named by its name, as IDs aren't kept;
	// one no longer pinned acts as "Editions".
	if id, ok := store.HomeFeedID(set.Home); ok {
		cfg.Settings.Home = store.DefaultSettings.Home
		for _, f := range pins {
			if f.ID == id {
				cfg.Settings.Home = store.HomeFeedPrefix + f.Name
			}
		}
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
		feed := Feed{Name: f.Name, Schedule: f.Schedule,
			SortSources: string(f.SortSources), SortSections: string(f.SortSections)}
		for _, g := range store.Groups(sections, sources) {
			sec := Section{Name: g.Section.Name}
			for _, src := range g.Sources {
				out := Source{URL: src.URL, Title: src.Title, FeedTitle: src.FeedTitle,
					SiteURL: src.SiteURL, MaxPerSource: src.MaxPerSource, FilterChoices: names(sourceChoices[src.ID])}
				sec.Sources = append(sec.Sources, out)
			}
			feed.Sections = append(feed.Sections, sec)
		}
		feed.FilterChoices = names(feedChoices)
		feed.Pinned = pinned[f.ID]
		cfg.Feeds = append(cfg.Feeds, feed)
	}
	return cfg, nil
}

// Write writes cfg as indented JSON.
func Write(w io.Writer, cfg Config) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false) // keep URLs with & readable
	return enc.Encode(cfg)
}

// Read parses and checks a file. Fields it doesn't recognize, such as
// settings since removed, are ignored, and Warning names the first. All
// other problems are reported together.
func Read(r io.Reader) (Config, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	err = decode(data, &cfg, true)
	if field, ok := strings.CutPrefix(fmt.Sprint(err), "json: unknown field "); ok {
		cfg = Config{unknown: field}
		err = decode(data, &cfg, false)
	}
	if err != nil {
		return cfg, err
	}
	if cfg.Version != Version {
		return cfg, fmt.Errorf("configuration version %d isn't supported (expected %d)", cfg.Version, Version)
	}
	if cfg.Version != Version {
		return cfg, fmt.Errorf("configuration version %d isn't supported (expected %d)", cfg.Version, Version)
	}
	if problems := cfg.check(); len(problems) > 0 {
		return cfg, errors.New(strings.Join(problems, "; "))
	}
	return cfg, nil
}

// decode reads data, a single JSON value, into cfg; strict makes an unknown
// field an error.
func decode(data []byte, cfg *Config, strict bool) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(cfg); err != nil {
		if !strict || !strings.HasPrefix(err.Error(), "json: unknown field ") {
			err = fmt.Errorf("the file isn't valid: %s", strings.TrimPrefix(err.Error(), "json: "))
		}
		return err
	}
	if dec.More() {
		return errors.New("the file isn't valid: it has more than one JSON value")
	}
	return nil
}

// check normalizes the config (trimming names and the time zone) and
// lists everything wrong with it.
func (cfg *Config) check() []string {
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	limit := func(where, name string, n int) {
		if n < 0 || n > maxLimit {
			fail("%s: %s should be from 1 to %d, or left out", where, name, maxLimit)
		}
	}
	if _, ok := site.ChoiceName(site.HelpChoices, cfg.Settings.Help); cfg.Settings.Help != "" && !ok {
		fail(`settings: help should be "show" or "hide", or left out`)
	}
	if _, ok := site.ChoiceName(site.HandleChoices, cfg.Settings.Handles); cfg.Settings.Handles != "" && !ok {
		fail(`settings: handles should be "show" or "hide", or left out`)
	}
	if _, ok := site.ChoiceName(site.Backdrops, cfg.Settings.Backdrop); cfg.Settings.Backdrop != "" && !ok {
		fail(`settings: backdrop should be "off", "blur" or "dim", or left out`)
	}
	if _, ok := site.ChoiceName(site.DateOrders, cfg.Settings.DateOrder); cfg.Settings.DateOrder != "" && !ok {
		fail(`settings: dateOrder should be "mdy", "dmy" or "ymd", or left out`)
	}
	if _, ok := site.ChoiceName(site.Clocks, cfg.Settings.Clock); cfg.Settings.Clock != "" && !ok {
		fail(`settings: clock should be "12" or "24", or left out`)
	}
	if _, ok := site.ChoiceName(site.SavedPlaces, cfg.Settings.NewSaved); cfg.Settings.NewSaved != "" && !ok {
		fail(`settings: newSaved should be "top" or "bottom", or left out`)
	}
	if _, ok := site.ChoiceName(site.PickFolders, cfg.Settings.PickFolder); cfg.Settings.PickFolder != "" && !ok {
		fail(`settings: pickFolder should be "on" or "off", or left out`)
	}
	cfg.Settings.Timezone = strings.TrimSpace(cfg.Settings.Timezone)
	if err := builder.CheckTimezone(cfg.Settings.Timezone); cfg.Settings.Timezone != "" && err != nil {
		fail("settings: %v", err)
	}
	for _, a := range cfg.Settings.Pinned {
		if _, ok := site.ChoiceName(site.ItemActions, a); !ok {
			var names []string
			for _, c := range site.ItemActions {
				names = append(names, `"`+c.Value+`"`)
			}
			fail("settings: pinned should list only %s", strings.Join(names, ", "))
			break
		}
	}
	if _, err := store.ParseStoryOrder(cfg.Settings.StoryOrder); cfg.Settings.StoryOrder != nil && err != nil {
		fail("settings: storyOrder: %v", err)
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
	for i := range cfg.Designs {
		d := &cfg.Designs[i]
		d.Name, d.Author = strings.TrimSpace(d.Name), strings.TrimSpace(d.Author)
		if d.Name == "" {
			fail("designs: every CSS theme needs a name")
			continue
		}
		if err := theme.CheckDesign(d.CSS); err != nil {
			fail("CSS theme %q: %v", d.Name, err)
		}
	}

	problems = append(problems, checkFilters("filters", cfg.Filters)...)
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
		// Files from before every feed had a schedule leave it out.
		if f.Schedule = strings.TrimSpace(f.Schedule); f.Schedule == "" {
			f.Schedule = schedule.Default
		}
		// Whether a schedule runs doesn't depend on the zone it runs in.
		if err := builder.Validate(f.Schedule, "UTC"); err != nil {
			fail("%s: %v", where, err)
		}
		if f.SortSources != "" && f.SortSources != string(store.SortName) {
			fail("%s: unknown sortSources %q", where, f.SortSources)
		}
		if f.SortSections != "" && f.SortSections != string(store.SortName) {
			fail("%s: unknown sortSections %q", where, f.SortSections)
		}

		urls := map[string]bool{}
		var walk func(sources []Source, sections []Section)
		walk = func(sources []Source, sections []Section) {
			for j := range sources {
				src := &sources[j]
				src.URL, src.Title, src.SiteURL = strings.TrimSpace(src.URL), strings.TrimSpace(src.Title), strings.TrimSpace(src.SiteURL)
				src.FeedTitle = strings.TrimSpace(src.FeedTitle)
				switch {
				case !builder.IsWebURL(src.URL):
					fail("%s: source %q isn't an http:// or https:// address", where, src.URL)
				case urls[src.URL]:
					fail("%s: source %s is listed twice", where, src.URL)
				}
				urls[src.URL] = true
				if src.SiteURL != "" && !builder.IsWebURL(src.SiteURL) {
					fail("%s: the website of %s isn't an http:// or https:// address", where, src.URL)
				}
				limit(where+": source "+src.URL, "maxPerSource", src.MaxPerSource)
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
	home := cfg.Settings.Home
	if name, isFeed := strings.CutPrefix(home, store.HomeFeedPrefix); isFeed {
		pinned := false
		for _, f := range cfg.Feeds {
			pinned = pinned || (f.Pinned && f.Name == strings.TrimSpace(name))
		}
		if !pinned {
			fail("settings: home names the feed %q, which the file doesn't list as pinned", name)
		}
		cfg.Settings.Home = store.HomeFeedPrefix + strings.TrimSpace(name)
	} else if _, ok := site.ChoiceName(site.HomePages, home); home != "" && !ok {
		fail(`settings: home should be "editions", "saved", "feeds", "filters", "settings" or "feed:" and a pinned feed's name, or left out`)
	}
	return problems
}

// Result counts what an import changed.
type Result struct {
	FeedsAdded, FeedsUpdated     int
	SourcesAdded, SourcesUpdated int
}

func (r Result) String() string {
	if r == (Result{}) {
		return "settings, color and CSS themes and filters; the file has no feeds"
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
// lists: the settings, each theme and design (matched by name), each feed (matched by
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
	// So must the chosen design.
	if slug := cfg.Settings.Design; slug != "" {
		_, known := theme.FindDesign(slug, nil)
		for _, d := range cfg.Designs {
			known = known || theme.DesignSlugFor(d.Name) == slug
		}
		if !known {
			if _, err := st.GetDesign(ctx, slug); errors.Is(err, store.ErrNotFound) {
				return res, fmt.Errorf("settings: there's no CSS theme %q", slug)
			} else if err != nil {
				return res, err
			}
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
	for _, d := range cfg.Designs {
		if err := st.SaveDesign(ctx, store.Design{Slug: theme.DesignSlugFor(d.Name), Name: d.Name, Author: d.Author,
			CSS: d.CSS}); err != nil {
			return res, err
		}
	}
	if cfg.Settings.Theme != "" {
		set.Theme = cfg.Settings.Theme
	}
	if cfg.Settings.Design != "" {
		set.Design = cfg.Settings.Design
	}
	// A feed as home is set once the feeds are in.
	homeFeed, isFeed := strings.CutPrefix(cfg.Settings.Home, store.HomeFeedPrefix)
	if cfg.Settings.Home != "" && !isFeed {
		set.Home = cfg.Settings.Home
	}
	if cfg.Settings.Help != "" {
		set.Help = cfg.Settings.Help
	}
	if cfg.Settings.Handles != "" {
		set.Handles = cfg.Settings.Handles
	}
	if cfg.Settings.Backdrop != "" {
		set.Backdrop = cfg.Settings.Backdrop
	}
	if cfg.Settings.DateOrder != "" {
		set.DateOrder = cfg.Settings.DateOrder
	}
	if cfg.Settings.Clock != "" {
		set.Clock = cfg.Settings.Clock
	}
	if cfg.Settings.NewSaved != "" {
		set.NewSaved = cfg.Settings.NewSaved
	}
	if cfg.Settings.PickFolder != "" {
		set.PickFolder = cfg.Settings.PickFolder
	}
	if cfg.Settings.Pinned != nil {
		set.Pinned = site.PinnedOnly(cfg.Settings.Pinned)
	}
	if cfg.Settings.Timezone != "" {
		set.Timezone = cfg.Settings.Timezone
	}
	if cfg.Settings.StoryOrder != nil {
		set.StoryOrder, _ = store.ParseStoryOrder(cfg.Settings.StoryOrder) // checked by Read
	}
	if err := st.SaveSettings(ctx, set); err != nil {
		return res, err
	}
	for _, fc := range cfg.Feeds {
		f, err := st.GetFeed(ctx, fc.Name)
		switch {
		case errors.Is(err, store.ErrNotFound):
			if f, err = st.CreateFeed(ctx, fc.Name, fc.Schedule); err != nil {
				return res, err
			}
			res.FeedsAdded++
		case err != nil:
			return res, err
		default:
			if err := st.UpdateFeed(ctx, f.ID, fc.Name, fc.Schedule); err != nil {
				return res, err
			}
			res.FeedsUpdated++
		}
		if err := st.SetFeedSort(ctx, f.ID, store.SortOrder(fc.SortSources), store.SortOrder(fc.SortSections)); err != nil {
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
				fields := store.SourceFields{URL: sc.URL, Title: sc.Title, SiteURL: sc.SiteURL,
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
		if err := st.SetFeedPinned(ctx, f.ID, fc.Pinned); err != nil {
			return res, err
		}
		if isFeed && fc.Name == homeFeed {
			set.Home = store.HomeFeed(f.ID)
			if err := st.SaveSettings(ctx, set); err != nil {
				return res, err
			}
		}
	}
	return res, nil
}
