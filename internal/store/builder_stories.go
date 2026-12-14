package store

import (
	"context"
	"database/sql"
	"time"
)

// NewItem is an item parsed from a source, ready to be stored.
type NewItem struct {
	GUID        string
	Title       string
	Link        string
	Summary     string
	Author      string
	PublishedAt time.Time
	Undated     bool // the feed gave no date, so PublishedAt is when it was fetched
}

// UpsertItems stores items, ignoring ones already seen, and returns how many
// were new. An undated story whose edition has expired (see ExpireStories)
// counts as seen.
func (s *Store) UpsertItems(ctx context.Context, sourceID int64, items []NewItem) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO items (source_id, guid, title, link, summary, author, published_at, fetched_at, undated)
		SELECT ?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9
		WHERE NOT EXISTS (SELECT 1 FROM expired_stories WHERE source_id = ?1 AND guid = ?2)
		ON CONFLICT (source_id, guid) DO NOTHING`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	now := time.Now().Unix()
	inserted := 0
	for _, it := range items {
		res, err := stmt.ExecContext(ctx, sourceID, it.GUID, it.Title, it.Link, it.Summary,
			it.Author, it.PublishedAt.Unix(), now, it.Undated)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		inserted += int(n)
	}
	return inserted, tx.Commit()
}

// ExpireStories deletes the feed's stories published at or before t, those
// whose editions have expired, and returns how many it deleted. The undated
// ones are remembered, so fetching them again doesn't store them as new.
func (s *Store) ExpireStories(ctx context.Context, feedID int64, t time.Time) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	const expired = `FROM items WHERE published_at <= ? AND source_id IN (SELECT id FROM sources WHERE feed_id = ?)`
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO expired_stories (source_id, guid)
		SELECT source_id, guid `+expired+` AND undated = 1`, t.Unix(), feedID); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `DELETE `+expired, t.Unix(), feedID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), tx.Commit()
}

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
