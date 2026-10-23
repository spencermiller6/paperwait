package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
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
	return st
}

func TestFeedLifecycle(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	f, err := st.CreateFeed(ctx, "Morning", "0 6 * * *", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateFeed(ctx, "Morning", "", "UTC"); !errors.Is(err, ErrExists) {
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

	st.CreateFeed(ctx, "Evening", "", "UTC")
	if err := st.UpdateFeed(ctx, f.ID, "Evening", "", "UTC"); !errors.Is(err, ErrExists) {
		t.Errorf("rename onto another feed: got %v, want ErrExists", err)
	}
	if err := st.UpdateFeed(ctx, f.ID, "Dawn", "30 5 * * *", "Asia/Tokyo"); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetFeedByID(ctx, f.ID); got.Name != "Dawn" || got.Schedule != "30 5 * * *" || got.Timezone != "Asia/Tokyo" {
		t.Errorf("after update: %+v", got)
	}
	if err := st.UpdateFeed(ctx, f.ID, "Dawn", "", "UTC"); err != nil {
		t.Errorf("keeping the same name: %v", err)
	}

	if err := st.DeleteFeed(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
	if srcs, _ := st.ListAllSources(ctx); len(srcs) != 0 {
		t.Errorf("sources should cascade-delete, got %d", len(srcs))
	}
}

func TestPeriodItems(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	f, _ := st.CreateFeed(ctx, "F", "0 6 * * *", "UTC")
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://a/feed", Title: "A"})
	srcs, _ := st.ListSources(ctx, f.ID)

	six := time.Date(2026, 10, 21, 6, 0, 0, 0, time.UTC)
	// Each story is published, then fetched, some time from six.
	add := func(title string, published, fetched time.Duration) {
		t.Helper()
		if n, err := st.UpsertItems(ctx, srcs[0].ID, []NewItem{{GUID: title, Title: title, PublishedAt: six.Add(published)}}); err != nil || n != 1 {
			t.Fatalf("upsert %s: n=%d err=%v", title, n, err)
		}
		st.db.Exec(`UPDATE items SET fetched_at = ? WHERE guid = ?`, six.Add(fetched).Unix(), title)
	}
	titles := func(p Period) string {
		t.Helper()
		items, err := st.PeriodItems(ctx, f.ID, p, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range items {
			out = append(out, it.Title)
		}
		return strings.Join(out, ",")
	}
	if n, _ := st.UpsertItems(ctx, srcs[0].ID, []NewItem{{GUID: "x", Title: "x", PublishedAt: six}}); n != 1 {
		t.Fatal("first upsert should insert")
	}
	if n, _ := st.UpsertItems(ctx, srcs[0].ID, []NewItem{{GUID: "x", Title: "x", PublishedAt: six}}); n != 0 {
		t.Errorf("re-upsert inserted %d, want 0", n)
	}
	st.db.Exec(`DELETE FROM items`)

	add("edge", 0, 0)
	add("yesterday", -2*time.Hour, -2*time.Hour)
	add("grace", -24*time.Hour-30*time.Minute, -24*time.Hour) // just before the first period
	add("old", -30*time.Hour, -30*time.Hour)
	add("tomorrow", time.Minute, time.Minute)
	first := Period{Start: six.Add(-24 * time.Hour), End: six}
	// Nothing came before the first edition, so its grace counts.
	if got := titles(first); got != "edge,yesterday,grace" {
		t.Errorf("first period: %s", got)
	}
	if err := st.RecordPublished(ctx, f.ID, first, six); err != nil {
		t.Fatal(err)
	}
	st.db.Exec(`UPDATE published SET made_at = ?`, six.Unix())

	add("seen", -20*time.Minute, -time.Minute)  // in time for the edition at six
	add("late", -10*time.Minute, 5*time.Minute) // dated before six, but turned up after
	add("stale", -2*time.Hour, 10*time.Minute)  // turned up late, but too long ago
	add("new", time.Hour, time.Hour)
	second := Period{Start: six, End: six.Add(24 * time.Hour)}
	if got := titles(second); got != "new,tomorrow,late" {
		t.Errorf("second period: %s", got)
	}
	// Publishing again within a period repeats its stories.
	if got := titles(first); got != "edge,late,seen,stale,yesterday,grace" {
		t.Errorf("first period again: %s", got)
	}
}

// addEdition archives an edition of f, as published at the time.
func addEdition(t *testing.T, st *Store, f Feed, dest string, p Period, blockEnd time.Time) int64 {
	t.Helper()
	id, err := st.AddEdition(context.Background(), Edition{Series: f.ID, FeedName: f.Name, Timezone: f.Timezone,
		Destination: dest, ItemCount: 1, Period: p, BlockEnd: blockEnd})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestEditions(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	a, _ := st.CreateFeed(ctx, "A", "", "America/New_York")
	b, _ := st.CreateFeed(ctx, "B", "", "UTC")
	day := func(d int) Period { return Period{End: time.Date(2026, 10, d, 6, 0, 0, 0, time.UTC)} }
	aID := addEdition(t, st, a, "/out/a.html", day(20), day(20).End)
	addEdition(t, st, b, "/out/b.html", day(21), day(21).End)

	es, err := st.ListEditions(ctx, 10, 0)
	if err != nil || len(es) != 2 || es[0].FeedName != "B" || es[1].FeedName != "A" {
		t.Fatalf("want newest first: %+v, err=%v", es, err)
	}
	if es[1].Timezone != "America/New_York" || es[1].Destination != "/out/a.html" || es[1].Series != a.ID {
		t.Errorf("unexpected edition %+v", es[1])
	}
	if es, _ := st.ListEditions(ctx, 1, 0); len(es) != 1 {
		t.Errorf("limit ignored: got %d", len(es))
	}
	if es, _ := st.ListEditions(ctx, 10, a.ID); len(es) != 1 || es[0].ID != aID {
		t.Errorf("one series: %+v", es)
	}
	if _, err := st.GetEdition(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing edition: got %v, want ErrNotFound", err)
	}

	// An edition is as it was published: renaming or deleting its feed
	// changes nothing about it.
	if err := st.UpdateFeed(ctx, a.ID, "Morning", "", "Europe/Paris"); err != nil {
		t.Fatal(err)
	}
	st.DeleteFeed(ctx, a.ID)
	e, err := st.GetEdition(ctx, aID)
	if err != nil || e.FeedName != "A" || e.Timezone != "America/New_York" || e.Series != a.ID {
		t.Errorf("edition after its feed was renamed and deleted = %+v, err=%v", e, err)
	}
	// Nor will another feed take its series, even when it was the newest.
	c, _ := st.CreateFeed(ctx, "C", "", "UTC")
	addEdition(t, st, c, "/out/c.html", day(22), day(22).End)
	st.DeleteFeed(ctx, c.ID)
	if d, _ := st.CreateFeed(ctx, "D", "", "UTC"); d.ID == c.ID || d.ID == a.ID {
		t.Errorf("a feed took the ID of one with editions: %d", d.ID)
	}

	gone, err := st.DeleteEdition(ctx, aID)
	if err != nil || gone.Destination != "/out/a.html" {
		t.Errorf("delete = %+v, err=%v", gone, err)
	}
	if _, err := st.DeleteEdition(ctx, aID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting twice: got %v, want ErrNotFound", err)
	}
}

// Deleting editions is the archive's business: the feed carries on from
// what it published.
func TestDeletingEditionsLeavesPublishing(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	f, _ := st.CreateFeed(ctx, "F", "0 0 * * *", "UTC")
	p := Period{Start: time.Date(2026, 10, 21, 0, 0, 0, 0, time.UTC), End: time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)}
	id := addEdition(t, st, f, "/out/f.html", p, p.End)
	st.RecordPublished(ctx, f.ID, p, p.End)
	st.DeleteEdition(ctx, id)
	if end, ok, _ := st.LastBlockEnd(ctx, f.ID); !ok || !end.Equal(p.End) {
		t.Errorf("last block end = %v, %v", end, ok)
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
	if _, err := st.GetEdition(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("the edition without a block should be gone: %v", err)
	}
	if e, err := st.GetEdition(ctx, 2); err != nil || !e.BlockEnd.Equal(time.Unix(200, 0)) {
		t.Errorf("the block's edition should stay: %+v, err=%v", e, err)
	}
	for _, f := range []string{"old.html", "old.txt"} {
		if _, err := os.Stat(filepath.Join(dir, f)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s should be removed: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "kept.html")); err != nil {
		t.Errorf("kept.html should stay: %v", err)
	}
	var published, items int
	st.db.QueryRow(`SELECT COUNT(*) FROM published`).Scan(&published)
	st.db.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&items)
	if published != 1 || items != 1 {
		t.Errorf("published records %d (want 1), stories %d (want 1)", published, items)
	}
	if f, _ := st.CreateFeed(ctx, "New", "0 6 * * *", "UTC"); f.ID <= 1 {
		t.Errorf("new feed took an old series: %d", f.ID)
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
	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
	other, _ := st.CreateFeed(ctx, "Other", "", "UTC")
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

	news, _ := st.CreateSection(ctx, f.ID, 0, "News")
	goID, _ := st.EnsureSection(ctx, f.ID, []string{"Tech", "Go"})
	otherSec, _ := st.CreateSection(ctx, other.ID, 0, "Elsewhere")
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
	if g := got[0]; g.Title != "Mine" || g.FeedTitle != "A's own title" || g.SiteURL != "http://a/" || g.SectionName() != "News" || g.LastFetchedAt.IsZero() {
		t.Errorf("a: %+v", g)
	}
	if g := got[1]; g.URL != "http://b2/feed" || g.SectionName() != "Tech / Go" || g.FeedTitle != "" || !g.LastFetchedAt.IsZero() || g.DisplayName() != "http://b2/feed" {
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
		got = append(got, s.SectionName())
	}
	// Folder names differing only in case share a section.
	if want := []string{"News / Local", "News", "", "News"}; !slices.Equal(got, want) {
		t.Errorf("sections %q, want %q", got, want)
	}
	if secs, _ := st.ListSections(ctx, 1); len(secs) != 2 {
		t.Errorf("want 2 sections, got %+v", secs)
	}
}

func TestSections(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
	other, _ := st.CreateFeed(ctx, "Other", "", "UTC")

	tech, err := st.CreateSection(ctx, f.ID, 0, "Tech")
	if err != nil {
		t.Fatal(err)
	}
	news, _ := st.CreateSection(ctx, f.ID, 0, "News")
	golang, _ := st.CreateSection(ctx, f.ID, tech.ID, "Go")
	rust, _ := st.CreateSection(ctx, f.ID, tech.ID, "Rust")
	if _, err := st.CreateSection(ctx, f.ID, 0, "tech"); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate sibling: got %v, want ErrExists", err)
	}
	if _, err := st.CreateSection(ctx, f.ID, golang.ID, "Tech"); err != nil {
		t.Errorf("same name at another level should be fine: %v", err)
	}
	if _, err := st.CreateSection(ctx, other.ID, tech.ID, "X"); !errors.Is(err, ErrNotFound) {
		t.Errorf("parent in another feed: got %v, want ErrNotFound", err)
	}

	order := func() []string {
		secs, _ := st.ListSections(ctx, f.ID)
		root := BuildOutline(secs, nil)
		var out []string
		root.Walk(func(n *Outline, depth int) {
			out = append(out, strings.Repeat("-", depth-1)+n.Section.Name)
		})
		return out
	}
	if got, want := order(), []string{"Tech", "-Go", "--Tech", "-Rust", "News"}; !slices.Equal(got, want) {
		t.Errorf("outline %q, want %q", got, want)
	}

	st.MoveSection(ctx, f.ID, news.ID, true)
	st.MoveSection(ctx, f.ID, news.ID, true) // already first: no change
	st.MoveSection(ctx, f.ID, golang.ID, false)
	if got, want := order(), []string{"News", "Tech", "-Rust", "-Go", "--Tech"}; !slices.Equal(got, want) {
		t.Errorf("after moves %q, want %q", got, want)
	}

	if err := st.UpdateSection(ctx, f.ID, tech.ID, golang.ID, "Tech"); !errors.Is(err, ErrCycle) {
		t.Errorf("moving into its own subsection: got %v, want ErrCycle", err)
	}
	if err := st.UpdateSection(ctx, f.ID, rust.ID, 0, "news"); !errors.Is(err, ErrExists) {
		t.Errorf("moving next to a same-named section: got %v, want ErrExists", err)
	}
	if err := st.UpdateSection(ctx, f.ID, rust.ID, news.ID, "Rust lang"); err != nil {
		t.Fatal(err)
	}
	if got, want := order(), []string{"News", "-Rust lang", "Tech", "-Go", "--Tech"}; !slices.Equal(got, want) {
		t.Errorf("after update %q, want %q", got, want)
	}

	// Deleting a section deletes its subsections and moves all their sources up.
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://in-go", SectionID: golang.ID})
	deep, _ := st.EnsureSection(ctx, f.ID, []string{"Tech", "Go", "Tech"})
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://deeper", SectionID: deep})
	if err := st.DeleteSection(ctx, f.ID, golang.ID); err != nil {
		t.Fatal(err)
	}
	if got, want := order(), []string{"News", "-Rust lang", "Tech"}; !slices.Equal(got, want) {
		t.Errorf("after delete %q, want %q", got, want)
	}
	srcs, _ := st.ListSources(ctx, f.ID)
	for _, s := range srcs {
		if s.SectionID != tech.ID || s.SectionName() != "Tech" {
			t.Errorf("%s should have moved to Tech: %+v", s.URL, s)
		}
	}
	if err := st.DeleteSection(ctx, other.ID, tech.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting through another feed: got %v, want ErrNotFound", err)
	}
}

func TestMoveSource(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
	other, _ := st.CreateFeed(ctx, "Other", "", "UTC")
	news, _ := st.CreateSection(ctx, f.ID, 0, "News")
	empty, _ := st.CreateSection(ctx, f.ID, 0, "Empty")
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
		root := BuildOutline(secs, srcs)
		list := func(o *Outline) string {
			var urls []string
			for _, s := range o.Sources {
				urls = append(urls, s.URL)
			}
			return strings.Join(urls, ",")
		}
		out := list(root)
		root.Walk(func(n *Outline, _ int) { out += " " + n.Section.Name + ":" + list(n) })
		return out
	}

	for _, tt := range []struct {
		src, before string
		section     int64
		want        string
	}{
		{"c", "a", 0, "c,a,b News:n1,n2 Empty:"},
		{"c", "", 0, "a,b,c News:n1,n2 Empty:"},
		{"a", "n2", news.ID, "b,c News:n1,a,n2 Empty:"},
		{"n1", "", news.ID, "b,c News:a,n2,n1 Empty:"},
		{"b", "", empty.ID, "c News:a,n2,n1 Empty:b"},
		{"b", "c", 0, "b,c News:a,n2,n1 Empty:"},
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
	if got := layout(); got != "b,c,d News:a,n2,n1 Empty:" {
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
	if got := layout(); got != "b,c,d News:a,n2,n1 Empty:" {
		t.Errorf("failed moves changed the order: %q", got)
	}
}

func TestSortOutline(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
	zed, _ := st.CreateSection(ctx, f.ID, 0, "zed")
	st.CreateSection(ctx, f.ID, zed.ID, "Inner B")
	st.CreateSection(ctx, f.ID, zed.ID, "inner a")
	st.CreateSection(ctx, f.ID, 0, "Alpha")
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://c", Title: "carrot"})
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://b", Title: "Banana"})
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://a"}) // no title, so sorted by URL
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://z", Title: "Zucchini", SectionID: zed.ID})
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://y", Title: "yam", SectionID: zed.ID})

	layout := func(sources, sections SortOrder) string {
		if err := st.SetFeedSort(ctx, f.ID, sources, sections); err != nil {
			t.Fatal(err)
		}
		f, _ := st.GetFeedByID(ctx, f.ID)
		if f.SortSources != sources || f.SortSections != sections {
			t.Fatalf("saved %q, %q; want %q, %q", f.SortSources, f.SortSections, sources, sections)
		}
		secs, _ := st.ListSections(ctx, f.ID)
		srcs, _ := st.ListSources(ctx, f.ID)
		root := BuildOutline(secs, srcs)
		root.Sort(f, nil)
		list := func(o *Outline) string {
			var names []string
			for _, s := range o.Sources {
				names = append(names, s.DisplayName())
			}
			return strings.Join(names, ",")
		}
		out := list(root)
		root.Walk(func(n *Outline, _ int) { out += " " + n.Section.Name + ":" + list(n) })
		return out
	}
	for _, tt := range []struct {
		sources, sections SortOrder
		want              string
	}{
		{SortManual, SortManual, "carrot,Banana,http://a zed:Zucchini,yam Inner B: inner a: Alpha:"},
		{SortName, SortManual, "Banana,carrot,http://a zed:yam,Zucchini Inner B: inner a: Alpha:"},
		{SortManual, SortName, "carrot,Banana,http://a Alpha: zed:Zucchini,yam inner a: Inner B:"},
		{SortName, SortName, "Banana,carrot,http://a Alpha: zed:yam,Zucchini inner a: Inner B:"},
		// Going back to manual restores the arranged order.
		{SortManual, SortManual, "carrot,Banana,http://a zed:Zucchini,yam Inner B: inner a: Alpha:"},
	} {
		if got := layout(tt.sources, tt.sections); got != tt.want {
			t.Errorf("sources %q, sections %q: got %q, want %q", tt.sources, tt.sections, got, tt.want)
		}
	}
}

func TestFields(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	// Author is built in, and filled in from the feed.
	fields, _ := st.ListFields(ctx)
	if len(fields) != 1 || fields[0].Name != "Author" || fields[0].Fills != FillAuthor {
		t.Fatalf("built-in fields: %+v", fields)
	}
	author := fields[0]
	if _, err := st.CreateField(ctx, "author", FillNone); !errors.Is(err, ErrExists) {
		t.Errorf("same name, other case: %v", err)
	}
	schedule, _ := st.CreateField(ctx, "Schedule", FillNone)

	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://none", Title: "Aardvark"})
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://worked", Title: "How Business Worked",
		Values: map[int64]string{schedule.ID: "Weekly"}})
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://works", Title: "How Money Works"})
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://jo", Title: "Zed",
		Values: map[int64]string{author.ID: "alice", schedule.ID: " ", 999: "gone"}})
	ids := map[string]int64{}
	srcs, _ := st.ListSources(ctx, f.ID)
	for _, s := range srcs {
		ids[s.URL] = s.ID
	}
	if v := srcs[3].Values; len(v) != 1 || v[author.ID] != "alice" {
		t.Errorf("blank values and unknown fields should be left out: %+v", v)
	}
	// Fetching fills in the feed's author but never replaces the user's, and
	// a fetch that doesn't say keeps the last one.
	st.RecordFetch(ctx, ids["http://works"], "", "Money Co", "", nil)
	st.RecordFetch(ctx, ids["http://worked"], "", "Money Co", "", nil)
	st.RecordFetch(ctx, ids["http://jo"], "", "Not Alice", "", nil)
	st.RecordFetch(ctx, ids["http://works"], "", "", "", nil)

	order := func(by Field) string {
		fields, _ := st.ListFields(ctx)
		srcs, _ := st.ListSources(ctx, f.ID)
		root := BuildOutline(nil, srcs)
		root.Sort(Feed{SortSources: SortByField(by.ID)}, fields)
		var out []string
		for _, s := range root.Sources {
			out = append(out, s.DisplayName()+"/"+s.Value(by))
		}
		return strings.Join(out, ", ")
	}
	// By value ignoring case, then by name; no value last.
	if got, want := order(author), "Zed/alice, How Business Worked/Money Co, How Money Works/Money Co, Aardvark/"; got != want {
		t.Errorf("by author: got %q, want %q", got, want)
	}
	if got, want := order(schedule), "How Business Worked/Weekly, Aardvark/, How Money Works/, Zed/"; got != want {
		t.Errorf("by schedule: got %q, want %q", got, want)
	}

	// A new address forgets the old feed's author, but not the user's values.
	_, err := st.EditSources(ctx, f.ID, []SourceEdit{
		{ID: ids["http://worked"], SourceFields: SourceFields{URL: "http://moved", Title: "How Business Worked"}},
		{ID: ids["http://jo"], SourceFields: SourceFields{URL: "http://jo2", Title: "Zed", Values: map[int64]string{author.ID: "alice"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := order(author), "Zed/alice, How Money Works/Money Co, Aardvark/, How Business Worked/"; got != want {
		t.Errorf("after edit: got %q, want %q", got, want)
	}

	// Renaming, reordering and deleting. Deleting a field drops its values
	// and puts feeds sorted by it back to as arranged.
	if err := st.RenameField(ctx, schedule.ID, "Author"); !errors.Is(err, ErrExists) {
		t.Errorf("rename to a taken name: %v", err)
	}
	st.RenameField(ctx, schedule.ID, "Uploads")
	st.MoveField(ctx, schedule.ID, true)
	if fields, _ := st.ListFields(ctx); fields[0].Name != "Uploads" || fields[1].Name != "Author" {
		t.Errorf("after rename and move: %+v", fields)
	}
	st.SetFeedSort(ctx, f.ID, SortByField(author.ID), SortManual)
	if err := st.DeleteField(ctx, author.ID); err != nil {
		t.Fatal(err)
	}
	if f, _ := st.GetFeedByID(ctx, f.ID); f.SortSources != SortManual {
		t.Errorf("sorted by a deleted field: %q", f.SortSources)
	}
	if srcs, _ := st.ListSources(ctx, f.ID); len(srcs[3].Values) != 0 {
		t.Errorf("a deleted field's values remain: %+v", srcs[3].Values)
	}

	// The built-in field can come back, once.
	back, err := st.RestoreField(ctx, FillAuthor)
	if err != nil || back.Name != "Author" || back.Fills != FillAuthor {
		t.Fatalf("restore: %+v, %v", back, err)
	}
	if again, _ := st.RestoreField(ctx, FillAuthor); again.ID != back.ID {
		t.Errorf("restoring twice made another field: %+v", again)
	}
	if got, _ := st.EnsureField(ctx, "uploads"); got.ID != schedule.ID {
		t.Errorf("ensure should find a field ignoring case: %+v", got)
	}
}

// migrateTo applies the first n migrations, as an older myfeed would have,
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

func TestArrange(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	fields, _ := st.ListFields(ctx)
	author := fields[0]
	day, _ := st.CreateField(ctx, "Day", FillNone)
	fields, _ = st.ListFields(ctx)
	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
	news, _ := st.CreateSection(ctx, f.ID, 0, "News")
	add := func(title, who string, section int64) {
		st.AddSource(ctx, f.ID, SourceFields{URL: "http://" + title, Title: title, SectionID: section,
			Values: map[int64]string{author.ID: who}})
	}
	add("Zeta", "Money Co", 0)
	add("Alpha", "", news.ID)
	add("Beta", "money co", news.ID) // the same group, ignoring case
	add("Gamma", "Ann", 0)
	sections, _ := st.ListSections(ctx, f.ID)
	sources, _ := st.ListSources(ctx, f.ID)

	layout := func(f Feed) string {
		root := Arrange(f, sections, sources, fields)
		list := func(o *Outline) string {
			var names []string
			for _, s := range o.Sources {
				names = append(names, s.DisplayName())
			}
			return strings.Join(names, ",")
		}
		out := list(root)
		root.Walk(func(n *Outline, _ int) { out += " " + n.Section.Name + ":" + list(n) })
		return out
	}
	for _, tt := range []struct {
		name string
		feed Feed
		want string
	}{
		{"sections", Feed{}, "Zeta,Gamma News:Alpha,Beta"},
		{"by author", Feed{Layout: GroupByField(author.ID)}, " Ann:Gamma Money Co:Zeta,Beta Other:Alpha"},
		{"by author, sorted", Feed{Layout: GroupByField(author.ID), SortSources: SortName}, " Ann:Gamma Money Co:Beta,Zeta Other:Alpha"},
		// Sorting sections A–Z doesn't move Other off the end.
		{"by a field nobody has", Feed{Layout: GroupByField(day.ID), SortSections: SortName}, " Other:Zeta,Alpha,Beta,Gamma"},
		{"by a deleted field", Feed{Layout: GroupByField(999)}, "Zeta,Gamma News:Alpha,Beta"},
	} {
		if got := layout(tt.feed); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}

	// Deleting the field a feed groups by puts it back to its sections.
	st.SetFeedLayout(ctx, f.ID, GroupByField(day.ID))
	if f, _ := st.GetFeedByID(ctx, f.ID); f.Layout != GroupByField(day.ID) {
		t.Fatalf("layout %q", f.Layout)
	}
	st.DeleteField(ctx, day.ID)
	if f, _ := st.GetFeedByID(ctx, f.ID); f.Layout != LayoutSections {
		t.Errorf("grouped by a deleted field: %q", f.Layout)
	}
}

func TestMigrationMovesAuthorsToFields(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// Just before fields.
	migrateTo(t, db, slices.IndexFunc(migrations, func(m migration) bool { return strings.Contains(m.sql, "CREATE TABLE fields") }))
	db.Exec(`INSERT INTO feeds (id, name, created_at, sort_sources) VALUES (1, 'F', 0, 'author')`)
	db.Exec(`INSERT INTO sources (id, feed_id, url, author, feed_author, created_at) VALUES
		(1, 1, 'http://a', 'Mine', 'Theirs', 0), (2, 1, 'http://b', '', 'Theirs', 0)`)
	db.Close()

	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fields, _ := st.ListFields(ctx)
	srcs, _ := st.ListSources(ctx, 1)
	if len(fields) != 1 || srcs[0].Value(fields[0]) != "Mine" || srcs[1].Value(fields[0]) != "Theirs" {
		t.Errorf("fields %+v, sources %+v", fields, srcs)
	}
	if f, _ := st.GetFeedByID(ctx, 1); f.SortSources != SortByField(fields[0].ID) {
		t.Errorf("sort %q", f.SortSources)
	}
}

func TestPerSourceLimits(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	set, err := st.GetSettings(ctx)
	if err != nil || set != DefaultSettings {
		t.Fatalf("defaults: %+v %v", set, err)
	}
	if err := st.SaveSettings(ctx, Settings{MaxPerSource: 7}); err != nil {
		t.Fatal(err)
	}
	st.SaveSettings(ctx, Settings{MaxPerSource: 8}) // saving again replaces it
	set, _ = st.GetSettings(ctx)

	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://own", MaxPerSource: 2})
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://inherits"})
	limits := func() []int {
		f, _ = st.GetFeedByID(ctx, f.ID)
		srcs, _ := st.ListSources(ctx, f.ID)
		return []int{set.PerSource(f, srcs[0]), set.PerSource(f, srcs[1]), set.FeedPerSource(f)}
	}
	if got := limits(); !slices.Equal(got, []int{2, 8, 8}) {
		t.Errorf("global default: %v", got)
	}
	st.SetFeedMaxPerSource(ctx, f.ID, 4)
	if got := limits(); !slices.Equal(got, []int{2, 4, 4}) {
		t.Errorf("feed default: %v", got)
	}
	srcs, _ := st.ListSources(ctx, f.ID)
	st.EditSources(ctx, f.ID, []SourceEdit{{ID: srcs[0].ID, SourceFields: SourceFields{URL: "http://own"}}})
	st.SetFeedMaxPerSource(ctx, f.ID, 0)
	if got := limits(); !slices.Equal(got, []int{8, 8, 8}) {
		t.Errorf("all inherited: %v", got)
	}
}

func TestThemeSettings(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	if set, _ := st.GetSettings(ctx); set.Theme != "auto" || set.CustomCSS != "" {
		t.Errorf("defaults: %+v", set)
	}
	if err := st.SaveSettings(ctx, Settings{MaxPerSource: 5, Theme: "nord", CustomCSS: "body { margin: 0 }"}); err != nil {
		t.Fatal(err)
	}
	if set, _ := st.GetSettings(ctx); set != (Settings{MaxPerSource: 5, Theme: "nord", CustomCSS: "body { margin: 0 }"}) {
		t.Errorf("saved: %+v", set)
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
	if set, _ := st.GetSettings(ctx); set.Theme != "auto" || set.MaxPerSource != 5 {
		t.Errorf("after deleting the chosen theme: %+v", set)
	}
	if err := st.DeleteTheme(ctx, "nord"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting twice: %v", err)
	}
}

func TestFilters(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	// The Shorts filter ships, switched off.
	filters, err := st.ListFilters(ctx)
	if err != nil || len(filters) != 1 {
		t.Fatalf("filters %+v %v", filters, err)
	}
	shorts := filters[0]
	if shorts.Name != "Hide YouTube Shorts" || shorts.Enabled || shorts.Action != Hide ||
		shorts.Describe() != `Hides stories whose link contains "youtube.com/shorts/"` {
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
	if !goOnly.Keeps(video) || goOnly.Keeps(short) || goOnly.Describe() != `Only shows stories whose title starts with "go "` {
		t.Error("an Only filter keeps just what it matches")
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
	if got := numbered.Describe(); got != `Hides stories whose title matches the pattern "#\d+$"` {
		t.Errorf("describe: %s", got)
	}
	if err := (Filter{Name: "x", Action: Hide, Field: FieldSummary, Match: MatchRegex, Pattern: "(a"}).Check(); err == nil ||
		!strings.HasPrefix(err.Error(), `"(a" isn't a regular expression myfeed understands (missing closing )`) {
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
	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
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
	other, _ := st.CreateFeed(ctx, "Other", "", "UTC")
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

func TestEditionBlocks(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	f, _ := st.CreateFeed(ctx, "F", "0 6 * * *", "UTC")
	day := func(d int) time.Time { return time.Date(2026, 10, d, 6, 0, 0, 0, time.UTC) }
	block := func(d int) Period { return Period{Start: day(d - 1), End: day(d)} }

	// The publisher's record.
	if _, ok, _ := st.LastBlockEnd(ctx, f.ID); ok {
		t.Error("nothing published, no last block")
	}
	st.RecordPublished(ctx, f.ID, block(19), day(19))
	st.RecordPublished(ctx, f.ID, Period{Start: day(19), End: day(20).Add(-time.Hour)}, day(20))
	// Early editions don't count as done.
	if end, ok, _ := st.LastBlockEnd(ctx, f.ID); !ok || !end.Equal(day(19)) {
		t.Errorf("last block = %v, %v", end, ok)
	}
	st.RecordPublished(ctx, f.ID, block(20), day(20))
	if end, _, _ := st.LastBlockEnd(ctx, f.ID); !end.Equal(day(20)) {
		t.Errorf("last block = %v", end)
	}

	// The archive.
	mon := addEdition(t, st, f, "/out/mon.html", block(19), day(19))
	tue := addEdition(t, st, f, "/out/tue.html", block(20), day(20))
	// A block has one edition.
	if _, err := st.AddEdition(ctx, Edition{Series: f.ID, FeedName: f.Name, Timezone: f.Timezone, Destination: "/out/again.html",
		Period: block(20), BlockEnd: day(20)}); !errors.Is(err, ErrExists) {
		t.Errorf("second edition of a block: got %v, want ErrExists", err)
	}
	if e, ok, _ := st.BlockEdition(ctx, f.ID, day(20)); !ok || e.ID != tue {
		t.Errorf("block edition = %+v, %v", e, ok)
	}
	// Made late, Wednesday's still goes between them by period.
	wed := addEdition(t, st, f, "/out/wed.html", block(21), day(21))
	thu := addEdition(t, st, f, "/out/thu.html", block(22), day(22))
	if _, err := st.db.Exec(`UPDATE editions SET sent_at = sent_at + 100 WHERE id = ?`, wed); err != nil {
		t.Fatal(err)
	}
	other, _ := st.CreateFeed(ctx, "Other", "", "UTC")
	addEdition(t, st, other, "/out/other.html", block(21), day(21))

	es, _ := st.ListEditions(ctx, 10, f.ID)
	var order []int64
	for _, e := range es {
		order = append(order, e.ID)
	}
	if want := []int64{thu, wed, tue, mon}; !slices.Equal(order, want) {
		t.Errorf("editions newest period first, without replaced ones: %v, want %v", order, want)
	}
	steps := func(id int64) string {
		e, _ := st.GetEdition(ctx, id)
		older, newer, hasOlder, hasNewer, err := st.AdjacentEditions(ctx, e)
		if err != nil {
			t.Fatal(err)
		}
		out := "-"
		if hasOlder {
			out = filepath.Base(older.Destination)
		}
		out += " "
		if hasNewer {
			out += filepath.Base(newer.Destination)
		} else {
			out += "-"
		}
		return out
	}
	for id, want := range map[int64]string{mon: "- tue.html", wed: "tue.html thu.html", thu: "wed.html -"} {
		if got := steps(id); got != want {
			t.Errorf("around %d: %s, want %s", id, got, want)
		}
	}
}

func TestListSeries(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	a, _ := st.CreateFeed(ctx, "A", "0 6 * * *", "UTC")
	b, _ := st.CreateFeed(ctx, "B", "0 6 * * *", "UTC")
	day := func(d int) time.Time { return time.Date(2026, 10, d, 6, 0, 0, 0, time.UTC) }
	block := func(d int) Period { return Period{Start: day(d - 1), End: day(d)} }
	addEdition(t, st, a, "/out/a19.html", block(19), day(19))
	addEdition(t, st, a, "/out/a20.html", block(20), day(20))
	addEdition(t, st, b, "/out/b21.html", block(21), day(21))

	sums, err := st.ListSeries(ctx)
	if err != nil || len(sums) != 2 {
		t.Fatalf("series = %+v, err=%v", sums, err)
	}
	// Newest first.
	if sums[0].Series != b.ID || sums[0].Count != 1 || sums[1].Series != a.ID || sums[1].Count != 2 ||
		sums[1].Latest.Destination != "/out/a20.html" {
		t.Errorf("series = %+v", sums)
	}
	if es, _ := st.EditionsBetween(ctx, a.ID, day(19), day(20)); len(es) != 1 || es[0].Destination != "/out/a20.html" {
		t.Errorf("between = %+v", es)
	}
	if e, ok, _ := st.BlockEdition(ctx, a.ID, day(20)); !ok || e.Destination != "/out/a20.html" {
		t.Errorf("block edition = %+v, %v", e, ok)
	}
	if _, ok, _ := st.BlockEdition(ctx, a.ID, day(21)); ok {
		t.Error("no edition for that block")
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
	es, _ := st.ListEditions(ctx, 10, 0)
	if len(es) != 1 || es[0].ID != 1 {
		t.Errorf("only the full edition should stay: %+v", es)
	}
	for f, want := range map[string]bool{full: true, preview: false, shared: false} {
		if _, err := os.Stat(f); (err == nil) != want {
			t.Errorf("%s exists = %v, want %v", filepath.Base(f), err == nil, want)
		}
	}
	var published int
	st.db.QueryRow(`SELECT COUNT(*) FROM published`).Scan(&published)
	if published != 1 {
		t.Errorf("published records = %d, want 1", published)
	}
}
