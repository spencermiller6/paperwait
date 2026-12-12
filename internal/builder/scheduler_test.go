package builder

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"paperwait/internal/builder/fetch"
	"paperwait/internal/store"
)

func TestFetchAsBlocksEnd(t *testing.T) {
	ctx := context.Background()
	st, err := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	var announced []time.Time
	s := &Scheduler{Store: st, Log: log, fetched: map[int64]time.Time{},
		Builder:  &Builder{Store: st, Fetcher: fetch.New(), Log: log},
		Announce: func(_ context.Context, _ store.Feed, end time.Time) { announced = append(announced, end) }}

	day := func(d int) time.Time { return time.Date(2026, 10, d, 6, 0, 0, 0, time.UTC) }
	f, _ := st.CreateFeed(ctx, "Daily", "0 6 * * *", "UTC")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://127.0.0.1:1/feed"}) // fetching fails at once
	fetchedAt := func() time.Time {
		srcs, _ := st.ListSources(ctx, f.ID)
		return srcs[0].LastFetchedAt
	}

	// Once a block has ended, the feed is fetched for it, once.
	s.fetch(ctx, day(22).Add(5*time.Second))
	first := fetchedAt()
	if first.IsZero() || !s.fetched[f.ID].Equal(day(22)) {
		t.Fatalf("fetched at %v, for %v", first, s.fetched[f.ID])
	}
	s.fetch(ctx, day(22).Add(time.Hour))
	if !s.fetched[f.ID].Equal(day(22)) {
		t.Errorf("fetched again within the block: %v", s.fetched[f.ID])
	}
	// And again when the next one ends.
	s.fetch(ctx, day(23).Add(5*time.Second))
	if !s.fetched[f.ID].Equal(day(23)) {
		t.Errorf("not fetched for the next block: %v", s.fetched[f.ID])
	}
	// Each block is announced once it's fetched.
	if len(announced) != 2 || !announced[0].Equal(day(22)) || !announced[1].Equal(day(23)) {
		t.Errorf("announced %v", announced)
	}

	// A suspended account's feeds aren't fetched or announced, and once it's
	// resumed they pick up at the next block, not the ones missed.
	if err := st.SetSuspended(ctx, st.Account(), true); err != nil {
		t.Fatal(err)
	}
	before := fetchedAt()
	s.fetch(ctx, day(24).Add(5*time.Second))
	s.fetch(ctx, day(25).Add(5*time.Second))
	if err := st.SetSuspended(ctx, st.Account(), false); err != nil {
		t.Fatal(err)
	}
	s.fetch(ctx, day(25).Add(time.Hour))
	if !fetchedAt().Equal(before) || len(announced) != 2 {
		t.Errorf("suspended or just resumed: fetched at %v, was %v; announced %v", fetchedAt(), before, announced)
	}
	s.fetch(ctx, day(26).Add(5*time.Second))
	if len(announced) != 3 || !announced[2].Equal(day(26)) {
		t.Errorf("resumed, at the next block: announced %v", announced)
	}
}
