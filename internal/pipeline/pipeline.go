// Package pipeline wires together fetching, digest building and delivery.
package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"myfeed/internal/deliver"
	"myfeed/internal/digest"
	"myfeed/internal/fetch"
	"myfeed/internal/schedule"
	"myfeed/internal/store"
)

type Pipeline struct {
	Store     *store.Store
	Fetcher   *fetch.Fetcher
	Deliverer deliver.Deliverer
	Log       *slog.Logger
}

// RefreshStats summarises a fetch run.
type RefreshStats struct {
	Sources  int
	Failed   int
	NewItems int
}

// Refresh fetches sources and stores any new items. A failing source is
// logged and recorded but does not abort the run.
func (p *Pipeline) Refresh(ctx context.Context, sources []store.Source) (RefreshStats, error) {
	stats := RefreshStats{Sources: len(sources)}
	for _, r := range p.Fetcher.FetchAll(ctx, sources) {
		if err := p.Store.RecordFetch(ctx, r.Source.ID, r.Title, r.Author, r.Link, r.Err); err != nil {
			return stats, err
		}
		if r.Err != nil {
			stats.Failed++
			p.Log.Warn("fetch failed", "source", r.Source.URL, "err", r.Err)
			continue
		}
		n, err := p.Store.UpsertItems(ctx, r.Source.ID, r.Items)
		if err != nil {
			return stats, err
		}
		stats.NewItems += n
	}
	return stats, nil
}

// FetchAdded fetches the sources that weren't among before, ones just
// added by an import, so their stories and any problems with them show
// straight away.
func (p *Pipeline) FetchAdded(ctx context.Context, before []store.Source) (RefreshStats, error) {
	known := map[int64]bool{}
	for _, src := range before {
		known[src.ID] = true
	}
	all, err := p.Store.ListAllSources(ctx)
	if err != nil {
		return RefreshStats{}, err
	}
	var added []store.Source
	for _, src := range all {
		if !known[src.ID] {
			added = append(added, src)
		}
	}
	if len(added) == 0 {
		return RefreshStats{}, nil
	}
	return p.Refresh(ctx, added)
}

// Latest returns the feed's edition of its latest block that has ended by
// now, making it if it hasn't got one: fetching the feed's sources first,
// then building it from what's stored, so a block without stories gets an
// empty edition. It's false when none of the feed's blocks has ended.
func (p *Pipeline) Latest(ctx context.Context, feed store.Feed, now time.Time) (store.Edition, bool, error) {
	end := schedule.Prev(feed.Schedule, feed.Timezone, now.Add(time.Second))
	if end.IsZero() {
		return store.Edition{}, false, nil
	}
	if e, ok, err := p.Store.BlockEdition(ctx, feed.ID, end); err != nil || ok {
		return e, ok, err
	}
	sources, err := p.Store.ListSources(ctx, feed.ID)
	if err != nil {
		return store.Edition{}, false, err
	}
	if _, err := p.Refresh(ctx, sources); err != nil {
		return store.Edition{}, false, fmt.Errorf("refresh: %w", err)
	}
	d, err := digest.Build(ctx, p.Store, feed, end)
	if err != nil {
		return store.Edition{}, false, fmt.Errorf("build digest: %w", err)
	}
	msg, err := d.Render()
	if err != nil {
		return store.Edition{}, false, err
	}
	dest, err := p.Deliverer.Deliver(ctx, msg)
	if err != nil {
		return store.Edition{}, false, fmt.Errorf("deliver: %w", err)
	}
	// Hand the edition to the archive with all it needs, then note it in
	// the feed's own record.
	e := store.Edition{Series: feed.ID, FeedName: feed.Name, Timezone: feed.Timezone,
		Destination: dest, ItemCount: d.Count(), Period: d.Period, BlockEnd: end}
	if e.ID, err = p.Store.AddEdition(ctx, e); err != nil {
		return store.Edition{}, false, fmt.Errorf("archive edition: %w", err)
	}
	if err := p.Store.RecordPublished(ctx, feed.ID, d.Period, end); err != nil {
		return store.Edition{}, false, fmt.Errorf("record published: %w", err)
	}
	return e, true, nil
}
