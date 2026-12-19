package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	acc, err := st.AddAccount(context.Background(), "me@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	as := st.As(acc.ID)
	// Tests were written when every database started with this filter.
	if _, err := as.SaveFilter(context.Background(), Filter{Name: "Hide YouTube Shorts", Action: Hide, Field: FieldLink,
		Match: MatchContains, Pattern: "youtube.com/shorts/"}); err != nil {
		t.Fatal(err)
	}
	return as
}

func TestFeedLifecycle(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	f, err := st.CreateFeed(ctx, "Morning", "0 6 * * *")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateFeed(ctx, "Morning", ""); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate feed: got %v, want ErrExists", err)
	}
	if _, err := st.GetFeed(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing feed: got %v, want ErrNotFound", err)
	}

	added, err := st.AddSource(ctx, f.ID, SourceFields{URL: "http://a/feed", Title: "A"})
	if err != nil || !added {
		t.Fatalf("add source: added=%v err=%v", added, err)
	}
	if added, _ := st.AddSource(ctx, f.ID, SourceFields{URL: "http://a/feed", Title: "A"}); added {
		t.Error("duplicate source should not be added")
	}
	if got, _ := st.GetFeed(ctx, "Morning"); got.SourceCount != 1 {
		t.Errorf("SourceCount = %d, want 1", got.SourceCount)
	}
	if got, err := st.GetFeedByID(ctx, f.ID); err != nil || got.Name != "Morning" {
		t.Errorf("GetFeedByID = %+v, err=%v", got, err)
	}
	if _, err := st.GetFeedByID(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing feed by id: got %v, want ErrNotFound", err)
	}

	st.CreateFeed(ctx, "Evening", "")
	if err := st.UpdateFeed(ctx, f.ID, "Evening", ""); !errors.Is(err, ErrExists) {
		t.Errorf("rename onto another feed: got %v, want ErrExists", err)
	}
	if err := st.UpdateFeed(ctx, f.ID, "Dawn", "30 5 * * *"); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetFeedByID(ctx, f.ID); got.Name != "Dawn" || got.Schedule != "30 5 * * *" {
		t.Errorf("after update: %+v", got)
	}
	if err := st.UpdateFeed(ctx, f.ID, "Dawn", ""); err != nil {
		t.Errorf("keeping the same name: %v", err)
	}

	if err := st.DeleteFeed(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
	if srcs, _ := st.ListAllSources(ctx); len(srcs) != 0 {
		t.Errorf("sources should cascade-delete, got %d", len(srcs))
	}
}

