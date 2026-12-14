package builder

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"paperwait/internal/builder/fetch"
	"paperwait/internal/store"
)

func TestKeptSince(t *testing.T) {
	daily := store.Feed{Schedule: "0 6 * * *", Timezone: "UTC"}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	// The edition that ended on 2025-12-13 at 06:00 is over a year old;
	// the next, ending a day later, isn't, so it's the oldest kept.
	if got, want := KeptSince(daily, now), time.Date(2025, 12, 13, 6, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("KeptSince = %v, want %v", got, want)
	}
	if got := KeptSince(store.Feed{Schedule: "never", Timezone: "UTC"}, now); !got.IsZero() {
		t.Errorf("a schedule that never runs keeps everything: %v", got)
	}
}

func TestExpire(t *testing.T) {
	ctx := context.Background()
	st, err := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now()
	old := now.AddDate(-2, 0, 0)
	// The feed still lists an old dated story and an undated one.
	rss := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0"><channel><title>Wire</title>
			<item><guid>old</guid><title>old</title><pubDate>%s</pubDate></item>
			<item><guid>undated</guid><title>undated</title></item>
			<item><guid>new</guid><title>new</title><pubDate>%s</pubDate></item></channel></rss>`,
			old.Format(time.RFC1123Z), now.Add(-time.Hour).Format(time.RFC1123Z))
	}))
	defer rss.Close()
	p := &Builder{Store: st, Fetcher: fetch.New(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	f, _ := st.CreateFeed(ctx, "Morning", "0 6 * * *", "UTC")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: rss.URL})
	srcs, _ := st.ListSources(ctx, f.ID)
	stories := func() []string {
		items, _ := st.PeriodItems(ctx, f.ID, store.Period{Start: now.AddDate(-5, 0, 0), End: now.Add(time.Hour)})
		var out []string
		for _, it := range items {
			out = append(out, it.Title)
		}
		return out
	}

	// Stored before their editions expired: the undated one was first
	// fetched two years ago, so it's dated then.
	st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{
		{GUID: "old", Title: "old", PublishedAt: old},
		{GUID: "undated", Title: "undated", PublishedAt: old, Undated: true},
		{GUID: "kept", Title: "kept", PublishedAt: now.Add(-2 * time.Hour)},
	})
	if n, err := p.Expire(ctx, now); err != nil || n != 2 {
		t.Fatalf("expired %d, %v; want 2", n, err)
	}
	if got := fmt.Sprint(stories()); got != "[kept]" {
		t.Errorf("after expiring: %s", got)
	}

	// Fetching the feed again stores neither: the dated one by its date,
	// the undated one as it's remembered.
	stats, err := p.Refresh(ctx, srcs)
	if err != nil || stats.NewItems != 1 {
		t.Fatalf("refresh: %+v %v", stats, err)
	}
	if got := fmt.Sprint(stories()); got != "[new kept]" {
		t.Errorf("after fetching again: %s", got)
	}
}
