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

// Result describes a produced edition. Items is zero when there was nothing new.
type Result struct {
	Destination string
	Items       int
	EditionID   int64 // zero for previews
}

// Publish refreshes the feed's sources, then builds and delivers a preview
// of the current block's edition, with its stories so far, which the full
// edition replaces in the archive when the block ends. With preview set,
// it's only shown: not archived or recorded.
func (p *Pipeline) Publish(ctx context.Context, feed store.Feed, preview bool) (Result, error) {
	if err := p.refreshFeed(ctx, feed); err != nil {
		return Result{}, err
	}
	period, blockEnd := digest.Current(feed, time.Now())
	return p.publish(ctx, feed, period, blockEnd, preview)
}

// PublishBlocks refreshes the feed's sources once, then builds and delivers
// the editions of its blocks ending at ends, in order. A block without
// stories gets no edition.
func (p *Pipeline) PublishBlocks(ctx context.Context, feed store.Feed, ends []time.Time) ([]Result, error) {
	if err := p.refreshFeed(ctx, feed); err != nil {
		return nil, err
	}
	var out []Result
	for _, end := range ends {
		res, err := p.publish(ctx, feed, digest.Block(feed, end), end, false)
		if err != nil {
			return out, err
		}
		out = append(out, res)
	}
	return out, nil
}

// BuildBlock builds and delivers the edition of the feed's past block ending
// at end from the stories already stored, without fetching.
func (p *Pipeline) BuildBlock(ctx context.Context, feed store.Feed, end time.Time) (Result, error) {
	return p.publish(ctx, feed, digest.Block(feed, end), end, false)
}

func (p *Pipeline) refreshFeed(ctx context.Context, feed store.Feed) error {
	sources, err := p.Store.ListSources(ctx, feed.ID)
	if err != nil {
		return err
	}
	if _, err := p.Refresh(ctx, sources); err != nil {
		return fmt.Errorf("refresh: %w", err)
	}
	return nil
}

func (p *Pipeline) publish(ctx context.Context, feed store.Feed, period store.Period, blockEnd time.Time, preview bool) (Result, error) {
	d, err := digest.Build(ctx, p.Store, feed, period, blockEnd)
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
	res := Result{Destination: dest, Items: d.Count()}
	if preview {
		return res, nil
	}
	// Hand the edition to the archive with all it needs, then note it in
	// the feed's own record.
	res.EditionID, err = p.Store.AddEdition(ctx, store.Edition{Series: feed.ID, FeedName: feed.Name, Timezone: feed.Timezone,
		Destination: dest, ItemCount: d.Count(), Period: period, BlockEnd: blockEnd})
	if err != nil {
		return Result{}, fmt.Errorf("archive edition: %w", err)
	}
	if err := p.Store.RecordPublished(ctx, feed.ID, period, blockEnd); err != nil {
		return Result{}, fmt.Errorf("record published: %w", err)
	}
	return res, nil
}
