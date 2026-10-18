package config

import (
	"bytes"
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"myfeed/internal/store"
)

func newStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	st.SaveSettings(ctx, store.Settings{MaxPerSource: 7})
	f, _ := st.CreateFeed(ctx, "Morning", "0 6 * * *", "Europe/London")
	st.SetFeedMaxPerSource(ctx, f.ID, 4)
	music, _ := st.CreateSection(ctx, f.ID, 0, "Music")
	bass, _ := st.CreateSection(ctx, f.ID, music.ID, "Bass")
	st.CreateSection(ctx, f.ID, 0, "Empty")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://top?a=1&b=2", Title: "Top", SiteURL: "http://top/"})
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://bass", SectionID: bass.ID, MaxPerSource: 2})
	srcs, _ := st.ListSources(ctx, f.ID)
	st.RecordFetch(ctx, srcs[1].ID, "Bass Weekly", "", nil)
	st.CreateFeed(ctx, "Evening", "", "UTC")

	cfg, err := Export(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Write(&buf, cfg); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{`"version": 1`, `"maxPerSource": 7`, `"url": "http://top?a=1&b=2"`, `"name": "Empty"`, `"timezone": "Europe/London"`, `"feedTitle": "Bass Weekly"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output should contain %s:\n%s", want, out)
		}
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
	fresh.RecordFetch(ctx, freshSrcs[1].ID, "Bass Monthly", "", nil)
	Import(ctx, fresh, read)
	if freshSrcs, _ = fresh.ListSources(ctx, fs.ID); freshSrcs[1].FeedTitle != "Bass Monthly" {
		t.Errorf("an import replaced a fetched title: %+v", freshSrcs[1])
	}
	fresh.RecordFetch(ctx, freshSrcs[1].ID, "Bass Weekly", "", nil)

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
	st.SaveSettings(ctx, store.Settings{MaxPerSource: 7})
	f, _ := st.CreateFeed(ctx, "Morning", "", "UTC")
	st.SetFeedMaxPerSource(ctx, f.ID, 4)
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://kept", Title: "Not in the file"})
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://moved", Title: "Old", MaxPerSource: 3})
	st.CreateFeed(ctx, "Untouched", "0 7 * * *", "UTC")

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
	if set, _ := st.GetSettings(ctx); set.MaxPerSource != 7 {
		t.Errorf("global setting changed to %d", set.MaxPerSource)
	}
	f, _ = st.GetFeed(ctx, "Morning")
	if f.Schedule != "0 6 * * 1-5" || f.Timezone != "UTC" || f.MaxPerSource != 0 {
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

func TestReadRejects(t *testing.T) {
	for _, tt := range []struct{ file, want string }{
		{`nope`, "the file isn't valid: invalid character"},
		{`{"version": 1, "feeds": [], "maxPerSouce": 3}`, `the file isn't valid: unknown field "maxPerSouce"`},
		{`{"version": 2, "feeds": []}`, "version 2 isn't supported"},
		{`{"version": 1, "feeds": []} {}`, "more than one JSON value"},
		{`{"version": 1, "settings": {"maxPerSource": 500}, "feeds": [
			{"name": " "},
			{"name": "A", "schedule": "every day", "timezone": "Mars/Base"},
			{"name": "A", "maxPerSource": -1, "sources": [{"url": "ftp://x"}, {"url": "http://y", "siteUrl": "y"}],
			 "sections": [{"name": "S", "sources": [{"url": "http://y"}]}, {"name": "s"}, {"name": ""}]}]}`,
			strings.Join([]string{
				"settings: maxPerSource should be from 1 to 100, or left out",
				"feed #1 has no name",
				`feed "A": invalid timezone "Mars/Base"`,
				`feed "A" is listed twice`,
				`feed "A": maxPerSource should be`,
				`feed "A": source "ftp://x" isn't an http:// or https:// address`,
				`feed "A": the website of http://y isn't`,
				`feed "A": source http://y is listed twice`,
				`feed "A": section "s" is listed twice in the same place`,
				`feed "A": a section has no name`,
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
