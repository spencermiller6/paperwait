package config

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"paperwait/internal/store"
)

func newStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := openAccount(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	st.SaveSettings(ctx, store.Settings{SkipEmpty: true, Timezone: "Europe/London"})
	f, _ := st.CreateFeed(ctx, "Morning", "0 6 * * *")
	music, _ := st.CreateSection(ctx, f.ID, 0, "Music")
	bass, _ := st.CreateSection(ctx, f.ID, music.ID, "Bass")
	st.CreateSection(ctx, f.ID, 0, "Empty")
	st.SetFeedSort(ctx, f.ID, store.SortName, store.SortName)
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://top?a=1&b=2", Title: "Top", SiteURL: "http://top/"})
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://bass", SectionID: bass.ID, MaxPerSource: 2})
	srcs, _ := st.ListSources(ctx, f.ID)
	st.RecordFetch(ctx, srcs[1].ID, "Bass Weekly", "Bassist", "", nil)
	st.CreateFeed(ctx, "Evening", "0 18 * * *")

	cfg, err := Export(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Write(&buf, cfg); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{`"version": 1`, `"skipEmpty": true`, `"maxPerSource": 2`, `"url": "http://top?a=1&b=2"`, `"name": "Empty"`, `"timezone": "Europe/London"`, `"feedTitle": "Bass Weekly"`,
		`"sortSources": "name"`, `"sortSections": "name"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output should contain %s:\n%s", want, out)
		}
	}

	if strings.Contains(out, "Bassist") {
		t.Error("the author a feed reports should be left out, as fetching learns it again")
	}

	// Importing into an empty store rebuilds the same setup.
	read, err := Read(strings.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	fresh := newStore(t)
	res, err := Import(ctx, fresh, read)
	if err != nil {
		t.Fatal(err)
	}
	if res != (Result{FeedsAdded: 2, SourcesAdded: 2}) {
		t.Errorf("result %+v", res)
	}
	again, _ := Export(ctx, fresh)
	if !reflect.DeepEqual(again, cfg) {
		t.Errorf("round trip differs:\ngot  %+v\nwant %+v", again, cfg)
	}

	// The source shows the imported title until it's fetched.
	fs, _ := fresh.GetFeed(ctx, "Morning")
	freshSrcs, _ := fresh.ListSources(ctx, fs.ID)
	if freshSrcs[1].DisplayName() != "Bass Weekly" {
		t.Errorf("imported feed title: %+v", freshSrcs[1])
	}
	fresh.RecordFetch(ctx, freshSrcs[1].ID, "Bass Monthly", "", "", nil)
	Import(ctx, fresh, read)
	if freshSrcs, _ = fresh.ListSources(ctx, fs.ID); freshSrcs[1].FeedTitle != "Bass Monthly" {
		t.Errorf("an import replaced a fetched title: %+v", freshSrcs[1])
	}
	fresh.RecordFetch(ctx, freshSrcs[1].ID, "Bass Weekly", "", "", nil)

	// Importing the same file again changes nothing but counts updates.
	if res, _ := Import(ctx, fresh, read); res != (Result{FeedsUpdated: 2, SourcesUpdated: 2}) {
		t.Errorf("second import %+v", res)
	}
	if again, _ := Export(ctx, fresh); !reflect.DeepEqual(again, cfg) {
		t.Error("a second import changed the setup")
	}
}

func TestImportMerges(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	st.SaveSettings(ctx, store.Settings{SkipEmpty: true})
	f, _ := st.CreateFeed(ctx, "Morning", "")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://kept", Title: "Not in the file"})
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://moved", Title: "Old", MaxPerSource: 3})
	st.CreateFeed(ctx, "Untouched", "0 7 * * *")

	cfg, err := Read(strings.NewReader(`{"version": 1, "settings": {},
		"feeds": [{"name": "Morning", "schedule": "0 6 * * 1-5",
			"sections": [{"name": "News", "sources": [{"url": "http://moved"}, {"url": "http://new", "maxPerSource": 1}]}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := Import(ctx, st, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res != (Result{FeedsUpdated: 1, SourcesAdded: 1, SourcesUpdated: 1}) {
		t.Errorf("result %+v", res)
	}

	// Settings the file leaves out keep their value; the feed and the sources
	// it lists match the file; nothing else changes.
	if set, _ := st.GetSettings(ctx); !set.SkipEmpty {
		t.Error("a setting the file leaves out was changed")
	}
	f, _ = st.GetFeed(ctx, "Morning")
	if f.Schedule != "0 6 * * 1-5" {
		t.Errorf("feed %+v", f)
	}
	srcs, _ := st.ListSources(ctx, f.ID)
	got := map[string]store.Source{}
	for _, s := range srcs {
		got[s.URL] = s
	}
	if len(srcs) != 3 || got["http://kept"].Title != "Not in the file" ||
		got["http://moved"].SectionName() != "News" || got["http://moved"].Title != "" || got["http://moved"].MaxPerSource != 0 ||
		got["http://new"].SectionName() != "News" || got["http://new"].MaxPerSource != 1 {
		t.Errorf("sources %+v", srcs)
	}
	if u, _ := st.GetFeed(ctx, "Untouched"); u.Schedule != "0 7 * * *" {
		t.Errorf("a feed not in the file changed: %+v", u)
	}
}

func TestSettingsOnly(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	st.SaveSettings(ctx, store.Settings{SkipEmpty: true, CustomCSS: "p { color: red }", Home: "saved", Help: "hide"})
	f, _ := st.CreateFeed(ctx, "F", "")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://a"})
	cfg, err := Export(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	Write(&buf, cfg.SettingsOnly())
	if strings.Contains(buf.String(), `"feeds"`) {
		t.Errorf("a settings-only file shouldn't mention feeds:\n%s", buf.String())
	}
	if len(cfg.Feeds) != 1 {
		t.Error("SettingsOnly shouldn't change the config it's called on")
	}

	read, err := Read(&buf)
	if err != nil {
		t.Fatal(err)
	}
	fresh := newStore(t)
	res, err := Import(ctx, fresh, read)
	if err != nil || res != (Result{}) {
		t.Fatalf("import: %+v, %v", res, err)
	}
	if set, _ := fresh.GetSettings(ctx); !set.SkipEmpty || set.CustomCSS != "p { color: red }" || set.Home != "saved" || set.Help != "hide" {
		t.Errorf("settings %+v", set)
	}
	// Turning it off is imported too, while leaving it out changes nothing.
	off, _ := Read(strings.NewReader(`{"version": 1, "settings": {"skipEmpty": false}}`))
	Import(ctx, fresh, off)
	if set, _ := fresh.GetSettings(ctx); set.SkipEmpty {
		t.Error("skipEmpty false should turn it off")
	}
	fresh.SaveSettings(ctx, store.Settings{SkipEmpty: true})
	none, _ := Read(strings.NewReader(`{"version": 1, "settings": {}}`))
	Import(ctx, fresh, none)
	if set, _ := fresh.GetSettings(ctx); !set.SkipEmpty {
		t.Error("leaving skipEmpty out should keep it")
	}
	if feeds, _ := fresh.ListFeeds(ctx); len(feeds) != 0 {
		t.Errorf("feeds %+v", feeds)
	}
}

func TestReadRejects(t *testing.T) {
	for _, tt := range []struct{ file, want string }{
		{`nope`, "the file isn't valid: invalid character"},
		{`{"version": 2, "feeds": []}`, "version 2 isn't supported"},
		{`{"version": 1, "feeds": []} {}`, "more than one JSON value"},
		{`{"version": 1, "settings": {"home": "add"}}`, `settings: home should be "editions", "saved", "feeds", "filters", "settings" or "feed:" and a pinned feed's name, or left out`},
		{`{"version": 1, "settings": {"home": "feed:News"}, "feeds": [{"name": "News"}]}`, `settings: home names the feed "News", which the file doesn't list as pinned`},
		{`{"version": 1, "settings": {"help": "some"}}`, `settings: help should be "show" or "hide", or left out`},
		{`{"version": 1, "settings": {"timezone": "Mars/Base"}}`, `settings: there's no time zone called "Mars/Base"`},
		{`{"version": 1, "feeds": [
			{"name": " "},
			{"name": "A", "schedule": "every day"},
			{"name": "A", "sources": [{"url": "ftp://x", "maxPerSource": -1}, {"url": "http://y", "siteUrl": "y"}],
			 "sections": [{"name": "S", "sources": [{"url": "http://y"}]}, {"name": "s"}, {"name": ""}]}]}`,
			strings.Join([]string{
				"feed #1 has no name",
				`feed "A": invalid schedule "every day"`,
				`feed "A" is listed twice`,
				`feed "A": source ftp://x: maxPerSource should be`,
				`feed "A": source "ftp://x" isn't an http:// or https:// address`,
				`feed "A": the website of http://y isn't`,
				`feed "A": source http://y is listed twice`,
				`feed "A": section "s" is listed twice in the same place`,
				`feed "A": a section has no name`,
			}, "|")},
		{`{"version": 1, "feeds": [{"name": "A", "sortSources": "field:Author", "sortSections": "newest"}]}`,
			strings.Join([]string{
				`feed "A": unknown sortSources "field:Author"`,
				`feed "A": unknown sortSections "newest"`,
			}, "|")},
	} {
		_, err := Read(strings.NewReader(tt.file))
		if err == nil {
			t.Errorf("%.40s: no error", tt.file)
			continue
		}
		for _, want := range strings.Split(tt.want, "|") {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%.40s: error %q should contain %q", tt.file, err, want)
			}
		}
	}
}

func TestThemesRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	palette := map[string]string{}
	for i, key := range []string{"base00", "base01", "base02", "base03", "base04", "base05", "base06", "base07",
		"base08", "base09", "base0A", "base0B", "base0C", "base0D", "base0E", "base0F"} {
		palette[key] = fmt.Sprintf("#%02x%02x%02x", i*16, i*16, i*16)
	}
	st.SaveTheme(ctx, store.Theme{Slug: "nord", Name: "Nord", Author: "Arctic", Variant: "dark", Palette: palette})
	st.SaveSettings(ctx, store.Settings{Theme: "nord", CustomCSS: "body { margin: 0 }"})

	cfg, _ := Export(ctx, st)
	var buf bytes.Buffer
	Write(&buf, cfg)
	out := buf.String()
	for _, want := range []string{`"theme": "nord"`, `"customCss": "body { margin: 0 }"`, `"name": "Nord"`, `"base0F": "#f0f0f0"`} {
		if !strings.Contains(out, want) {
			t.Errorf("export should contain %s:\n%s", want, out)
		}
	}

	read, err := Read(strings.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	fresh := newStore(t)
	if _, err := Import(ctx, fresh, read); err != nil {
		t.Fatal(err)
	}
	if again, _ := Export(ctx, fresh); !reflect.DeepEqual(again, cfg) {
		t.Errorf("round trip:\ngot  %+v\nwant %+v", again, cfg)
	}

	// The chosen theme must exist: built in, in the file or already imported.
	for _, tt := range []struct {
		theme string
		ok    bool
	}{{"dracula", true}, {"auto", true}, {"nord", true}, {"missing", false}} {
		cfg := Config{Version: Version, Settings: Settings{Theme: tt.theme}}
		_, err := Import(ctx, fresh, cfg)
		if (err == nil) != tt.ok {
			t.Errorf("theme %q: err %v", tt.theme, err)
		}
	}
	if set, _ := fresh.GetSettings(ctx); set.Theme != "nord" {
		t.Errorf("a rejected import changed the theme to %q", set.Theme)
	}

	// Themes and custom CSS are checked like everything else.
	_, err = Read(strings.NewReader(`{"version": 1, "feeds": [], "settings": {"customCss": "</style>"},
		"themes": [{"name": "Bad", "palette": {"base00": "red"}}]}`))
	for _, want := range []string{"the CSS can't contain </style>", `theme "Bad": base00 "red" isn't a hex color`, "base0F is missing"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v should contain %q", err, want)
		}
	}
}

func TestDesignsRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	st.SaveDesign(ctx, store.Design{Slug: "camo", Name: "Camo", Author: "Me", CSS: ":root { --radius: 9px; }"})
	st.SaveSettings(ctx, store.Settings{Design: "camo"})

	cfg, _ := Export(ctx, st)
	var buf bytes.Buffer
	Write(&buf, cfg)
	out := buf.String()
	for _, want := range []string{`"design": "camo"`, `"name": "Camo"`, `"css": ":root { --radius: 9px; }"`} {
		if !strings.Contains(out, want) {
			t.Errorf("export should contain %s:\n%s", want, out)
		}
	}
	if settings := cfg.SettingsOnly(); len(settings.Designs) != 1 || settings.Settings.Design != "camo" {
		t.Errorf("a settings-only file should keep designs: %+v", settings)
	}

	read, err := Read(strings.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	fresh := newStore(t)
	if _, err := Import(ctx, fresh, read); err != nil {
		t.Fatal(err)
	}
	if again, _ := Export(ctx, fresh); !reflect.DeepEqual(again, cfg) {
		t.Errorf("round trip:\ngot  %+v\nwant %+v", again, cfg)
	}

	// The chosen design must exist: built in, in the file or already imported.
	for _, tt := range []struct {
		design string
		ok     bool
	}{{"soft", true}, {"plain", true}, {"camo", true}, {"missing", false}} {
		_, err := Import(ctx, fresh, Config{Version: Version, Settings: Settings{Design: tt.design}})
		if (err == nil) != tt.ok {
			t.Errorf("design %q: err %v", tt.design, err)
		}
	}
	if set, _ := fresh.GetSettings(ctx); set.Design != "camo" {
		t.Errorf("a rejected import changed the design to %q", set.Design)
	}

	// Designs are checked like everything else.
	_, err = Read(strings.NewReader(`{"version": 1, "settings": {}, "designs": [{"name": " ", "css": "a {}"},
		{"name": "Bad", "css": ":root { --ink: red }"}]}`))
	for _, want := range []string{"designs: every design needs a name", `design "Bad": a design can't set --ink`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v should contain %q", err, want)
		}
	}
}

func TestFiltersRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	filters, _ := st.ListFilters(ctx)
	shorts := filters[0]
	shorts.Enabled = true
	st.SaveFilter(ctx, shorts)
	f, _ := st.CreateFeed(ctx, "NFL", "0 6 * * *")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://nfl"})
	srcs, _ := st.ListSources(ctx, f.ID)
	noAds, _ := st.SaveFilter(ctx, store.Filter{Name: "No ads", Action: store.Hide, Field: store.FieldTitle, Match: store.MatchContains, Pattern: "sponsored"})
	top100, _ := st.SaveFilter(ctx, store.Filter{Name: "Top 100", Action: store.Only, Field: store.FieldTitle, Match: store.MatchContains, Pattern: "NFL Top 100"})
	st.SaveFilter(ctx, store.Filter{Name: "Rams first", Action: store.Prefer, Field: store.FieldTitle, Match: store.MatchContains, Pattern: "Rams"})
	st.SetFeedChoices(ctx, f.ID, store.Choices{shorts.ID: false, noAds.ID: true})
	st.SetSourceChoices(ctx, srcs[0].ID, store.Choices{shorts.ID: true, noAds.ID: false, top100.ID: true})

	cfg, _ := Export(ctx, st)
	var buf bytes.Buffer
	Write(&buf, cfg)
	out := buf.String()
	for _, want := range []string{`"filters": [`, `"name": "Hide YouTube Shorts"`, `"pattern": "youtube.com/shorts/"`,
		`"filterChoices": {`, `"Hide YouTube Shorts": false`, `"Hide YouTube Shorts": true`, `"No ads": false`, `"Top 100": true`,
		`"name": "Top 100"`, `"action": "only"`, `"name": "Rams first"`, `"action": "prefer"`} {
		if !strings.Contains(out, want) {
			t.Errorf("export should contain %s:\n%s", want, out)
		}
	}
	if strings.Count(out, `"filters"`) != 1 {
		t.Errorf("every filter is listed once, at the top:\n%s", out)
	}

	read, err := Read(strings.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	fresh := newStore(t)
	if _, err := Import(ctx, fresh, read); err != nil {
		t.Fatal(err)
	}
	if again, _ := Export(ctx, fresh); !reflect.DeepEqual(again, cfg) {
		t.Errorf("round trip:\ngot  %+v\nwant %+v", again, cfg)
	}
	// Importing again matches filters by name instead of adding more.
	Import(ctx, fresh, read)
	if fs, _ := fresh.ListFilters(ctx); len(fs) != 4 {
		t.Errorf("want 4 filters after a second import, got %d", len(fs))
	}

	// Choices must be about filters that exist, in the file or already saved.
	bad := `{"version": 1, "feeds": [{"name": "NFL", "filterChoices": {"Nope": true},
		"sources": [{"url": "http://nfl", "filterChoices": {"Missing": true, "hide youtube shorts": false}}]}]}`
	read, err = Read(strings.NewReader(bad))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Import(ctx, fresh, read)
	for _, want := range []string{`feed "NFL": there's no filter "Nope"`, `source http://nfl: there's no filter "Missing"`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v should contain %q", err, want)
		}
	}
	if err != nil && strings.Contains(err.Error(), "hide youtube shorts") {
		t.Error("filter names are matched ignoring case")
	}
	_, err = Read(strings.NewReader(`{"version": 1, "feeds": [], "filters": [
		{"name": "A", "action": "drop", "field": "link", "match": "contains", "pattern": "x"},
		{"name": "a", "action": "hide", "field": "link", "match": "contains", "pattern": "x"}]}`))
	for _, want := range []string{`filters: filter "A": unknown action "drop"`, `filters: filter "a" is listed twice`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v should contain %q", err, want)
		}
	}
}

// Backups from when feeds could be published only by hand leave out the
// schedule; such a feed comes out daily at 06:00. Ones from when each feed
// had its own time zone have it ignored, with a warning: the account keeps
// its own.
func TestImportWithoutSchedule(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	cfg, err := Read(strings.NewReader(`{"version": 1, "feeds": [{"name": "Old", "timezone": "Europe/Paris"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if w := cfg.Warning(); !strings.Contains(w, `such as "timezone"`) {
		t.Errorf("warning: %q", w)
	}
	if _, err := Import(ctx, st, cfg); err != nil {
		t.Fatal(err)
	}
	if f, err := st.GetFeed(ctx, "Old"); err != nil || f.Schedule != "0 6 * * *" {
		t.Errorf("imported feed = %+v, err=%v", f, err)
	}
	if set, _ := st.GetSettings(ctx); set.Timezone != "UTC" {
		t.Errorf("the account's time zone = %q, want it kept as UTC", set.Timezone)
	}
}

func TestReadIgnoresUnknownFields(t *testing.T) {
	// A field it doesn't know, such as a setting since removed, is ignored
	// and named in the warning; the rest is read.
	cfg, err := Read(strings.NewReader(`{"version": 1, "settings": {"breadcrumbs": "back", "maxPerSection": 4, "home": "saved"},
		"feeds": [{"name": "A", "sources": [{"url": "http://a", "maxPerSouce": 3}]}]}`))
	if err != nil || cfg.Settings.Home != "saved" || len(cfg.Feeds) != 1 || cfg.Feeds[0].Sources[0].URL != "http://a" {
		t.Fatalf("read: %v %+v", err, cfg)
	}
	if w := cfg.Warning(); !strings.Contains(w, `such as "breadcrumbs"`) {
		t.Errorf("warning: %q", w)
	}
	// Other problems are still reported.
	if _, err := Read(strings.NewReader(`{"version": 1, "oops": 1, "settings": {"home": "add"}}`)); err == nil ||
		!strings.Contains(err.Error(), "home should be") {
		t.Errorf("a bad value alongside an unknown field: %v", err)
	}
	if cfg, _ := Read(strings.NewReader(`{"version": 1}`)); cfg.Warning() != "" {
		t.Errorf("warning with nothing unknown: %q", cfg.Warning())
	}
}
