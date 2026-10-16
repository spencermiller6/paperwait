package store

import (
	"context"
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

	added, err := st.AddSource(ctx, f.ID, "http://a/feed", "A")
	if err != nil || !added {
		t.Fatalf("add source: added=%v err=%v", added, err)
	}
	if added, _ := st.AddSource(ctx, f.ID, "http://a/feed", "A"); added {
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
	st.AddSource(ctx, f.ID, "http://a/feed", "A")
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
