package digest

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"myfeed/internal/store"
)

func TestBuildAndRender(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	feed, _ := st.CreateFeed(ctx, "Morning <Post>", "", "UTC")
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://a/feed", Title: "Wire"})
	srcs, _ := st.ListSources(ctx, feed.ID)

	now := time.Now()
	var items []store.NewItem
	for i := 0; i < 15; i++ {
		items = append(items, store.NewItem{
			GUID: string(rune('a' + i)), Title: "story", Link: "http://x/" + string(rune('a'+i)),
			PublishedAt: now.Add(-time.Duration(i) * time.Minute),
		})
	}
	items[0].Title = "<script>alert(1)</script>"
	st.UpsertItems(ctx, srcs[0].ID, items)

	d, err := Build(ctx, st, feed, Options{MaxPerSource: 5, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if d.Empty() || len(d.ItemIDs) != 5 {
		t.Fatalf("want 5 items (per-source cap), got %d", len(d.ItemIDs))
	}

	msg, err := d.Render()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(msg.HTML, "<script>alert") || strings.Contains(msg.HTML, "Morning <Post>") {
		t.Error("HTML output is not escaped")
	}
	if !strings.Contains(msg.Text, "WIRE") || !strings.Contains(msg.Subject, "Morning <Post>") {
		t.Errorf("unexpected text/subject: %q / %q", msg.Text, msg.Subject)
	}
}

func TestBuildEmpty(t *testing.T) {
	ctx := context.Background()
	st, _ := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	defer st.Close()
	feed, _ := st.CreateFeed(ctx, "F", "", "UTC")
	d, err := Build(ctx, st, feed, Options{})
	if err != nil || !d.Empty() {
		t.Fatalf("empty=%v err=%v", d.Empty(), err)
	}
}
