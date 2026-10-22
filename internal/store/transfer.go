package store

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// A Transfer is the result of copying or moving sources to another feed.
type Transfer struct {
	Done    int      // sources copied or moved
	Skipped []Source // left where they were, as the other feed has their URL
}

// CopySources copies sources of the feed from to the feed to: the ones in
// ids, or with ids empty, all of them. Each copy keeps the source's name,
// its fields, its stories per edition, its filter choices and the stories
// fetched so far, and goes in the section of the same name in the other
// feed, which is made if it's missing. A source whose URL the other feed
// already has is skipped.
func (s *Store) CopySources(ctx context.Context, from, to int64, ids []int64) (Transfer, error) {
	return s.transfer(ctx, from, to, ids, false)
}

// MoveSources is CopySources, but takes the sources out of from: everything
// about them comes along, and a skipped source stays where it was.
func (s *Store) MoveSources(ctx context.Context, from, to int64, ids []int64) (Transfer, error) {
	return s.transfer(ctx, from, to, ids, true)
}

func (s *Store) transfer(ctx context.Context, from, to int64, ids []int64, move bool) (Transfer, error) {
	var res Transfer
	if from == to {
		return res, fmt.Errorf("sources are already in feed %d", to)
	}
	if _, err := s.GetFeedByID(ctx, to); err != nil {
		return res, err
	}
	// Read everything first: the one connection can't serve these and a
	// transaction at once.
	sources, err := s.ListSources(ctx, from)
	if err != nil {
		return res, err
	}
	if len(ids) > 0 {
		for _, id := range ids {
			if !slices.ContainsFunc(sources, func(src Source) bool { return src.ID == id }) {
				return res, fmt.Errorf("source %d: %w", id, ErrNotFound)
			}
		}
		sources = slices.DeleteFunc(sources, func(src Source) bool { return !slices.Contains(ids, src.ID) })
	}
	present, err := s.ListSources(ctx, to)
	if err != nil {
		return res, err
	}
	taken := map[string]bool{}
	for _, src := range present {
		taken[src.URL] = true
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()
	for _, src := range sources {
		if taken[src.URL] {
			res.Skipped = append(res.Skipped, src)
			continue
		}
		taken[src.URL] = true
		section, err := ensureSection(ctx, tx, to, src.SectionPath)
		if err != nil {
			return res, err
		}
		if move {
			_, err = tx.ExecContext(ctx, `UPDATE sources SET feed_id = ?, section_id = NULLIF(?, 0),
				position = `+nextSourcePosition+` WHERE id = ?`, to, section, to, src.ID)
			if err != nil {
				return res, err
			}
			res.Done++
			continue
		}
		r, err := tx.ExecContext(ctx, `
			INSERT INTO sources (feed_id, url, title, feed_title, feed_author, site_url, section_id, max_per_source,
				last_fetched_at, last_error, position, created_at)
			SELECT ?, url, title, feed_title, feed_author, site_url, NULLIF(?, 0), max_per_source,
				last_fetched_at, last_error, `+nextSourcePosition+`, ?
			FROM sources WHERE id = ?`, to, section, to, time.Now().Unix(), src.ID)
		if err != nil {
			return res, err
		}
		id, err := r.LastInsertId()
		if err != nil {
			return res, err
		}
		for _, q := range []string{
			`INSERT INTO field_values (source_id, field_id, value) SELECT ?, field_id, value FROM field_values WHERE source_id = ?`,
			`INSERT INTO filter_choices (filter_id, source_id, enabled) SELECT filter_id, ?, enabled FROM filter_choices WHERE source_id = ?`,
			`INSERT INTO items (source_id, guid, title, link, summary, author, published_at, fetched_at)
			 SELECT ?, guid, title, link, summary, author, published_at, fetched_at FROM items WHERE source_id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, id, src.ID); err != nil {
				return res, err
			}
		}
		res.Done++
	}
	return res, tx.Commit()
}

// DuplicateFeed makes a feed called name that's set up like f, with its
// schedule, zone, stories per source, layout, order and filter choices,
// but no sources yet.
func (s *Store) DuplicateFeed(ctx context.Context, f Feed, name string) (Feed, error) {
	dup, err := s.CreateFeed(ctx, name, f.Schedule, f.Timezone)
	if err != nil {
		return dup, err
	}
	if err := s.SetFeedMaxPerSource(ctx, dup.ID, f.MaxPerSource); err != nil {
		return dup, err
	}
	if err := s.SetFeedSort(ctx, dup.ID, f.SortSources, f.SortSections); err != nil {
		return dup, err
	}
	if err := s.SetFeedLayout(ctx, dup.ID, f.Layout); err != nil {
		return dup, err
	}
	choices, err := s.FeedChoices(ctx, f.ID)
	if err != nil {
		return dup, err
	}
	if err := s.SetFeedChoices(ctx, dup.ID, choices); err != nil {
		return dup, err
	}
	return s.GetFeedByID(ctx, dup.ID)
}
