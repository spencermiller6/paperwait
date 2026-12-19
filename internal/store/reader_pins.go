package store

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
)

// HomeFeedPrefix starts a "Home page" setting opening a pinned feed's latest
// edition, followed by the feed's ID (or in a backup, its name).
const HomeFeedPrefix = "feed:"

// HomeFeed is the "Home page" setting for opening a pinned feed's latest edition.
func HomeFeed(feedID int64) string { return HomeFeedPrefix + strconv.FormatInt(feedID, 10) }

// HomeFeedID returns the feed a "Home page" setting opens, if it opens one.
func HomeFeedID(home string) (int64, bool) {
	raw, ok := strings.CutPrefix(home, HomeFeedPrefix)
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	return id, err == nil
}

// PinnedFeeds returns the account's feeds pinned to the site's links, in
// the order the account keeps its feeds in.
func (s *Store) PinnedFeeds(ctx context.Context) ([]Feed, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+feedCols+` FROM feeds f JOIN feed_pins p ON p.feed_id = f.id
		WHERE f.user_id = ? ORDER BY f.position, f.id`, s.user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Feed
	for rows.Next() {
		f, err := scanFeed(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// SetFeedPinned pins the account's feed to the site's links, or unpins it.
// Unpinning a feed that's home makes "Editions" home instead.
func (s *Store) SetFeedPinned(ctx context.Context, feedID int64, pinned bool) error {
	if err := s.own(); err != nil {
		return err
	}
	if pinned {
		_, err := s.db.ExecContext(ctx, `INSERT INTO feed_pins (feed_id)
			SELECT id FROM feeds WHERE id = ? AND user_id = ? ON CONFLICT DO NOTHING`, feedID, s.user)
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM feed_pins WHERE feed_id IN (SELECT id FROM feeds WHERE id = ? AND user_id = ?)`,
		feedID, s.user); err != nil {
		return err
	}
	if err := s.resetHome(ctx, tx, feedID); err != nil {
		return err
	}
	return tx.Commit()
}

// resetHome makes "Editions" the home page of the feed's account if the feed
// is, for when it's unpinned or about to be deleted.
func (s *Store) resetHome(ctx context.Context, tx *sql.Tx, feedID int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = 'home' AND value = ?
		AND user_id IN (SELECT f.user_id FROM feeds f WHERE f.id = ? AND `+owned+`)`,
		append([]any{DefaultSettings.Home, HomeFeed(feedID), feedID}, s.ownedArgs()...)...)
	return err
}
