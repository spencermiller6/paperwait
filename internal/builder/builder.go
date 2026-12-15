// Package builder is the half of paperwait that aggregates: it fetches feeds'
// sources and stores their stories, and knows the blocks of their schedules,
// fetching each feed as one ends. It knows nothing of how stories are read.
package builder

import (
	"context"
	"log/slog"
	"time"

	"paperwait/internal/builder/discover"
	"paperwait/internal/builder/fetch"
	"paperwait/internal/builder/ktn"
	"paperwait/internal/store"
)

// A Builder fetches feeds' sources into the store.
type Builder struct {
	Store   *store.Store
	Fetcher *fetch.Fetcher
	Log     *slog.Logger
	RSSHub  string // the address of an RSSHub server for Discover to ask, if any
	KTN     string // the address of a Kill the Newsletter server to make email sources at, if any
}

// RefreshStats summarizes a fetch run.
type RefreshStats struct {
	Sources  int
	Failed   int
	NewItems int
}

// Refresh fetches sources and stores any new items. A failing source is
// logged and recorded but does not abort the run.
func (p *Builder) Refresh(ctx context.Context, sources []store.Source) (RefreshStats, error) {
	stats := RefreshStats{Sources: len(sources)}
	feeds, zones := map[int64]store.Feed{}, newZones(p.Store)
	for _, r := range p.Fetcher.FetchAll(ctx, sources) {
		if err := p.Store.RecordFetch(ctx, r.Source.ID, r.Title, r.Author, r.Link, r.Err); err != nil {
			return stats, err
		}
		if r.Err != nil {
			stats.Failed++
			p.Log.Warn("fetch failed", "source", r.Source.ID, "host", hostOf(r.Source.URL), "err", r.Err)
			continue
		}
		if err := p.move(ctx, r.Source, r.MovedTo); err != nil {
			return stats, err
		}
		items, err := p.current(ctx, r.Source, r.Items, feeds, zones)
		if err != nil {
			return stats, err
		}
		n, err := p.Store.UpsertItems(ctx, r.Source.ID, items)
		if err != nil {
			return stats, err
		}
		stats.NewItems += n
	}
	return stats, nil
}

// Discover finds the feeds a link leads to: the link itself if it's a feed,
// or the ones its site offers (see discover.Finder.Find).
func (p *Builder) Discover(ctx context.Context, link string) ([]discover.Feed, error) {
	f := &discover.Finder{Client: p.Fetcher.Client, UserAgent: p.Fetcher.UserAgent, RSSHub: p.RSSHub}
	return f.Find(ctx, link)
}

// Describe reads what the page at link says about itself, to save it as a
// story (see discover.Finder.Describe).
func (p *Builder) Describe(ctx context.Context, link string) (discover.Page, error) {
	f := &discover.Finder{Client: p.Fetcher.Client, UserAgent: p.Fetcher.UserAgent}
	return f.Describe(ctx, link)
}

// An email source is a feed Kill the Newsletter makes, with its own email
// address: the mail sent there becomes its stories. It's fetched like any
// other source.
func (p *Builder) email() *ktn.Client {
	return &ktn.Client{Base: p.KTN, HTTP: p.Fetcher.Client, UserAgent: p.Fetcher.UserAgent}
}

// MakesEmailSources reports whether paperwait is set up to make email sources.
func (p *Builder) MakesEmailSources() bool { return p.KTN != "" }

// NewEmailSource makes an email source called name, returning its URL.
func (p *Builder) NewEmailSource(ctx context.Context, name string) (string, error) {
	return p.email().Create(ctx, name)
}

// DeleteEmailSource deletes the email source at url, so its address takes no
// more mail.
func (p *Builder) DeleteEmailSource(ctx context.Context, url string) error {
	return p.email().Delete(ctx, url)
}

// RemoveSource removes the feed's source at url. An email source's address
// is deleted too, unless a copy of the source in another feed still reads
// it. If deleting it fails, the source is still removed, and leftover is the
// page where the address can be deleted by hand.
func (p *Builder) RemoveSource(ctx context.Context, feedID int64, url string) (leftover string, err error) {
	if err := p.Store.RemoveSource(ctx, feedID, url); err != nil {
		return "", err
	}
	if left := p.releaseAddresses(ctx, []string{url}); len(left) > 0 {
		return left[0], nil
	}
	return "", nil
}

// DeleteFeed deletes the feed and its sources (see store.Store.DeleteFeed),
// and the addresses of its email sources as RemoveSource does. leftovers are
// the pages where any it couldn't delete can be deleted by hand.
func (p *Builder) DeleteFeed(ctx context.Context, feedID int64) (leftovers []string, err error) {
	sources, err := p.Store.ListSources(ctx, feedID)
	if err != nil {
		return nil, err
	}
	if err := p.Store.DeleteFeed(ctx, feedID); err != nil {
		return nil, err
	}
	var urls []string
	for _, src := range sources {
		urls = append(urls, src.URL)
	}
	return p.releaseAddresses(ctx, urls), nil
}

// releaseAddresses deletes the addresses of the email sources at urls,
// which have just been removed, that no other source still reads. It
// returns the pages where those it couldn't delete can be deleted by hand.
func (p *Builder) releaseAddresses(ctx context.Context, urls []string) (leftovers []string) {
	for _, url := range urls {
		if p.EmailAddress(url) == "" {
			continue
		}
		copies, err := p.Store.SourcesAt(ctx, url)
		if err == nil && len(copies) > 0 {
			continue
		}
		if err == nil {
			err = p.DeleteEmailSource(ctx, url)
		}
		if err != nil {
			p.Log.Warn("deleting email source", "host", hostOf(url), "err", err)
			leftovers = append(leftovers, p.EmailSettingsURL(url))
		}
	}
	return leftovers
}

// EmailAddress is the address of the email source at url, or "" if url isn't
// an email source.
func (p *Builder) EmailAddress(url string) string { return p.email().Address(url) }

// EmailSettingsURL is the page where the email source at url can be deleted
// by hand, if paperwait couldn't.
func (p *Builder) EmailSettingsURL(url string) string { return p.email().SettingsURL(url) }

// FetchAdded fetches the sources of st (an account's part of the store)
// that weren't among before, ones just added by an import, so their stories
// and any problems with them show straight away.
func (p *Builder) FetchAdded(ctx context.Context, st *store.Store, before []store.Source) (RefreshStats, error) {
	known := map[int64]bool{}
	for _, src := range before {
		known[src.ID] = true
	}
	all, err := st.ListAllSources(ctx)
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
func (p *Builder) RefreshFeed(ctx context.Context, feed store.Feed) (RefreshStats, error) {
	sources, err := p.Store.ListSources(ctx, feed.ID)
	if err != nil {
		return RefreshStats{}, err
	}
	return p.Refresh(ctx, sources)
}

// Blocks returns the span of the feed's blocks that have ended, its
// schedule running in tz: from the one its oldest stored story falls in, to
// the latest by now. It's false when the feed has no stories, or none of
// those blocks has ended.
func (p *Builder) Blocks(ctx context.Context, feed store.Feed, tz string, now time.Time) (first, last time.Time, ok bool, err error) {
	oldest, ok, err := p.Store.OldestStory(ctx, feed.ID)
	if err != nil || !ok {
		return first, last, false, err
	}
	first, last = BlockOf(feed, tz, oldest), LastRun(feed, tz, now)
	return first, last, !first.IsZero() && !last.IsZero() && !first.After(last), nil
}
