package store

import (
	"context"
	"database/sql"
	"time"
)

// The publisher's record of what each feed has published, which decides
// what it publishes next. It's apart from the archive of editions, so what
// happens to an edition there never changes what's published.

// RecordPublished notes that the feed published an edition covering p, as
// part of the block ending at blockEnd, or zero for a feed without a
// schedule.
func (s *Store) RecordPublished(ctx context.Context, feedID int64, p Period, blockEnd time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO published (feed_id, period_start, period_end, block_end, made_at) VALUES (?, ?, ?, ?, ?)`,
		feedID, p.Start.Unix(), p.End.Unix(), nullTime(blockEnd), time.Now().Unix())
	return err
}

// LastPeriodEnd returns the end of the latest period the feed has published
// an edition for, and false if it has none.
func (s *Store) LastPeriodEnd(ctx context.Context, feedID int64) (time.Time, bool, error) {
	return s.lastTime(ctx, `SELECT MAX(period_end) FROM published WHERE feed_id = ?`, feedID)
}

// LastBlockEnd returns the end of the latest block of its schedule the feed
// has published a complete edition for, and false if it has none.
func (s *Store) LastBlockEnd(ctx context.Context, feedID int64) (time.Time, bool, error) {
	return s.lastTime(ctx, `SELECT MAX(block_end) FROM published WHERE feed_id = ? AND period_end >= block_end`, feedID)
}

func (s *Store) lastTime(ctx context.Context, query string, args ...any) (time.Time, bool, error) {
	var t sql.NullInt64
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&t); err != nil || !t.Valid {
		return time.Time{}, false, err
	}
	return time.Unix(t.Int64, 0), true, nil
}

// nullTime is t in Unix seconds, or NULL for the zero time.
func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.Unix()
}
