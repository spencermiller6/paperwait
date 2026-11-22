package store

import (
	"context"
	"fmt"
	"time"
)

// A SavedStory is a story saved for later: a copy of it, kept after its
// source or feed is removed. It's known by its source's URL and its guid, so
// it's saved in every feed with a copy of the source.
type SavedStory struct {
	ID          int64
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
// already. It returns ErrNotFound if there's no such story in the
// account's feeds.
func (s *Store) SaveStory(ctx context.Context, itemID int64) error {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO saved (user_id, source_url, guid, feed_name, source_name, timezone, title, link, summary, author, published_at, saved_at)
		SELECT f.user_id, s.url, i.guid, f.name, COALESCE(NULLIF(s.title, ''), NULLIF(s.feed_title, ''), s.url), f.timezone,
		       i.title, i.link, i.summary, i.author, i.published_at, ?
		FROM items i JOIN sources s ON s.id = i.source_id JOIN feeds f ON f.id = s.feed_id
		WHERE i.id = ? AND f.user_id = ?
		ON CONFLICT (user_id, source_url, guid) DO NOTHING`, time.Now().Unix(), itemID, s.user)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM items i JOIN sources s ON s.id = i.source_id
		JOIN feeds f ON f.id = s.feed_id WHERE i.id = ? AND f.user_id = ?)`, itemID, s.user).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("story %d: %w", itemID, ErrNotFound)
	}
	return nil
}

// UnsaveStory removes the saved copy of the stored story itemID, if there is one.
func (s *Store) UnsaveStory(ctx context.Context, itemID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM saved WHERE user_id = ? AND (source_url, guid) IN
		(SELECT s.url, i.guid FROM items i JOIN sources s ON s.id = i.source_id WHERE i.id = ?)`, s.user, itemID)
	return err
}

// RemoveSaved removes a saved story by its own ID.
func (s *Store) RemoveSaved(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM saved WHERE id = ? AND user_id = ?`, id, s.user)
	return err
}

// ListSaved returns the account's saved stories, the most recently saved first.
func (s *Store) ListSaved(ctx context.Context) ([]SavedStory, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, feed_name, source_name, timezone, title, link, summary, author, published_at, saved_at
		FROM saved WHERE user_id = ? ORDER BY saved_at DESC, id DESC`, s.user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SavedStory
	for rows.Next() {
		var st SavedStory
		var pub, saved int64
		if err := rows.Scan(&st.ID, &st.FeedName, &st.SourceName, &st.Timezone, &st.Title,
			&st.Link, &st.Summary, &st.Author, &pub, &saved); err != nil {
			return nil, err
		}
		st.PublishedAt, st.SavedAt = time.Unix(pub, 0), time.Unix(saved, 0)
		out = append(out, st)
	}
	return out, rows.Err()
}

// SavedItems returns which of the feed's stored stories are saved, by ID.
func (s *Store) SavedItems(ctx context.Context, feedID int64) (map[int64]bool, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT i.id FROM saved v
		JOIN sources s ON s.url = v.source_url AND s.feed_id = ?
		JOIN items i ON i.source_id = s.id AND i.guid = v.guid
		WHERE v.user_id = ?`, feedID, s.user)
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
