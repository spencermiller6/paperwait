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

func TestPublishLatest(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := &Scheduler{Store: st, Log: log, tried: map[int64]time.Time{}, Pipeline: &pipeline.Pipeline{
		Store: st, Fetcher: fetch.New(), Deliverer: deliver.File{Dir: t.TempDir()}, Log: log}}

	day := func(d int) time.Time { return time.Date(2026, 10, d, 6, 0, 0, 0, time.UTC) }
	f, _ := st.CreateFeed(ctx, "Daily", "0 6 * * *", "UTC")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://127.0.0.1:1/feed"}) // fetching fails at once
	srcs, _ := st.ListSources(ctx, f.ID)
	st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{
		{GUID: "tue", Title: "tue", PublishedAt: day(20).Add(2 * time.Hour)},
		{GUID: "wed", Title: "wed", PublishedAt: day(21).Add(2 * time.Hour)},
	})

	// Back on Thursday after days off: only the latest block, Wednesday
	// to Thursday, gets an edition.
	s.publish(ctx, day(22).Add(5*time.Second))
	es, _ := st.ListEditions(ctx, 10, 0)
	if len(es) != 1 || !es[0].BlockEnd.Equal(day(22)) || es[0].ItemCount != 1 || !es[0].Period.Start.Equal(day(21)) {
		t.Fatalf("editions: %+v", es)
	}
	// Nothing more until Friday's run, and then Friday's.
	s.publish(ctx, day(22).Add(time.Hour))
	if es, _ := st.ListEditions(ctx, 10, 0); len(es) != 1 {
		t.Errorf("made more editions: %+v", es)
	}
	s.publish(ctx, day(23).Add(5*time.Second))
	if es, _ := st.ListEditions(ctx, 10, 0); len(es) != 2 || !es[0].BlockEnd.Equal(day(23)) || es[0].ItemCount != 0 {
		t.Errorf("Friday's: %+v", es)
	}
}
