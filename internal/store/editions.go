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
	Period      Period    // what it covers: its block, or a preview's so far
	BlockEnd    time.Time // the scheduled run that ends its block, which it's dated by
	ReplacedBy  int64     // the newer edition of the same block that replaces it; zero if none
}

// Preview reports whether the edition was published before its block
// ended, so has only the stories so far; the full edition replaces it.
func (e Edition) Preview() bool { return e.Period.End.Before(e.BlockEnd) }

// Late reports whether the edition was made well after its block ended, as
// it was caught up after time off or built from the archive, so with the
// stories and settings of then rather than at the time.
func (e Edition) Late() bool { return e.SentAt.Sub(e.BlockEnd) > time.Hour }

const editionCols = `id, series, feed_name, timezone, destination, item_count, sent_at,
	period_start, period_end, block_end, COALESCE(replaced_by, 0)`

// scanFunc lets a function stand in for a row, to scan more columns around
// an edition's.
type scanFunc func(dest ...any) error

func (f scanFunc) Scan(dest ...any) error { return f(dest...) }

func scanEdition(sc interface{ Scan(...any) error }) (Edition, error) {
	var e Edition
	var sent, start, end, block int64
	err := sc.Scan(&e.ID, &e.Series, &e.FeedName, &e.Timezone, &e.Destination, &e.ItemCount, &sent,
		&start, &end, &block, &e.ReplacedBy)
	e.SentAt = time.Unix(sent, 0)
	e.Period = Period{Start: time.Unix(start, 0), End: time.Unix(end, 0)}
	e.BlockEnd = time.Unix(block, 0)
	return e, err
}

// AddEdition puts e in the archive and returns its ID. Another edition of
// the same series and block is replaced by it: it stays, but isn't listed.
func (s *Store) AddEdition(ctx context.Context, e Edition) (int64, error) {
	if e.BlockEnd.IsZero() {
		return 0, errors.New("an edition needs a block")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `
		INSERT INTO editions (series, feed_name, timezone, destination, item_count, sent_at, period_start, period_end, block_end)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.Series, e.FeedName, e.Timezone, e.Destination, e.ItemCount, time.Now().Unix(),
		e.Period.Start.Unix(), e.Period.End.Unix(), e.BlockEnd.Unix())
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE editions SET replaced_by = ? WHERE series = ? AND block_end = ? AND id != ?`,
		id, e.Series, e.BlockEnd.Unix(), id); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// ListEditions returns the most recent editions that haven't been replaced,
// newest block first: every series', or with series set, only that one's.
func (s *Store) ListEditions(ctx context.Context, limit int, series int64) ([]Edition, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+editionCols+` FROM editions
		WHERE replaced_by IS NULL AND (? = 0 OR series = ?)
		ORDER BY block_end DESC, id DESC LIMIT ?`, series, series, limit)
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
	e, err := scanEdition(s.db.QueryRowContext(ctx, `SELECT `+editionCols+` FROM editions WHERE id = ?`, id))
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
	rows, err := s.db.QueryContext(ctx, `SELECT `+editionCols+` FROM editions WHERE replaced_by = ?`, id)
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
	_, err = s.db.ExecContext(ctx, `DELETE FROM editions WHERE id = ? OR replaced_by = ?`, id, id)
	return gone, err
}

// AdjacentEditions returns the editions of e's series just before and after
// it by their block, leaving out replaced ones, with ok false at
// either end.
func (s *Store) AdjacentEditions(ctx context.Context, e Edition) (older, newer Edition, olderOK, newerOK bool, err error) {
	end := e.BlockEnd.Unix()
	older, err = scanEdition(s.db.QueryRowContext(ctx, `SELECT `+editionCols+` FROM editions
		WHERE series = ? AND replaced_by IS NULL AND id != ? AND (block_end < ? OR block_end = ? AND id < ?)
		ORDER BY block_end DESC, id DESC LIMIT 1`, e.Series, e.ID, end, end, e.ID))
	if olderOK = err == nil; err != nil && !errors.Is(err, sql.ErrNoRows) {
		return
	}
	newer, err = scanEdition(s.db.QueryRowContext(ctx, `SELECT `+editionCols+` FROM editions
		WHERE series = ? AND replaced_by IS NULL AND id != ? AND (block_end > ? OR block_end = ? AND id > ?)
		ORDER BY block_end, id LIMIT 1`, e.Series, e.ID, end, end, e.ID))
	if newerOK = err == nil; err != nil && !errors.Is(err, sql.ErrNoRows) {
		return
	}
	return older, newer, olderOK, newerOK, nil
}

// A SeriesSummary is one feed's editions in the archive, for listing them
// by feed: how many there are and the latest.
type SeriesSummary struct {
	Series int64
	Count  int
	Latest Edition // its name is the feed's latest
}

// ListSeries returns a summary of each series' editions, leaving out
// replaced ones, the one with the newest edition first.
func (s *Store) ListSeries(ctx context.Context) ([]SeriesSummary, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT n, `+editionCols+` FROM (
			SELECT *, COUNT(*) OVER (PARTITION BY series) AS n,
				ROW_NUMBER() OVER (PARTITION BY series ORDER BY block_end DESC, id DESC) AS r
			FROM editions WHERE replaced_by IS NULL)
		WHERE r = 1 ORDER BY block_end DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SeriesSummary
	for rows.Next() {
		var sum SeriesSummary
		e, err := scanEdition(scanFunc(func(dest ...any) error { return rows.Scan(append([]any{&sum.Count}, dest...)...) }))
		if err != nil {
			return nil, err
		}
		sum.Series, sum.Latest = e.Series, e
		out = append(out, sum)
	}
	return out, rows.Err()
}

// EditionsBetween returns the series' editions that haven't been replaced
// and whose block ends after from and by to, newest first.
func (s *Store) EditionsBetween(ctx context.Context, series int64, from, to time.Time) ([]Edition, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+editionCols+` FROM editions
		WHERE series = ? AND replaced_by IS NULL AND block_end > ? AND block_end <= ?
		ORDER BY block_end DESC, id DESC`, series, from.Unix(), to.Unix())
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

// BlockEdition returns the series' current edition of the block ending at
// end, and false if it has none.
func (s *Store) BlockEdition(ctx context.Context, series int64, end time.Time) (Edition, bool, error) {
	e, err := scanEdition(s.db.QueryRowContext(ctx, `SELECT `+editionCols+` FROM editions
		WHERE series = ? AND block_end = ? AND replaced_by IS NULL ORDER BY id DESC LIMIT 1`, series, end.Unix()))
	if errors.Is(err, sql.ErrNoRows) {
		return e, false, nil
	}
	return e, err == nil, err
}
