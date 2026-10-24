package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// A Feed is a curated "newspaper": a named set of sources with a schedule.
type Feed struct {
	ID       int64
	Name     string
	Schedule string // 5-field cron expression
	Timezone string // IANA zone the schedule is evaluated in
	// MaxPerSource caps the stories each source gets in an edition, unless
	// the source sets its own; zero means use the global setting.
	MaxPerSource int
	// SortSources and SortSections keep the feed's sources, and its
	// sections, in an order of their own instead of the one they were
	// arranged in.
	SortSources  SortOrder
	SortSections SortOrder
	CreatedAt    time.Time
	SourceCount  int
}

const feedCols = `f.id, f.name, f.schedule, f.timezone, COALESCE(f.max_per_source, 0), f.sort_sources, f.sort_sections, f.created_at,
	(SELECT COUNT(*) FROM sources WHERE feed_id = f.id)`

func scanFeed(sc interface{ Scan(...any) error }) (Feed, error) {
	var f Feed
	var created int64
	err := sc.Scan(&f.ID, &f.Name, &f.Schedule, &f.Timezone, &f.MaxPerSource, &f.SortSources, &f.SortSections, &created, &f.SourceCount)
	f.CreatedAt = time.Unix(created, 0)
	return f, err
}

func (s *Store) CreateFeed(ctx context.Context, name, schedule, tz string) (Feed, error) {
	if _, err := s.GetFeed(ctx, name); err == nil {
		return Feed{}, fmt.Errorf("feed %q: %w", name, ErrExists)
	} else if !errors.Is(err, ErrNotFound) {
		return Feed{}, err
	}
	// A feed starts with a section for its sources to go in.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Feed{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO feeds (name, schedule, timezone, created_at) VALUES (?, ?, ?, ?)`,
		name, schedule, tz, time.Now().Unix())
	if err != nil {
		return Feed{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Feed{}, err
	}
	if _, err := ensureSection(ctx, tx, id, []string{DefaultSection}); err != nil {
		return Feed{}, err
	}
	if err := tx.Commit(); err != nil {
		return Feed{}, err
	}
	return s.GetFeed(ctx, name)
}

func (s *Store) GetFeed(ctx context.Context, name string) (Feed, error) {
	f, err := scanFeed(s.db.QueryRowContext(ctx,
		`SELECT `+feedCols+` FROM feeds f WHERE f.name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return Feed{}, fmt.Errorf("feed %q: %w", name, ErrNotFound)
	}
	return f, err
}

func (s *Store) GetFeedByID(ctx context.Context, id int64) (Feed, error) {
	f, err := scanFeed(s.db.QueryRowContext(ctx,
		`SELECT `+feedCols+` FROM feeds f WHERE f.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Feed{}, fmt.Errorf("feed %d: %w", id, ErrNotFound)
	}
	return f, err
}

func (s *Store) ListFeeds(ctx context.Context) ([]Feed, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+feedCols+` FROM feeds f ORDER BY f.name`)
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

// UpdateFeed renames a feed and sets its schedule. It returns ErrExists if
// another feed already has the name.
func (s *Store) UpdateFeed(ctx context.Context, id int64, name, schedule, tz string) error {
	if other, err := s.GetFeed(ctx, name); err == nil && other.ID != id {
		return fmt.Errorf("feed %q: %w", name, ErrExists)
	} else if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE feeds SET name = ?, schedule = ?, timezone = ? WHERE id = ?`, name, schedule, tz, id)
	return err
}

// DeleteFeed deletes the feed, its sources and its record of what it has
// published. Its editions are the archive's, and stay.
func (s *Store) DeleteFeed(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM feeds WHERE id = ?`, id)
	return err
}
