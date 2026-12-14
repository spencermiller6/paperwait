package builder

import (
	"context"
	"time"

	"paperwait/internal/store"
)

// Editions are kept for a year after they end, and a story as long as its
// edition; saving a story keeps a copy for good.

// KeptSince returns when feed's oldest edition that hasn't expired starts:
// stories published at or before it are in expired editions. It's zero if
// the feed's schedule, running in tz, never runs, so nothing has expired.
func KeptSince(feed store.Feed, tz string, now time.Time) time.Time {
	end := BlockOf(feed, tz, now.AddDate(-1, 0, 0))
	if end.IsZero() {
		return time.Time{}
	}
	return Block(feed, tz, end).Start
}

// Expire deletes the stories of every feed whose editions have expired by
// now, and returns how many it deleted.
func (p *Builder) Expire(ctx context.Context, now time.Time) (int, error) {
	feeds, err := p.Store.ListFeeds(ctx)
	if err != nil {
		return 0, err
	}
	total, zones := 0, newZones(p.Store)
	for _, f := range feeds {
		tz, err := zones.of(ctx, f)
		if err != nil {
			return total, err
		}
		since := KeptSince(f, tz, now)
		if since.IsZero() {
			continue
		}
		n, err := p.Store.ExpireStories(ctx, f.ID, since)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// current drops the stories in editions that have expired, so fetching them
// again doesn't store them; feeds and zones cache what's looked up.
func (p *Builder) current(ctx context.Context, src store.Source, items []store.NewItem, feeds map[int64]store.Feed, zones *zones) ([]store.NewItem, error) {
	f, ok := feeds[src.FeedID]
	if !ok {
		var err error
		if f, err = p.Store.GetFeedByID(ctx, src.FeedID); err != nil {
			return nil, err
		}
		feeds[src.FeedID] = f
	}
	tz, err := zones.of(ctx, f)
	if err != nil {
		return nil, err
	}
	since := KeptSince(f, tz, time.Now())
	if since.IsZero() {
		return items, nil
	}
	var out []store.NewItem
	for _, it := range items {
		if it.PublishedAt.After(since) {
			out = append(out, it)
		}
	}
	return out, nil
}
