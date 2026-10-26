package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// DeliveryMode returns how the feed's editions are delivered besides the
// web, or "" if they aren't.
func (s *Store) DeliveryMode(ctx context.Context, feedID int64) (string, error) {
	var mode string
	err := s.db.QueryRowContext(ctx, `SELECT mode FROM feed_delivery WHERE feed_id = ?`, feedID).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return mode, err
}

// SetDeliveryMode sets how the feed's editions are delivered besides the
// web; "" for not at all, which also forgets what was delivered.
func (s *Store) SetDeliveryMode(ctx context.Context, feedID int64, mode string) error {
	if mode == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM feed_delivery WHERE feed_id = ?`, feedID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO feed_delivery (feed_id, mode) VALUES (?, ?)
		ON CONFLICT (feed_id) DO UPDATE SET mode = excluded.mode`, feedID, mode)
	return err
}

// MarkDelivered records the block ending at blockEnd as the feed's latest
// delivered. It reports false, recording nothing, if the feed isn't
// delivered or that block (or a later one) already was.
func (s *Store) MarkDelivered(ctx context.Context, feedID int64, blockEnd time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE feed_delivery SET sent_block_end = ?
		WHERE feed_id = ? AND sent_block_end < ?`, blockEnd.Unix(), feedID, blockEnd.Unix())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