// Deleting the feed that's Home makes Editions home, for good: a new feed
// can be given the deleted one's ID, and pinning it shouldn't make it home.
func TestDeleteHomeFeed(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	pin := func(name string) Feed {
		t.Helper()
		f, err := st.CreateFeed(ctx, name, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetFeedPinned(ctx, f.ID, true); err != nil {
			t.Fatal(err)
		}
		return f
	}
	home := func() string {
		t.Helper()
		set, err := st.GetSettings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return set.Home
	}
	pin("First") // keeps the IDs from starting over
	f, other := pin("Morning"), pin("Other")
	set, err := st.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	set.Home = HomeFeed(f.ID)
	if err := st.SaveSettings(ctx, set); err != nil {
		t.Fatal(err)
	}

	if err := st.DeleteFeed(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	if got := home(); got != HomeFeed(f.ID) {
		t.Errorf("home after deleting another feed = %q, want %q", got, HomeFeed(f.ID))
	}
	if err := st.DeleteFeed(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
	if next := pin("Evening"); next.ID != f.ID {
		t.Fatalf("new feed's ID = %d, want the deleted feed's, %d", next.ID, f.ID)
	}
	if got := home(); got != DefaultSettings.Home {
		t.Errorf("home after pinning a new feed with the deleted one's ID = %q, want %q", got, DefaultSettings.Home)
	}
}

func TestPeriodItems(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	f, _ := st.CreateFeed(ctx, "F", "0 6 * * *")
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://a/feed", Title: "A"})
	srcs, _ := st.ListSources(ctx, f.ID)

	six := time.Date(2026, 10, 21, 6, 0, 0, 0, time.UTC)
	add := func(title string, published time.Duration) {
		t.Helper()
		if n, err := st.UpsertItems(ctx, srcs[0].ID, []NewItem{{GUID: title, Title: title, PublishedAt: six.Add(published)}}); err != nil || n != 1 {
			t.Fatalf("upsert %s: n=%d err=%v", title, n, err)
		}
	}
	if n, _ := st.UpsertItems(ctx, srcs[0].ID, []NewItem{{GUID: "x", Title: "x", PublishedAt: six}}); n != 1 {
		t.Fatal("first upsert should insert")
	}
	if n, _ := st.UpsertItems(ctx, srcs[0].ID, []NewItem{{GUID: "x", Title: "x", PublishedAt: six}}); n != 0 {
		t.Errorf("re-upsert inserted %d, want 0", n)
	}
	st.db.Exec(`DELETE FROM items`)

	add("edge", 0)
	add("yesterday", -2*time.Hour)
	add("start", -24*time.Hour) // when the period starts, so not in it
	add("old", -30*time.Hour)
	add("tomorrow", time.Minute)
	items, err := st.PeriodItems(ctx, f.ID, Period{Start: six.Add(-24 * time.Hour), End: six})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range items {
		got = append(got, it.Title)
	}
	if strings.Join(got, ",") != "edge,yesterday" {
		t.Errorf("period: %v", got)
	}
	if oldest, ok, _ := st.OldestStory(ctx, f.ID); !ok || !oldest.Equal(six.Add(-30*time.Hour)) {
		t.Errorf("oldest story = %v, %v", oldest, ok)
	}
	other, _ := st.CreateFeed(ctx, "Other", "0 6 * * *")
	if _, ok, _ := st.OldestStory(ctx, other.ID); ok {
		t.Error("a feed without stories has no oldest")
	}
}

func TestMigrationDropsEditionsWithoutBlocks(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// Just before every edition had a block.
	migrateTo(t, db, slices.IndexFunc(migrations, func(m migration) bool { return m.code != nil && m.sql == "" }))
	old := filepath.Join(dir, "old.html")
	for _, f := range []string{old, filepath.Join(dir, "old.txt"), filepath.Join(dir, "kept.html")} {
		os.WriteFile(f, nil, 0o644)
	}
	for _, q := range []string{
		`INSERT INTO feeds (id, name, schedule, timezone, created_at) VALUES (1, 'F', '0 6 * * *', 'UTC', 0)`,
		`INSERT INTO sources (id, feed_id, url, created_at) VALUES (1, 1, 'http://a', 0)`,
		`INSERT INTO items (source_id, guid, title, published_at, fetched_at) VALUES (1, 'g', 'T', 50, 50)`,
		`INSERT INTO deliveries (id, series, feed_name, timezone, destination, item_count, sent_at, period_start, period_end, block_end)
			VALUES (1, 1, 'F', 'UTC', '` + old + `', 1, 100, 0, 100, NULL),
			       (2, 1, 'F', 'UTC', '` + filepath.Join(dir, "kept.html") + `', 1, 200, 100, 200, 200)`,
		`INSERT INTO published (feed_id, period_start, period_end, block_end, made_at) VALUES (1, 0, 100, NULL, 100), (1, 100, 200, 200, 200)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, f := range []string{"old.html", "old.txt"} {
		if _, err := os.Stat(filepath.Join(dir, f)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s should be removed: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "kept.html")); err != nil {
		t.Errorf("kept.html should stay: %v", err)
	}
	// Editions are no longer kept at all, but stories are.
	assertNoEditionTables(t, st)
	var items int
	st.db.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&items)
	if items != 1 {
		t.Errorf("stories = %d, want 1", items)
	}
	var on int
	st.db.QueryRow(`PRAGMA foreign_keys`).Scan(&on)
	if on != 1 {
		t.Error("foreign keys should be back on after the migration")
	}
}

func TestEditSources(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	f, _ := st.CreateFeed(ctx, "F", "")
	other, _ := st.CreateFeed(ctx, "Other", "")
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://a/feed"})
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://b/feed"})
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://c/feed"})
	st.AddSource(ctx, other.ID, SourceFields{URL: "http://x/feed"})
	srcs, _ := st.ListSources(ctx, f.ID)
	a, b, c := srcs[0], srcs[1], srcs[2]
	st.RecordFetch(ctx, a.ID, "A's own title", "", "http://a/", nil)
	st.RecordFetch(ctx, b.ID, "B's own title", "", "", nil)
	otherSrcs, _ := st.ListSources(ctx, other.ID)

	// A duplicate URL rolls everything back.
	_, err := st.EditSources(ctx, f.ID, []SourceEdit{
		{ID: c.ID, Remove: true},
		{SourceFields: SourceFields{URL: "http://a/feed"}},
	})
	if !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate: got %v, want ErrExists", err)
	}
	if got, _ := st.ListSources(ctx, f.ID); len(got) != 3 {
		t.Fatalf("failed edit should change nothing, have %d sources", len(got))
	}
	// Sources of other feeds can't be touched.
	if _, err := st.EditSources(ctx, f.ID, []SourceEdit{{ID: otherSrcs[0].ID, SourceFields: SourceFields{URL: "http://y"}}}); !errors.Is(err, ErrNotFound) {
		t.Errorf("other feed's source: got %v, want ErrNotFound", err)
	}

	news, _ := st.CreateSection(ctx, f.ID, "News")
	goID, _ := st.EnsureSection(ctx, f.ID, []string{"Tech", "Go"})
	otherSec, _ := st.CreateSection(ctx, other.ID, "Elsewhere")
	if _, err := st.EditSources(ctx, f.ID, []SourceEdit{{ID: a.ID, SourceFields: SourceFields{URL: "http://a/feed", SectionID: otherSec.ID}}}); !errors.Is(err, ErrNotFound) {
		t.Errorf("other feed's section: got %v, want ErrNotFound", err)
	}

	unfetched, err := st.EditSources(ctx, f.ID, []SourceEdit{
		{ID: a.ID, SourceFields: SourceFields{URL: "http://a/feed", Title: "Mine", SiteURL: "http://a/", SectionID: news.ID}},
		{ID: b.ID, SourceFields: SourceFields{URL: "http://b2/feed", SectionID: goID}},
		{ID: c.ID, Remove: true},
		{SourceFields: SourceFields{URL: "http://c/feed", SiteURL: "http://c/"}}, // re-adding a removed URL is fine
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := st.ListSources(ctx, f.ID)
	if len(got) != 3 || len(unfetched) != 2 || unfetched[0] != b.ID || unfetched[1] != got[2].ID {
		t.Fatalf("sources %+v, unfetched %v", got, unfetched)
	}
	if g := got[0]; g.Title != "Mine" || g.FeedTitle != "A's own title" || g.SiteURL != "http://a/" || g.SectionName != "News" || g.LastFetchedAt.IsZero() {
		t.Errorf("a: %+v", g)
	}
	if g := got[1]; g.URL != "http://b2/feed" || g.SectionName != "Tech – Go" || g.FeedTitle != "" || !g.LastFetchedAt.IsZero() || g.DisplayName() != "http://b2/feed" {
		t.Errorf("b should forget its old feed after a URL change: %+v", g)
	}
	if g := got[2]; g.URL != "http://c/feed" || g.SiteURL != "http://c/" {
		t.Errorf("c: %+v", g)
	}

	// Fetching never overwrites the user's title or website.
	st.RecordFetch(ctx, a.ID, "Renamed upstream", "", "http://elsewhere/", nil)
	got, _ = st.ListSources(ctx, f.ID)
	if g := got[0]; g.DisplayName() != "Mine" || g.FeedTitle != "Renamed upstream" || g.SiteURL != "http://a/" {
		t.Errorf("after fetch: %+v", g)
	}
}

func TestMigrationKeepsFetchedTitles(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// A database from before the source-fields migration.
	for _, q := range []string{migrations[0].sql, "PRAGMA user_version = 1",
		`INSERT INTO feeds (name, created_at) VALUES ('F', 0)`,
		`INSERT INTO sources (feed_id, url, title, created_at) VALUES (1, 'http://a', 'Fetched title', 0)`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srcs, _ := st.ListSources(ctx, 1)
	if len(srcs) != 1 || srcs[0].Title != "" || srcs[0].FeedTitle != "Fetched title" || srcs[0].DisplayName() != "Fetched title" {
		t.Errorf("after migration: %+v", srcs)
	}
}

func TestMigrationTurnsFoldersIntoSections(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// A database from before sections, when sources had a folder path.
	for _, q := range []string{migrations[0].sql, migrations[1].sql, "PRAGMA user_version = 2",
		`INSERT INTO feeds (name, created_at) VALUES ('F', 0)`,
		`INSERT INTO sources (feed_id, url, folder, created_at) VALUES
			(1, 'http://a', 'News / Local', 0), (1, 'http://b', 'News', 0), (1, 'http://c', '', 0), (1, 'http://d', 'news', 0)`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srcs, _ := st.ListSources(ctx, 1)
	var got []string
	for _, s := range srcs {
		got = append(got, s.SectionName)
	}
	// Folder names differing only in case share a section, and a source
	// without one goes in General.
	if want := []string{"News – Local", "News", "General", "News"}; !slices.Equal(got, want) {
		t.Errorf("sections %q, want %q", got, want)
	}
	if secs, _ := st.ListSections(ctx, 1); len(secs) != 3 {
		t.Errorf("want 3 sections, got %+v", secs)
	}
}

func TestSections(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	f, _ := st.CreateFeed(ctx, "F", "")
	// Without the section it starts with, to work with these alone.
	general, _ := st.ListSections(ctx, f.ID)
	if len(general) != 1 || general[0].Name != DefaultSection {
		t.Fatalf("a new feed's sections: %+v", general)
	}
	st.DeleteSection(ctx, f.ID, general[0].ID)
	other, _ := st.CreateFeed(ctx, "Other", "")

	tech, err := st.CreateSection(ctx, f.ID, "Tech")
	if err != nil {
		t.Fatal(err)
	}
	news, _ := st.CreateSection(ctx, f.ID, "News")
	rust, _ := st.CreateSection(ctx, f.ID, "Rust")
	if _, err := st.CreateSection(ctx, f.ID, "tech"); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate name: got %v, want ErrExists", err)
	}
	if _, err := st.CreateSection(ctx, other.ID, "Tech"); err != nil {
		t.Errorf("the same name in another feed should be fine: %v", err)
	}

	order := func() []string {
		secs, _ := st.ListSections(ctx, f.ID)
		var out []string
		for _, sec := range secs {
			out = append(out, sec.Name)
		}
		return out
	}
	if got, want := order(), []string{"Tech", "News", "Rust"}; !slices.Equal(got, want) {
		t.Errorf("sections %q, want %q", got, want)
	}

	st.MoveSection(ctx, f.ID, news.ID, true)
	st.MoveSection(ctx, f.ID, news.ID, true)  // already first: no change
	st.MoveSection(ctx, f.ID, rust.ID, false) // already last: no change
	if got, want := order(), []string{"News", "Tech", "Rust"}; !slices.Equal(got, want) {
		t.Errorf("after moves %q, want %q", got, want)
	}

	if err := st.RenameSection(ctx, f.ID, rust.ID, "news"); !errors.Is(err, ErrExists) {
		t.Errorf("renaming to a taken name: got %v, want ErrExists", err)
	}
	if err := st.RenameSection(ctx, f.ID, rust.ID, "Rust lang"); err != nil {
		t.Fatal(err)
	}
	if err := st.RenameSection(ctx, other.ID, rust.ID, "X"); !errors.Is(err, ErrNotFound) {
		t.Errorf("renaming through another feed: got %v, want ErrNotFound", err)
	}

	// A path, as from OPML or an old backup, is one section named for it.
	deep, _ := st.EnsureSection(ctx, f.ID, []string{"Tech", " ", "Go"})
	if again, _ := st.EnsureSection(ctx, f.ID, []string{"tech – go"}); again != deep {
		t.Errorf("the same name again should be the same section: %d, want %d", again, deep)
	}
	if got, want := order(), []string{"News", "Tech", "Rust lang", "Tech – Go"}; !slices.Equal(got, want) {
		t.Errorf("after ensuring a path %q, want %q", got, want)
	}

	// Deleting a section moves its sources to the first other one.
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://in-go", SectionID: deep})
	if err := st.DeleteSection(ctx, f.ID, deep); err != nil {
		t.Fatal(err)
	}
	if got, want := order(), []string{"News", "Tech", "Rust lang"}; !slices.Equal(got, want) {
		t.Errorf("after delete %q, want %q", got, want)
	}
	srcs, _ := st.ListSources(ctx, f.ID)
	if len(srcs) != 1 || srcs[0].SectionID != news.ID || srcs[0].SectionName != "News" {
		t.Errorf("the source should have moved to News: %+v", srcs)
	}
	if err := st.DeleteSection(ctx, other.ID, tech.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting through another feed: got %v, want ErrNotFound", err)
	}
}

// printGroups lists groups as " Section:source,source", naming each source with name.
func printGroups(groups []Group, name func(Source) string) string {
	out := ""
	for _, g := range groups {
		var names []string
		for _, s := range g.Sources {
			names = append(names, name(s))
		}
		out += " " + g.Section.Name + ":" + strings.Join(names, ",")
	}
	return out
}

func TestMoveSource(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	f, _ := st.CreateFeed(ctx, "F", "")
	other, _ := st.CreateFeed(ctx, "Other", "")
	news, _ := st.CreateSection(ctx, f.ID, "News")
	empty, _ := st.CreateSection(ctx, f.ID, "Empty")
	for _, u := range []string{"a", "b", "c"} {
		st.AddSource(ctx, f.ID, SourceFields{URL: u})
	}
	for _, u := range []string{"n1", "n2"} {
		st.AddSource(ctx, f.ID, SourceFields{URL: u, SectionID: news.ID})
	}
	st.AddSource(ctx, other.ID, SourceFields{URL: "x"})
	ids := map[string]int64{}
	all, _ := st.ListAllSources(ctx)
	for _, s := range all {
		ids[s.URL] = s.ID
	}
	layout := func() string {
		secs, _ := st.ListSections(ctx, f.ID)
		srcs, _ := st.ListSources(ctx, f.ID)
		return printGroups(Groups(secs, srcs), func(s Source) string { return s.URL })
	}

	for _, tt := range []struct {
		src, before string
		section     int64
		want        string
	}{
		{"c", "a", 0, " General:c,a,b News:n1,n2 Empty:"},
		{"c", "", 0, " General:a,b,c News:n1,n2 Empty:"},
		{"a", "n2", news.ID, " General:b,c News:n1,a,n2 Empty:"},
		{"n1", "", news.ID, " General:b,c News:a,n2,n1 Empty:"},
		{"b", "", empty.ID, " General:c News:a,n2,n1 Empty:b"},
		{"b", "c", 0, " General:b,c News:a,n2,n1 Empty:"},
	} {
		if err := st.MoveSource(ctx, f.ID, ids[tt.src], tt.section, ids[tt.before]); err != nil {
			t.Fatalf("move %s before %q: %v", tt.src, tt.before, err)
		}
		if got := layout(); got != tt.want {
			t.Errorf("move %s before %q: got %q, want %q", tt.src, tt.before, got, tt.want)
		}
	}

	// New sources go last.
	st.AddSource(ctx, f.ID, SourceFields{URL: "d"})
	if got := layout(); got != " General:b,c,d News:a,n2,n1 Empty:" {
		t.Errorf("after add: %q", got)
	}

	for _, tt := range []struct {
		name                 string
		src, section, before int64
	}{
		{"another feed's source", ids["x"], 0, 0},
		{"another feed's section", ids["b"], 999, 0},
		{"before a source in another section", ids["b"], 0, ids["a"]},
		{"before another feed's source", ids["b"], 0, ids["x"]},
	} {
		if err := st.MoveSource(ctx, f.ID, tt.src, tt.section, tt.before); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: got %v, want ErrNotFound", tt.name, err)
		}
	}
	if got := layout(); got != " General:b,c,d News:a,n2,n1 Empty:" {
		t.Errorf("failed moves changed the order: %q", got)
	}
}

func TestArrange(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	f, _ := st.CreateFeed(ctx, "F", "")
	zed, _ := st.CreateSection(ctx, f.ID, "zed")
	st.CreateSection(ctx, f.ID, "Alpha")
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://c", Title: "carrot"})
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://b", Title: "Banana"})
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://a"}) // no title, so sorted by URL
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://z", Title: "Zucchini", SectionID: zed.ID})
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://y", Title: "yam", SectionID: zed.ID})

	arranged := func(sources, sections SortOrder) string {
		if err := st.SetFeedSort(ctx, f.ID, sources, sections); err != nil {
			t.Fatal(err)
		}
		f, _ := st.GetFeedByID(ctx, f.ID)
		if f.SortSources != sources || f.SortSections != sections {
			t.Fatalf("saved %q, %q; want %q, %q", f.SortSources, f.SortSections, sources, sections)
		}
		secs, _ := st.ListSections(ctx, f.ID)
		srcs, _ := st.ListSources(ctx, f.ID)
		return printGroups(Arrange(f, secs, srcs), Source.DisplayName)
	}
	for _, tt := range []struct {
		sources, sections SortOrder
		want              string
	}{
		{SortManual, SortManual, " General:carrot,Banana,http://a zed:Zucchini,yam Alpha:"},
		{SortName, SortManual, " General:Banana,carrot,http://a zed:yam,Zucchini Alpha:"},
		{SortManual, SortName, " Alpha: General:carrot,Banana,http://a zed:Zucchini,yam"},
		{SortName, SortName, " Alpha: General:Banana,carrot,http://a zed:yam,Zucchini"},
		// Going back to manual restores the arranged order.
		{SortManual, SortManual, " General:carrot,Banana,http://a zed:Zucchini,yam Alpha:"},
	} {
		if got := arranged(tt.sources, tt.sections); got != tt.want {
			t.Errorf("sources %q, sections %q: got %q, want %q", tt.sources, tt.sections, got, tt.want)
		}
	}
}

// migrateTo applies the first n migrations, as an older Paperwait would have,
// carrying on from those already applied.
func migrateTo(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	var v int
	db.QueryRow("PRAGMA user_version").Scan(&v)
	for i := v; i < n; i++ {
		m := migrations[i]
		if err := runMigration(context.Background(), db, m, i+1); err != nil {
			t.Fatalf("migration %d: %v", i, err)
		}
	}
}

func TestStoryLimits(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	f, _ := st.CreateFeed(ctx, "F", "")
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://own", MaxPerSource: 2})
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://uncapped"})
	srcs, _ := st.ListSources(ctx, f.ID)
	if srcs[0].MaxPerSource != 2 || srcs[1].MaxPerSource != 0 {
		t.Errorf("sources: %+v", srcs)
	}
}

func TestThemeSettings(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	if set, _ := st.GetSettings(ctx); set.Theme != "auto" || set.Home != "editions" || set.Help != "show" || set.Handles != "show" || set.Backdrop != "dim" || set.Timezone != "UTC" {
		t.Errorf("defaults: %+v", set)
	}
	saved := Settings{Theme: "nord", Design: "camo", Home: "saved", Help: "hide",
		DateOrder: "ymd", Clock: "12", NewSaved: "bottom", PickFolder: "on", Handles: "hide", Backdrop: "blur", Pinned: []string{"delete", "remove"}, Timezone: "Asia/Tokyo",
		StoryOrder: []SortKey{{ByPrefer, true}, {OldestFirst, false}, {BySource, true}}}
	if err := st.SaveSettings(ctx, saved); err != nil {
		t.Fatal(err)
	}
	if set, _ := st.GetSettings(ctx); !reflect.DeepEqual(set, saved) {
		t.Errorf("saved: %+v", set)
	}
	saved.Pinned = nil // unpinning them all
	st.SaveSettings(ctx, saved)
	if set, _ := st.GetSettings(ctx); set.Pinned != nil {
		t.Errorf("unpinned: %+v", set)
	}

	nord := Theme{Slug: "nord", Name: "Nord", Author: "A", Variant: "dark", Palette: map[string]string{"base00": "#2e3440"}}
	if err := st.SaveTheme(ctx, nord); err != nil {
		t.Fatal(err)
	}
	st.SaveTheme(ctx, Theme{Slug: "alpha", Name: "alpha", Palette: map[string]string{}})
	nord.Author = "B" // saving the same slug replaces it
	st.SaveTheme(ctx, nord)
	themes, err := st.ListThemes(ctx)
	if err != nil || len(themes) != 2 || themes[0].Slug != "alpha" || themes[1].Author != "B" || themes[1].Palette["base00"] != "#2e3440" {
		t.Fatalf("themes %+v %v", themes, err)
	}

	// Deleting the chosen theme goes back to the default; other settings stay.
	if err := st.DeleteTheme(ctx, "nord"); err != nil {
		t.Fatal(err)
	}
	if set, _ := st.GetSettings(ctx); set.Theme != "auto" || set.Help != "hide" {
		t.Errorf("after deleting the chosen theme: %+v", set)
	}
	if err := st.DeleteTheme(ctx, "nord"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting twice: %v", err)
	}

	// Designs work the same way, going back to Plain.
	camo := Design{Slug: "camo", Name: "Camo", Author: "A", CSS: ":root { --radius: 9px; }"}
	if err := st.SaveDesign(ctx, camo); err != nil {
		t.Fatal(err)
	}
	st.SaveDesign(ctx, Design{Slug: "alpha", Name: "alpha", CSS: "a {}"})
	camo.CSS = ":root { --radius: 2px; }" // saving the same slug replaces it
	st.SaveDesign(ctx, camo)
	designs, err := st.ListDesigns(ctx)
	if err != nil || len(designs) != 2 || designs[0].Slug != "alpha" || designs[1] != camo {
		t.Fatalf("designs %+v %v", designs, err)
	}
	if d, err := st.GetDesign(ctx, "camo"); err != nil || d != camo {
		t.Errorf("get: %+v %v", d, err)
	}
	if err := st.DeleteDesign(ctx, "camo"); err != nil {
		t.Fatal(err)
	}
	if set, _ := st.GetSettings(ctx); set.Design != "plain" || set.Help != "hide" {
		t.Errorf("after deleting the chosen design: %+v", set)
	}
	if _, err := st.GetDesign(ctx, "camo"); !errors.Is(err, ErrNotFound) {
		t.Errorf("get deleted: %v", err)
	}
	if err := st.DeleteDesign(ctx, "camo"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting twice: %v", err)
	}
}

// A newly saved story goes at the top of its folder, or the bottom if the
// account chose that; moving one to another folder still puts it at the top.
func TestNewSavedPosition(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	titles := func() (out []string) {
		saved, _ := st.ListSaved(ctx)
		for _, s := range saved {
			out = append(out, s.Folder+":"+s.Title)
		}
		return out
	}
	f, _ := st.CreateFeed(ctx, "F", "0 6 * * *")
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://a"})
	srcs, _ := st.ListSources(ctx, f.ID)
	now := time.Now()
	st.UpsertItems(ctx, srcs[0].ID, []NewItem{{GUID: "s", Title: "Story", PublishedAt: now}})
	items, _ := st.PeriodItems(ctx, f.ID, Period{Start: now.Add(-time.Hour), End: now.Add(time.Hour)})

	st.SaveLink(ctx, SavedLink{Link: "http://1", Title: "One"})
	st.SaveLink(ctx, SavedLink{Link: "http://2", Title: "Two"})
	if got := titles(); !slices.Equal(got, []string{"Unsorted:Two", "Unsorted:One"}) {
		t.Errorf("saved at the top: %q", got)
	}
	set, _ := st.GetSettings(ctx)
	set.NewSaved = "bottom"
	st.SaveSettings(ctx, set)
	st.SaveLink(ctx, SavedLink{Link: "http://3", Title: "Three"})
	if added, err := st.SaveStory(ctx, items[0].ID, ""); !added || err != nil {
		t.Fatalf("SaveStory: %v, %v", added, err)
	}
	if added, _ := st.SaveStory(ctx, items[0].ID, ""); added {
		t.Error("saving again should add nothing")
	}
	if got := titles(); !slices.Equal(got, []string{"Unsorted:Two", "Unsorted:One", "Unsorted:Three", "Unsorted:Story"}) {
		t.Errorf("saved at the bottom: %q", got)
	}
	st.SaveLink(ctx, SavedLink{Link: "http://4", Title: "Four", Folder: "Later"})
	st.SaveLink(ctx, SavedLink{Link: "http://5", Title: "Five", Folder: "Later"})
	st.FileStory(ctx, items[0].ID, "Later")
	// The list runs across folders: Later holds Story, Four, Five in that order.
	if got := titles(); !slices.Equal(got, []string{"Later:Story", "Unsorted:Two", "Unsorted:One", "Unsorted:Three",
		"Later:Four", "Later:Five"}) {
		t.Errorf("filed into Later: %q", got)
	}
}

func TestFilters(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	// newStore's Shorts filter, switched off.
	filters, err := st.ListFilters(ctx)
	if err != nil || len(filters) != 1 {
		t.Fatalf("filters %+v %v", filters, err)
	}
	shorts := filters[0]
	if shorts.Name != "Hide YouTube Shorts" || shorts.Enabled || shorts.Action != Hide ||
		shorts.Describe() != `Hide links containing "youtube.com/shorts/"` {
		t.Errorf("preset: %+v", shorts)
	}
	short := Item{Link: "https://www.YouTube.com/shorts/2McJ8QpzSWo", Title: "A short"}
	video := Item{Link: "https://www.youtube.com/watch?v=_E_NhN4s4pM", Title: "Go tips"}
	if !shorts.Matches(short) || shorts.Matches(video) || shorts.Keeps(short) || !shorts.Keeps(video) {
		t.Error("the Shorts filter should match only Shorts, ignoring case")
	}

	goOnly, err := st.SaveFilter(ctx, Filter{Name: " Go only ", Action: Only, Field: FieldTitle, Match: MatchPrefix, Pattern: "go "})
	if err != nil || goOnly.ID == 0 || goOnly.Name != "Go only" {
		t.Fatalf("save: %+v %v", goOnly, err)
	}
	if !goOnly.Keeps(video) || goOnly.Keeps(short) || goOnly.Describe() != `Only show titles starting with "go "` {
		t.Error("an Only filter keeps just what it matches")
	}
	goFirst := Filter{Name: "Go first", Action: Prefer, Field: FieldTitle, Match: MatchContains, Pattern: "go"}
	if err := goFirst.Check(); err != nil {
		t.Errorf("a Prefer filter is a filter: %v", err)
	}
	if !goFirst.Keeps(video) || !goFirst.Keeps(short) || !goFirst.Prefers(video) || goFirst.Prefers(short) || shorts.Prefers(short) ||
		goFirst.Describe() != `Prefer titles containing "go"` {
		t.Error("a Prefer filter keeps every story and prefers just what it matches")
	}
	if _, err := st.SaveFilter(ctx, Filter{Name: "go ONLY", Action: Hide, Field: FieldLink, Match: MatchContains, Pattern: "x"}); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate name: %v", err)
	}
	for _, bad := range []Filter{{Action: Hide, Field: FieldLink, Match: MatchContains, Pattern: "x"},
		{Name: "a", Action: "drop", Field: FieldLink, Match: MatchContains, Pattern: "x"},
		{Name: "a", Action: Hide, Field: "body", Match: MatchContains, Pattern: "x"},
		{Name: "a", Action: Hide, Field: FieldLink, Match: "glob", Pattern: "x"},
		{Name: "a", Action: Hide, Field: FieldLink, Match: MatchContains}} {
		if _, err := st.SaveFilter(ctx, bad); err == nil {
			t.Errorf("%+v should be rejected", bad)
		}
	}
	// Regular expressions, and the author and summary fields.
	numbered := Filter{Name: "n", Action: Hide, Field: FieldTitle, Match: MatchRegex, Pattern: `#\d+$`}
	byBob := Filter{Name: "b", Action: Only, Field: FieldAuthor, Match: MatchContains, Pattern: "bob"}
	sponsored := Filter{Name: "s", Action: Hide, Field: FieldSummary, Match: MatchRegex, Pattern: `\b(sponsor|ad)\b`}
	story := Item{Title: "Top 100: #12", Author: "Bob Ross", Summary: "Today's video is brought to you by our SPONSOR."}
	if !numbered.Matches(story) || numbered.Matches(Item{Title: "#12 again"}) || !byBob.Keeps(story) || sponsored.Keeps(story) ||
		!sponsored.Keeps(Item{Summary: "a sponsorship"}) {
		t.Error("regex, author and summary filters should match as written, ignoring case")
	}
	if got := numbered.Describe(); got != `Hide titles matching "#\d+$"` {
		t.Errorf("describe: %s", got)
	}
	if got := sponsored.Describe(); got != `Hide summaries matching "\b(sponsor|ad)\b"` {
		t.Errorf("describe: %s", got)
	}
	if err := (Filter{Name: "x", Action: Hide, Field: FieldSummary, Match: MatchRegex, Pattern: "(a"}).Check(); err == nil ||
		!strings.HasPrefix(err.Error(), `"(a" isn't a regular expression Paperwait understands (missing closing )`) {
		t.Errorf("bad regex: %v", err)
	}

	shorts.Enabled = true
	if _, err := st.SaveFilter(ctx, shorts); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveFilter(ctx, Filter{ID: 999, Name: "z", Action: Hide, Field: FieldLink, Match: MatchContains, Pattern: "x"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing filter: %v", err)
	}
	filters, _ = st.ListFilters(ctx)

	// The nearest choice wins: the source's, else the feed's, else the filter's.
	f, _ := st.CreateFeed(ctx, "F", "")
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://a"})
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://b"})
	srcs, _ := st.ListSources(ctx, f.ID)
	names := func(fs []Filter) string {
		var out []string
		for _, f := range fs {
			out = append(out, f.Name)
		}
		return strings.Join(out, ",")
	}
	if got := names(Active(filters, nil, nil)); got != "Hide YouTube Shorts" {
		t.Errorf("defaults: %q", got)
	}
	if err := st.SetFeedChoices(ctx, f.ID, Choices{shorts.ID: false, goOnly.ID: true}); err != nil {
		t.Fatal(err)
	}
	st.SetSourceChoices(ctx, srcs[1].ID, Choices{shorts.ID: true})
	feed, _ := st.FeedChoices(ctx, f.ID)
	bySource, _ := st.SourceChoices(ctx, f.ID)
	if got := names(Active(filters, feed, bySource[srcs[0].ID])); got != "Go only" {
		t.Errorf("source a: %q", got)
	}
	if got := names(Active(filters, feed, bySource[srcs[1].ID])); got != "Go only,Hide YouTube Shorts" {
		t.Errorf("source b: %q", got)
	}

	// A filter added from a source is off by default and on just there; any
	// other feed or source can turn it on too. Names are unique everywhere.
	other, _ := st.CreateFeed(ctx, "Other", "")
	st.AddSource(ctx, other.ID, SourceFields{URL: "http://c", Title: "Channel C"})
	otherSrcs, _ := st.ListSources(ctx, other.ID)
	top100, err := st.SaveFilter(ctx, Filter{Name: "Top 100", Action: Only, Field: FieldTitle, Match: MatchContains, Pattern: "NFL Top 100"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveFilter(ctx, Filter{Name: "top 100", Action: Hide, Field: FieldLink, Match: MatchContains, Pattern: "x"}); !errors.Is(err, ErrExists) {
		t.Errorf("names are unique everywhere: %v", err)
	}
	if err := st.SetSourceChoice(ctx, srcs[1].ID, top100.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSourceChoice(ctx, 999, top100.ID, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing source's choice: %v", err)
	}
	filters, _ = st.ListFilters(ctx)
	bySource, _ = st.SourceChoices(ctx, f.ID)
	if got := names(Active(filters, feed, bySource[srcs[1].ID])); got != "Go only,Hide YouTube Shorts,Top 100" {
		t.Errorf("source b, with the filter added there: %q", got)
	}
	if got := names(Active(filters, nil, nil)); got != "Hide YouTube Shorts" {
		t.Errorf("another feed: %q", got)
	}
	st.SetFeedChoice(ctx, other.ID, top100.ID, true)
	st.SetSourceChoice(ctx, otherSrcs[0].ID, shorts.ID, false)
	otherFeed, _ := st.FeedChoices(ctx, other.ID)
	otherBySource, _ := st.SourceChoices(ctx, other.ID)
	if got := names(Active(filters, otherFeed, otherBySource[otherSrcs[0].ID])); got != "Top 100" {
		t.Errorf("another feed, which turned it on: %q", got)
	}
	// Setting one choice leaves the others.
	st.SetSourceChoice(ctx, srcs[1].ID, top100.ID, false)
	if c, _ := st.SourceChoices(ctx, f.ID); len(c[srcs[1].ID]) != 2 || c[srcs[1].ID][top100.ID] || !c[srcs[1].ID][shorts.ID] {
		t.Errorf("after setting one choice: %v", c[srcs[1].ID])
	}

	// Each filter's uses: a feed's choice before its sources', feeds by name.
	st.SetSourceChoice(ctx, srcs[1].ID, top100.ID, true)
	uses, err := st.FilterUses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []Use{{FeedID: f.ID, FeedName: "F", SourceID: srcs[1].ID, SourceName: "http://b", On: true},
		{FeedID: other.ID, FeedName: "Other", On: true}}
	if !slices.Equal(uses[top100.ID], want) {
		t.Errorf("uses of Top 100: %+v", uses[top100.ID])
	}
	if u := uses[shorts.ID]; len(u) != 3 || u[0].SourceID != 0 || u[0].On || u[2].SourceName != "Channel C" || u[2].On {
		t.Errorf("uses of Shorts: %+v", u)
	}

	// Deleting a feed or source leaves the filters, without its choices.
	st.RemoveSource(ctx, f.ID, "http://b")
	st.DeleteFeed(ctx, other.ID)
	if filters, _ := st.ListFilters(ctx); names(filters) != "Go only,Hide YouTube Shorts,Top 100" {
		t.Errorf("filters stay when their feed or source goes: %q", names(filters))
	}
	if uses, _ := st.FilterUses(ctx); len(uses[top100.ID]) != 0 {
		t.Errorf("uses after the source and feed went: %+v", uses[top100.ID])
	}
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://b"})
	srcs, _ = st.ListSources(ctx, f.ID)
	// Setting choices replaces them all.
	st.SetFeedChoices(ctx, f.ID, Choices{goOnly.ID: false})
	if feed, _ := st.FeedChoices(ctx, f.ID); len(feed) != 1 || feed[goOnly.ID] {
		t.Errorf("replaced choices: %v", feed)
	}
	if err := st.SetFeedChoices(ctx, f.ID, Choices{999: true}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown filter: %v", err)
	}

	// Deleting a filter, source or feed takes its choices with it.
	st.DeleteFilter(ctx, goOnly.ID)
	if feed, _ := st.FeedChoices(ctx, f.ID); len(feed) != 0 {
		t.Errorf("choices of a deleted filter: %v", feed)
	}
	st.SetSourceChoices(ctx, srcs[1].ID, Choices{shorts.ID: true})
	st.RemoveSource(ctx, f.ID, "http://b")
	if bySource, _ := st.SourceChoices(ctx, f.ID); len(bySource[srcs[1].ID]) != 0 {
		t.Errorf("choices of a removed source: %v", bySource)
	}
	if err := st.DeleteFilter(ctx, goOnly.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting twice: %v", err)
	}
}

func TestMigrationDropsPreviews(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// Just before previews went.
	migrateTo(t, db, slices.IndexFunc(migrations, func(m migration) bool { return m.code != nil && !m.rebuild && m.sql == "" }))
	file := func(name string) string {
		f := filepath.Join(dir, name)
		os.WriteFile(f, nil, 0o644)
		os.WriteFile(strings.TrimSuffix(f, ".html")+".txt", nil, 0o644)
		return f
	}
	full, preview, shared := file("full.html"), file("preview.html"), file("shared.html")
	for _, q := range []string{
		`INSERT INTO feeds (id, name, schedule, timezone, created_at) VALUES (1, 'F', '0 6 * * *', 'UTC', 0)`,
		// A full edition, a preview it replaced, and an earlier preview
		// that wrote to the same file as a later one still showing.
		`INSERT INTO editions (id, series, feed_name, timezone, destination, item_count, sent_at, period_start, period_end, block_end, replaced_by) VALUES
			(1, 1, 'F', 'UTC', '` + full + `', 1, 200, 100, 200, 200, NULL),
			(2, 1, 'F', 'UTC', '` + preview + `', 1, 150, 100, 150, 200, 1),
			(3, 1, 'F', 'UTC', '` + shared + `', 1, 250, 200, 250, 300, 4),
			(4, 1, 'F', 'UTC', '` + shared + `', 1, 260, 200, 260, 300, NULL)`,
		`INSERT INTO published (feed_id, period_start, period_end, block_end, made_at) VALUES (1, 100, 150, 200, 150), (1, 100, 200, 200, 200)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	assertNoEditionTables(t, st)
	for f, want := range map[string]bool{full: true, preview: false, shared: false} {
		if _, err := os.Stat(f); (err == nil) != want {
			t.Errorf("%s exists = %v, want %v", filepath.Base(f), err == nil, want)
		}
	}
}

// assertNoEditionTables checks that the tables of editions, and of
// publishing them, are gone.
func assertNoEditionTables(t *testing.T, st *Store) {
	t.Helper()
	var n int
	st.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name IN ('editions', 'published', 'deliveries')`).Scan(&n)
	if n != 0 {
		t.Errorf("%d edition tables left", n)
	}
}

func TestEverySourceInASection(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	f, _ := st.CreateFeed(ctx, "F", "0 6 * * *")
	secs, _ := st.ListSections(ctx, f.ID)
	if len(secs) != 1 || secs[0].Name != DefaultSection {
		t.Fatalf("a new feed's sections: %+v", secs)
	}
	general := secs[0].ID
	// A source given no section goes in the feed's first.
	news, _ := st.CreateSection(ctx, f.ID, "News")
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://a"})
	if srcs, _ := st.ListSources(ctx, f.ID); srcs[0].SectionID != general {
		t.Errorf("source without a section: %+v", srcs[0])
	}
	// Deleting General moves its source to News, the only other one; then
	// News, the last, can't go while it has the source.
	if err := st.DeleteSection(ctx, f.ID, general); err != nil {
		t.Fatal(err)
	}
	if srcs, _ := st.ListSources(ctx, f.ID); srcs[0].SectionID != news.ID {
		t.Errorf("after deleting General: %+v", srcs[0])
	}
	if err := st.DeleteSection(ctx, f.ID, news.ID); !errors.Is(err, ErrLastSection) {
		t.Errorf("deleting the last section with sources: got %v, want ErrLastSection", err)
	}
	// Without sources it can, and a source added after brings General back.
	st.RemoveSource(ctx, f.ID, "http://a")
	if err := st.DeleteSection(ctx, f.ID, news.ID); err != nil {
		t.Fatal(err)
	}
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://b"})
	if srcs, _ := st.ListSources(ctx, f.ID); len(srcs) != 1 || srcs[0].SectionName != DefaultSection {
		t.Errorf("source added to a feed with no sections: %+v", srcs)
	}
}

// Two processes opening a database with migrations to run at once, such as
// Paperwait and the admin site after a deploy, both get it migrated.
func TestOpenTogether(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	// A database in WAL mode already, as one in use is, with every migration
	// still to run.
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version = 0"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	errs := make(chan error, 4)
	for range 4 {
		go func() {
			st, err := Open(context.Background(), path)
			if err == nil {
				st.Close()
			}
			errs <- err
		}()
	}
	for range 4 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
}

// Only the user Paperwait runs as can read the database, including one made
// before that was so.
func TestDatabaseIsOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	files := []string{path, path + "-wal", path + "-shm"}
	check := func(when string) {
		t.Helper()
		for _, p := range files {
			info, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if m := info.Mode().Perm(); m != 0o600 {
				t.Errorf("%s: %s is %v, want 0600", when, filepath.Base(p), m)
			}
		}
	}
	st, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.AddAccount(context.Background(), "me@example.com", nil); err != nil {
		t.Fatal(err)
	}
	check("new")
	for _, p := range files {
		if err := os.Chmod(p, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	again, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	check("from before")
}

func TestMigrationFlattensSections(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// Just before sections stopped nesting: Tech holds Go, which holds Web,
	// and a top-level section already has Go's flattened name.
	migrateTo(t, db, len(migrations)-1)
	for _, q := range []string{
		`INSERT INTO users (id, email, password_hash, created_at) VALUES (1, 'me', '', 0)`,
		`INSERT INTO feeds (id, user_id, name, created_at) VALUES (1, 1, 'F', 0)`,
		`INSERT INTO sections (id, feed_id, parent_id, name, position, created_at) VALUES
			(1, 1, NULL, 'Tech', 1, 0), (2, 1, NULL, 'News', 2, 0), (3, 1, 1, 'Go', 1, 0),
			(4, 1, 3, 'Web', 1, 0), (5, 1, NULL, 'tech – go', 3, 0)`,
		`INSERT INTO sources (feed_id, url, section_id, created_at) VALUES
			(1, 'http://a', 3, 0), (1, 'http://b', 4, 0), (1, 'http://c', 5, 0), (1, 'http://d', 2, 0)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	root, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	st := root.As(1)
	secs, _ := st.ListSections(ctx, 1)
	srcs, _ := st.ListSources(ctx, 1)
	// Each section inside another follows it, named for its path; the one
	// whose name was taken gives its sources to the section with it.
	want := " Tech: Tech – Go:http://a,http://c Tech – Go – Web:http://b News:http://d"
	if got := printGroups(Groups(secs, srcs), func(s Source) string { return s.URL }); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if _, err := st.CreateSection(ctx, 1, "TECH"); !errors.Is(err, ErrExists) {
		t.Errorf("names should still be unique in a feed, ignoring case: %v", err)
	}
}

func TestStoryOrderSetting(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	if set, _ := st.GetSettings(ctx); joinKeys(set.StoryOrder) != "source,newest,-prefer" {
		t.Errorf("default %v", set.StoryOrder)
	}
	order, err := ParseStoryOrder([]string{"prefer", "-source", "oldest"})
	if err != nil {
		t.Fatal(err)
	}
	set, _ := st.GetSettings(ctx)
	set.StoryOrder = order
	st.SaveSettings(ctx, set)
	if set, _ := st.GetSettings(ctx); !reflect.DeepEqual(set.StoryOrder, order) {
		t.Errorf("saved %v, got %v", order, set.StoryOrder)
	}
	for _, bad := range [][]string{{"prefer", "source"}, {"prefer", "source", "newest", "oldest"},
		{"prefer", "-prefer", "source", "newest"}, {"prefer", "source", "score"}} {
		if _, err := ParseStoryOrder(bad); err == nil {
			t.Errorf("%v should be refused", bad)
		}
	}
}
