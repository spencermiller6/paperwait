package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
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

func TestItemsDeliveredOnce(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
	st.AddSource(ctx, f.ID, SourceFields{URL: "http://a/feed", Title: "A"})
	srcs, _ := st.ListSources(ctx, f.ID)

	now := time.Now()
	items := []NewItem{
		{GUID: "1", Title: "new", PublishedAt: now},
		{GUID: "2", Title: "old", PublishedAt: now.Add(-30 * 24 * time.Hour)},
	}
	if n, err := st.UpsertItems(ctx, srcs[0].ID, items); err != nil || n != 2 {
		t.Fatalf("first upsert: n=%d err=%v", n, err)
	}
	if n, _ := st.UpsertItems(ctx, srcs[0].ID, items); n != 0 {
		t.Errorf("re-upsert inserted %d, want 0", n)
	}

	pending, err := st.PendingItems(ctx, f.ID, now.Add(-time.Hour))
	if err != nil || len(pending) != 1 || pending[0].Title != "new" {
		t.Fatalf("pending = %+v, err=%v", pending, err)
	}
	if _, err := st.RecordDelivery(ctx, f.ID, "x", []int64{pending[0].ID}); err != nil {
		t.Fatal(err)
	}
	if pending, _ := st.PendingItems(ctx, f.ID, now.Add(-time.Hour)); len(pending) != 0 {
		t.Errorf("delivered item still pending: %+v", pending)
	}
}

func TestDeliveries(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	a, _ := st.CreateFeed(ctx, "A", "", "America/New_York")
	b, _ := st.CreateFeed(ctx, "B", "", "UTC")
	if _, err := st.RecordDelivery(ctx, a.ID, "/out/a.html", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordDelivery(ctx, b.ID, "/out/b.html", nil); err != nil {
		t.Fatal(err)
	}

	ds, err := st.ListDeliveries(ctx, 10)
	if err != nil || len(ds) != 2 {
		t.Fatalf("list = %+v, err=%v", ds, err)
	}
	if ds[0].FeedName != "B" || ds[1].FeedName != "A" {
		t.Errorf("want newest first, got %s, %s", ds[0].FeedName, ds[1].FeedName)
	}
	if ds[1].Timezone != "America/New_York" || ds[1].Destination != "/out/a.html" {
		t.Errorf("unexpected delivery %+v", ds[1])
	}
	if ds, _ := st.ListDeliveries(ctx, 1); len(ds) != 1 {
		t.Errorf("limit ignored: got %d", len(ds))
	}

	got, err := st.GetDelivery(ctx, ds[0].ID)
	if err != nil || got.FeedName != "B" {
		t.Errorf("get = %+v, err=%v", got, err)
	}
	if _, err := st.GetDelivery(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing delivery: got %v, want ErrNotFound", err)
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
	st.RecordFetch(ctx, a.ID, "A's own title", "http://a/", nil)
	st.RecordFetch(ctx, b.ID, "B's own title", "", nil)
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

	unfetched, err := st.EditSources(ctx, f.ID, []SourceEdit{
		{ID: a.ID, SourceFields: SourceFields{URL: "http://a/feed", Title: "Mine", SiteURL: "http://a/", Folder: "News"}},
		{ID: b.ID, SourceFields: SourceFields{URL: "http://b2/feed", Folder: "Tech / Go"}},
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
	if g := got[0]; g.Title != "Mine" || g.FeedTitle != "A's own title" || g.SiteURL != "http://a/" || g.Folder != "News" || g.LastFetchedAt.IsZero() {
		t.Errorf("a: %+v", g)
	}
	if g := got[1]; g.URL != "http://b2/feed" || g.FeedTitle != "" || !g.LastFetchedAt.IsZero() || g.DisplayName() != "http://b2/feed" {
		t.Errorf("b should forget its old feed after a URL change: %+v", g)
	}
	if g := got[2]; g.URL != "http://c/feed" || g.SiteURL != "http://c/" {
		t.Errorf("c: %+v", g)
	}

	// Fetching never overwrites the user's title or website.
	st.RecordFetch(ctx, a.ID, "Renamed upstream", "http://elsewhere/", nil)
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
	for _, q := range []string{migrations[0], "PRAGMA user_version = 1",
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
