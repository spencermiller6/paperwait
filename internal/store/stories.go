package store

import (
	"context"
	"database/sql"
	"time"
)

// OldestStory returns when the feed's oldest stored story was published,
// and false if it has none.
func (s *Store) OldestStory(ctx context.Context, feedID int64) (time.Time, bool, error) {
	var t sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MIN(i.published_at) FROM items i JOIN sources s ON s.id = i.source_id
		WHERE s.feed_id = ?`, feedID).Scan(&t)
	if err != nil || !t.Valid {
		return time.Time{}, false, err
	}
	return time.Unix(t.Int64, 0), true, nil
}
