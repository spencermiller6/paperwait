package store

import (
	"context"
	"fmt"
	"time"
)

// A SavedStory is a story saved for later: a copy of it, kept after its
// source or feed is removed.
type SavedStory struct {
	ID          int64
	ItemID      int64 // the stored story it's a copy of, or zero once that's gone
	FeedName    string
	SourceName  string
	Timezone    string // its feed's
	Title       string
	Link        string
	Summary     string
	Author      string
	PublishedAt time.Time
	SavedAt     time.Time
}

// SaveStory saves a copy of the stored story itemID, unless it's saved
// already. It returns ErrNotFound if there's no such story.
func (s *Store) SaveStory(ctx context.Context, itemID int64) error {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO saved (item_id, feed_name, source_name, timezone, title, link, summary, author, published_at, saved_at)
		SELECT i.id, f.name, COALESCE(NULLIF(s.title, ''), NULLIF(s.feed_title, ''), s.url), f.timezone,
		       i.title, i.link, i.summary, i.author, i.published_at, ?
		FROM items i JOIN sources s ON s.id = i.source_id JOIN feeds f ON f.id = s.feed_id
		WHERE i.id = ?
		ON CONFLICT (item_id) DO NOTHING`, time.Now().Unix(), itemID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM items WHERE id = ?)`, itemID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("story %d: %w", itemID, ErrNotFound)
	}
	return nil
}

// UnsaveStory removes the saved copy of the stored story itemID, if there is one.
func (s *Store) UnsaveStory(ctx context.Context, itemID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM saved WHERE item_id = ?`, itemID)
	return err
}

// RemoveSaved removes a saved story by its own ID.
func (s *Store) RemoveSaved(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM saved WHERE id = ?`, id)
	return err
}

// ListSaved returns the saved stories, the most recently saved first.
func (s *Store) ListSaved(ctx context.Context) ([]SavedStory, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, COALESCE(item_id, 0), feed_name, source_name, timezone, title, link, summary, author, published_at, saved_at
		FROM saved ORDER BY saved_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SavedStory
	for rows.Next() {
		var st SavedStory
		var pub, saved int64
		if err := rows.Scan(&st.ID, &st.ItemID, &st.FeedName, &st.SourceName, &st.Timezone, &st.Title,
			&st.Link, &st.Summary, &st.Author, &pub, &saved); err != nil {
			return nil, err
		}
		st.PublishedAt, st.SavedAt = time.Unix(pub, 0), time.Unix(saved, 0)
		out = append(out, st)
	}
	return out, rows.Err()
}

// SavedItems returns which stored stories are saved, by ID.
func (s *Store) SavedItems(ctx context.Context) (map[int64]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT item_id FROM saved WHERE item_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}
