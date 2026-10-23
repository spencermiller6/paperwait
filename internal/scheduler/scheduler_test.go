package scheduler

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"myfeed/internal/deliver"
	"myfeed/internal/fetch"
	"myfeed/internal/pipeline"
	"myfeed/internal/store"
)

func TestCatchUp(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := &Scheduler{Store: st, Log: log, done: map[int64]time.Time{}, Pipeline: &pipeline.Pipeline{
		Store: st, Fetcher: fetch.New(), Deliverer: deliver.File{Dir: t.TempDir()}, Log: log}}

	day := func(d int) time.Time { return time.Date(2026, 10, d, 6, 0, 0, 0, time.UTC) }
	f, _ := st.CreateFeed(ctx, "Daily", "0 6 * * *", "UTC")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://127.0.0.1:1/feed"}) // fetching fails at once
	srcs, _ := st.ListSources(ctx, f.ID)
	// Stories on Monday and Tuesday mornings, and none on Wednesday.
	st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{
		{GUID: "mon", Title: "mon", PublishedAt: day(19).Add(2 * time.Hour)},
		{GUID: "tue", Title: "tue", PublishedAt: day(20).Add(2 * time.Hour)},
	})
	// The last block published was Monday's.
	if err := st.RecordPublished(ctx, f.ID, store.Period{Start: day(18), End: day(19)}, day(19)); err != nil {
		t.Fatal(err)
	}

	// Back on Thursday: Tuesday's, Wednesday's and Thursday's blocks get an
	// edition each, Thursday's with no stories.
	s.catchUp(ctx, day(22).Add(5*time.Second))
	ds, _ := st.ListEditions(ctx, 10, 0)
	if len(ds) != 3 {
		t.Fatalf("editions: %+v", ds)
	}
	if !ds[0].BlockEnd.Equal(day(22)) || ds[0].ItemCount != 0 {
		t.Errorf("Thursday's block: %+v", ds[0])
	}
	ds = ds[1:]
	if !ds[0].BlockEnd.Equal(day(21)) || ds[0].ItemCount != 1 || !ds[0].Period.Start.Equal(day(20)) {
		t.Errorf("Wednesday's block: %+v", ds[0])
	}
	if !ds[1].BlockEnd.Equal(day(20)) || ds[1].ItemCount != 1 {
		t.Errorf("Tuesday's block: %+v", ds[1])
	}
	if !s.done[f.ID].Equal(day(22)) {
		t.Errorf("done up to %v", s.done[f.ID])
	}
	// Nothing more until Friday's run.
	s.catchUp(ctx, day(22).Add(time.Hour))
	if ds, _ := st.ListEditions(ctx, 10, 0); len(ds) != 3 {
		t.Errorf("made more editions: %d", len(ds))
	}

	// A new feed starts with the next block to end.
	g, _ := st.CreateFeed(ctx, "New", "0 6 * * *", "UTC")
	s.catchUp(ctx, day(22).Add(2*time.Hour))
	if !s.done[g.ID].Equal(day(22)) {
		t.Errorf("new feed done up to %v", s.done[g.ID])
	}
}
