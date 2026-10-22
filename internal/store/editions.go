package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The archive of editions. An edition is handed over by the publisher with
// everything it needs to be shown, and from then on is the archive's: it
// doesn't change with its feed's settings, and outlives the feed.

// An Edition is one published edition of a feed.
type Edition struct {
	ID int64
	// Series is the ID of the feed that published it, which no other feed
	// with editions will have, so a feed's editions go together after it's
	// renamed or deleted.
	Series      int64
	FeedName    string // as published
	Timezone    string // the feed's zone, for showing times
	Destination string
	ItemCount   int
	SentAt      time.Time
	Period      Period    // what it covers; older editions start at the zero Unix time
	BlockEnd    time.Time // the scheduled run that ends its block; zero without one
	ReplacedBy  int64     // the newer edition of the same block that replaces it; zero if none
}

// Partial reports whether the edition covers only part of its block, as it
// was published early.
func (e Edition) Partial() bool { return !e.BlockEnd.IsZero() && e.Period.End.Before(e.BlockEnd) }

const editionCols = `id, series, feed_name, timezone, destination, item_count, sent_at,
	period_start, period_end, COALESCE(block_end, 0), COALESCE(replaced_by, 0)`

func scanEdition(sc interface{ Scan(...any) error }) (Edition, error) {
	var e Edition
	var sent, start, end, block int64
	err := sc.Scan(&e.ID, &e.Series, &e.FeedName, &e.Timezone, &e.Destination, &e.ItemCount, &sent,
		&start, &end, &block, &e.ReplacedBy)
	e.SentAt = time.Unix(sent, 0)
	e.Period = Period{Start: time.Unix(start, 0), End: time.Unix(end, 0)}
	if block != 0 {
		e.BlockEnd = time.Unix(block, 0)
	}
	return e, err
}

// AddEdition puts e in the archive and returns its ID. Another edition of
// the same series and block is replaced by it: it stays, but isn't listed.
func (s *Store) AddEdition(ctx context.Context, e Edition) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `
		INSERT INTO deliveries (series, feed_name, timezone, destination, item_count, sent_at, period_start, period_end, block_end)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.Series, e.FeedName, e.Timezone, e.Destination, e.ItemCount, time.Now().Unix(),
		e.Period.Start.Unix(), e.Period.End.Unix(), nullTime(e.BlockEnd))
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if !e.BlockEnd.IsZero() {
		if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET replaced_by = ? WHERE series = ? AND block_end = ? AND id != ?`,
			id, e.Series, e.BlockEnd.Unix(), id); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

// ListEditions returns the most recent editions that haven't been replaced,
// newest period first: every series', or with series set, only that one's.
func (s *Store) ListEditions(ctx context.Context, limit int, series int64) ([]Edition, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+editionCols+` FROM deliveries
		WHERE replaced_by IS NULL AND (? = 0 OR series = ?)
		ORDER BY period_end DESC, id DESC LIMIT ?`, series, series, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Edition
	for rows.Next() {
		e, err := scanEdition(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) GetEdition(ctx context.Context, id int64) (Edition, error) {
	e, err := scanEdition(s.db.QueryRowContext(ctx, `SELECT `+editionCols+` FROM deliveries WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Edition{}, fmt.Errorf("edition %d: %w", id, ErrNotFound)
	}
	return e, err
}

// DeleteEdition removes an edition from the archive, along with the ones it
// replaced, and returns them all so the caller can remove what was
// delivered.
func (s *Store) DeleteEdition(ctx context.Context, id int64) ([]Edition, error) {
	e, err := s.GetEdition(ctx, id)
	if err != nil {
		return nil, err
	}
	gone := []Edition{e}
	rows, err := s.db.QueryContext(ctx, `SELECT `+editionCols+` FROM deliveries WHERE replaced_by = ?`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		old, err := scanEdition(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		gone = append(gone, old)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM deliveries WHERE id = ? OR replaced_by = ?`, id, id)
	return gone, err
}

// AdjacentEditions returns the editions of e's series just before and after
// it by the period they cover, leaving out replaced ones, with ok false at
// either end.
func (s *Store) AdjacentEditions(ctx context.Context, e Edition) (older, newer Edition, olderOK, newerOK bool, err error) {
	end := e.Period.End.Unix()
	older, err = scanEdition(s.db.QueryRowContext(ctx, `SELECT `+editionCols+` FROM deliveries
		WHERE series = ? AND replaced_by IS NULL AND id != ? AND (period_end < ? OR period_end = ? AND id < ?)
		ORDER BY period_end DESC, id DESC LIMIT 1`, e.Series, e.ID, end, end, e.ID))
	if olderOK = err == nil; err != nil && !errors.Is(err, sql.ErrNoRows) {
		return
	}
	newer, err = scanEdition(s.db.QueryRowContext(ctx, `SELECT `+editionCols+` FROM deliveries
		WHERE series = ? AND replaced_by IS NULL AND id != ? AND (period_end > ? OR period_end = ? AND id > ?)
		ORDER BY period_end, id LIMIT 1`, e.Series, e.ID, end, end, e.ID))
	if newerOK = err == nil; err != nil && !errors.Is(err, sql.ErrNoRows) {
		return
	}
	return older, newer, olderOK, newerOK, nil
}
