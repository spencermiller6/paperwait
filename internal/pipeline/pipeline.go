// Package pipeline wires together fetching, digest building and delivery.
package pipeline

import (
	"context"
	"fmt"
	"log/slog"

	"myfeed/internal/deliver"
	"myfeed/internal/digest"
	"myfeed/internal/fetch"
	"myfeed/internal/store"
)

type Pipeline struct {
	Store     *store.Store
	Fetcher   *fetch.Fetcher
	Deliverer deliver.Deliverer
	Digest    digest.Options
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
	DeliveryID  int64 // zero for previews
}

// Publish refreshes the feed's sources, builds an edition from unsent items
// and delivers it. With preview set, the items are not marked as delivered,
// so the same edition can be regenerated while iterating on the design.
func (p *Pipeline) Publish(ctx context.Context, feed store.Feed, preview bool) (Result, error) {
	sources, err := p.Store.ListSources(ctx, feed.ID)
	if err != nil {
		return Result{}, err
	}
	if _, err := p.Refresh(ctx, sources); err != nil {
		return Result{}, fmt.Errorf("refresh: %w", err)
	}

	d, err := digest.Build(ctx, p.Store, feed, p.Digest)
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
	res := Result{Destination: dest, Items: len(d.ItemIDs)}
	if !preview {
		if res.DeliveryID, err = p.Store.RecordDelivery(ctx, feed.ID, dest, d.ItemIDs); err != nil {
			return Result{}, fmt.Errorf("record delivery: %w", err)
		}
	}
	return res, nil
}
