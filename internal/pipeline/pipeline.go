// Package pipeline fetches feeds' sources and knows which blocks of their
// schedules have stories to read.
package pipeline

import (
	"context"
	"log/slog"
	"time"

	"myfeed/internal/digest"
	"myfeed/internal/fetch"
	"myfeed/internal/store"
)

type Pipeline struct {
	Store   *store.Store
	Fetcher *fetch.Fetcher
	Log     *slog.Logger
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

// RefreshFeed fetches the feed's sources.
func (p *Pipeline) RefreshFeed(ctx context.Context, feed store.Feed) (RefreshStats, error) {
	sources, err := p.Store.ListSources(ctx, feed.ID)
	if err != nil {
		return RefreshStats{}, err
	}
	return p.Refresh(ctx, sources)
}

// Blocks returns the span of the feed's blocks that have ended: from the
// one its oldest stored story falls in, to the latest by now. It's false
// when the feed has no stories, or none of those blocks has ended.
func (p *Pipeline) Blocks(ctx context.Context, feed store.Feed, now time.Time) (first, last time.Time, ok bool, err error) {
	oldest, ok, err := p.Store.OldestStory(ctx, feed.ID)
	if err != nil || !ok {
		return first, last, false, err
	}
	first, last = digest.BlockOf(feed, oldest), digest.LastRun(feed, now)
	return first, last, !first.IsZero() && !last.IsZero() && !first.After(last), nil
}
