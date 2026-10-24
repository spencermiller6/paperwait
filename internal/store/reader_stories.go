package store

import (
	"context"
	"time"
)

// Item is a stored item along with the source it came from.
type Item struct {
	ID          int64
	SourceID    int64
	SourceName  string
	Title       string
	Link        string
	Summary     string
	Author      string
	PublishedAt time.Time
}

// A Period is a stretch of time, such as a block of a feed's schedule:
// stories published after Start, up to and including End.
type Period struct {
	Start, End time.Time
}

// PeriodItems returns the feed's items published in p, grouped by source (in
// source order), newest first within each.
func (s *Store) PeriodItems(ctx context.Context, feedID int64, p Period) ([]Item, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT i.id, i.source_id, COALESCE(NULLIF(s.title, ''), NULLIF(s.feed_title, ''), s.url),
		       i.title, i.link, i.summary, i.author, i.published_at
		FROM items i JOIN sources s ON s.id = i.source_id
		WHERE s.feed_id = ? AND i.published_at > ? AND i.published_at <= ?
		ORDER BY s.id, i.published_at DESC, i.id DESC`,
		feedID, p.Start.Unix(), p.End.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		var it Item
		var pub int64
		if err := rows.Scan(&it.ID, &it.SourceID, &it.SourceName, &it.Title, &it.Link,
			&it.Summary, &it.Author, &pub); err != nil {
			return nil, err
		}
		it.PublishedAt = time.Unix(pub, 0)
		out = append(out, it)
	}
	return out, rows.Err()
}
