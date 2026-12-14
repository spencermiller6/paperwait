package store

import (
	"context"
	"testing"
	"time"
)

// A copied source keeps which of its stories are undated, and which have
// expired, so its copy doesn't store them again as new either.
func TestExpireStoriesCopies(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	a, _ := st.CreateFeed(ctx, "A", "", "UTC")
	b, _ := st.CreateFeed(ctx, "B", "", "UTC")
	st.AddSource(ctx, a.ID, SourceFields{URL: "http://a"})
	srcs, _ := st.ListSources(ctx, a.ID)
	now := time.Now()
	stories := []NewItem{
		{GUID: "older", Title: "older", PublishedAt: now.Add(-3 * time.Hour), Undated: true},
		{GUID: "newer", Title: "newer", PublishedAt: now.Add(-time.Hour), Undated: true},
	}
	st.UpsertItems(ctx, srcs[0].ID, stories)
	if n, err := st.ExpireStories(ctx, a.ID, now.Add(-2*time.Hour)); err != nil || n != 1 {
		t.Fatalf("expired %d, %v; want 1", n, err)
	}
	if n, _ := st.UpsertItems(ctx, srcs[0].ID, stories); n != 0 {
		t.Errorf("stored %d again, want 0", n)
	}
	// Expiring the other feed's stories leaves this one's.
	if n, _ := st.ExpireStories(ctx, b.ID, now); n != 0 {
		t.Errorf("expired %d of another feed's", n)
	}

	if _, err := st.CopySources(ctx, a.ID, b.ID, []int64{srcs[0].ID}); err != nil {
		t.Fatal(err)
	}
	copies, _ := st.ListSources(ctx, b.ID)
	if n, err := st.ExpireStories(ctx, b.ID, now); err != nil || n != 1 {
		t.Fatalf("expired %d of the copy's, %v; want 1", n, err)
	}
	if n, _ := st.UpsertItems(ctx, copies[0].ID, stories); n != 0 {
		t.Errorf("the copy stored %d again, want 0", n)
	}
	// Dated stories aren't remembered: the builder skips them by their date.
	st.UpsertItems(ctx, copies[0].ID, []NewItem{{GUID: "dated", Title: "dated", PublishedAt: now.Add(-time.Hour)}})
	st.ExpireStories(ctx, b.ID, now)
	if n, _ := st.UpsertItems(ctx, copies[0].ID, []NewItem{{GUID: "dated", Title: "dated", PublishedAt: now.Add(-time.Hour)}}); n != 1 {
		t.Errorf("a dated story stored %d times again, want 1", n)
	}
}
