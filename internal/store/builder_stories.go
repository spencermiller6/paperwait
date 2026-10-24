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
}

// UpsertItems stores items, ignoring ones already seen, and returns how many were new.
func (s *Store) UpsertItems(ctx context.Context, sourceID int64, items []NewItem) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO items (source_id, guid, title, link, summary, author, published_at, fetched_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (source_id, guid) DO NOTHING`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	now := time.Now().Unix()
	inserted := 0
	for _, it := range items {
		res, err := stmt.ExecContext(ctx, sourceID, it.GUID, it.Title, it.Link, it.Summary,
			it.Author, it.PublishedAt.Unix(), now)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		inserted += int(n)
	}
	return inserted, tx.Commit()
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
