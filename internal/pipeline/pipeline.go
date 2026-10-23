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

// Result describes an edition. Items is zero when its block had nothing to
// show, and then there's no edition.
type Result struct {
	Destination string
	Items       int
	EditionID   int64
}

// PublishBlocks refreshes the feed's sources once, then builds and delivers
// the editions of its blocks ending at ends, in order. A block without
// stories gets no edition, and one that has an edition keeps it.
func (p *Pipeline) PublishBlocks(ctx context.Context, feed store.Feed, ends []time.Time) ([]Result, error) {
	if err := p.RefreshFeed(ctx, feed); err != nil {
		return nil, err
	}
	var out []Result
	for _, end := range ends {
		res, err := p.BuildBlock(ctx, feed, end)
		if err != nil {
			return out, err
		}
		out = append(out, res)
	}
	return out, nil
}

// RefreshFeed fetches the feed's sources.
func (p *Pipeline) RefreshFeed(ctx context.Context, feed store.Feed) error {
	sources, err := p.Store.ListSources(ctx, feed.ID)
	if err != nil {
		return err
	}
	if _, err := p.Refresh(ctx, sources); err != nil {
		return fmt.Errorf("refresh: %w", err)
	}
	return nil
}

// LatestBlock returns the end of the feed's latest block, among those that
// have ended since it was made, with an edition or stories for one; false
// if there's none.
func (p *Pipeline) LatestBlock(ctx context.Context, feed store.Feed, now time.Time) (time.Time, bool, error) {
	var latest time.Time
	if t, ok, err := p.Store.LatestStoryBefore(ctx, feed.ID, digest.LastRun(feed, now)); err != nil {
		return latest, false, err
	} else if ok {
		latest = digest.BlockOf(feed, t)
	}
	if es, err := p.Store.ListEditions(ctx, 1, feed.ID); err != nil {
		return latest, false, err
	} else if len(es) > 0 && es[0].BlockEnd.After(latest) {
		latest = es[0].BlockEnd
	}
	return latest, latest.After(feed.CreatedAt), nil
}

// BuildBlock returns the edition of the feed's block ending at end, having
// built and delivered it from the stories already stored if it hadn't got
// one.
func (p *Pipeline) BuildBlock(ctx context.Context, feed store.Feed, end time.Time) (Result, error) {
	if e, ok, err := p.Store.BlockEdition(ctx, feed.ID, end); err != nil || ok {
		return Result{Destination: e.Destination, Items: e.ItemCount, EditionID: e.ID}, err
	}
	d, err := digest.Build(ctx, p.Store, feed, end)
	if err != nil {
		return Result{}, fmt.Errorf("build digest: %w", err)
	}
	if d.Empty() {
		return Result{}, nil
	}
	msg, err := d.Render()
	if err != nil {
		return Result{}, err
	}
	dest, err := p.Deliverer.Deliver(ctx, msg)
	if err != nil {
		return Result{}, fmt.Errorf("deliver: %w", err)
	}
	// Hand the edition to the archive with all it needs, then note it in
	// the feed's own record.
	res := Result{Destination: dest, Items: d.Count()}
	res.EditionID, err = p.Store.AddEdition(ctx, store.Edition{Series: feed.ID, FeedName: feed.Name, Timezone: feed.Timezone,
		Destination: dest, ItemCount: d.Count(), Period: d.Period, BlockEnd: end})
	if err != nil {
		return Result{}, fmt.Errorf("archive edition: %w", err)
	}
	if err := p.Store.RecordPublished(ctx, feed.ID, d.Period, end); err != nil {
		return Result{}, fmt.Errorf("record published: %w", err)
	}
	return res, nil
}
