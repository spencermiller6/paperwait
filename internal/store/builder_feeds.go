package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// A Feed is a curated "newspaper": a named set of sources with a schedule,
// which runs in its account's time zone (Settings.Timezone).
type Feed struct {
	ID       int64
	UserID   int64 // the account it belongs to
	Name     string
	Schedule string // 5-field cron expression
	// SortSources and SortSections keep the feed's sources, and its
	// sections, in an order of their own instead of the one they were
	// arranged in.
	SortSources  SortOrder
	SortSections SortOrder
	CreatedAt    time.Time
	SourceCount  int
	Suspended    bool // its account is suspended, so it isn't fetched
}

const feedCols = `f.id, f.user_id, f.name, f.schedule, f.sort_sources, f.sort_sections, f.created_at,
	(SELECT COUNT(*) FROM sources WHERE feed_id = f.id), (SELECT suspended FROM users WHERE id = f.user_id)`

func scanFeed(sc interface{ Scan(...any) error }) (Feed, error) {
	var f Feed
	var created int64
	err := sc.Scan(&f.ID, &f.UserID, &f.Name, &f.Schedule, &f.SortSources, &f.SortSections, &created, &f.SourceCount, &f.Suspended)
	f.CreatedAt = time.Unix(created, 0)
	return f, err
}

// CreateFeed adds a feed to the account's.
func (s *Store) CreateFeed(ctx context.Context, name, schedule string) (Feed, error) {
	if err := s.own(); err != nil {
		return Feed{}, err
	}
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
	// It goes after the account's other feeds.
	res, err := tx.ExecContext(ctx,
		`INSERT INTO feeds (user_id, name, schedule, created_at, position) VALUES (?, ?, ?, ?,
			(SELECT COALESCE(MAX(position), 0) + 1 FROM feeds WHERE user_id = ?))`,
		s.user, name, schedule, time.Now().Unix(), s.user)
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

// GetFeed returns the account's feed with the name.
func (s *Store) GetFeed(ctx context.Context, name string) (Feed, error) {
	f, err := scanFeed(s.db.QueryRowContext(ctx,
		`SELECT `+feedCols+` FROM feeds f WHERE f.name = ? AND f.user_id = ?`, name, s.user))
	if errors.Is(err, sql.ErrNoRows) {
		return Feed{}, fmt.Errorf("feed %q: %w", name, ErrNotFound)
	}
	return f, err
}

// GetFeedByID returns the feed with the ID, if it's one this store may see.
func (s *Store) GetFeedByID(ctx context.Context, id int64) (Feed, error) {
	f, err := scanFeed(s.db.QueryRowContext(ctx,
		`SELECT `+feedCols+` FROM feeds f WHERE f.id = ? AND `+owned, append([]any{id}, s.ownedArgs()...)...))
	if errors.Is(err, sql.ErrNoRows) {
		return Feed{}, fmt.Errorf("feed %d: %w", id, ErrNotFound)
	}
	return f, err
}

// ListFeeds returns the account's feeds, or from the whole store every
// account's, in the order the account keeps them in (see MoveFeed).
func (s *Store) ListFeeds(ctx context.Context) ([]Feed, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+feedCols+` FROM feeds f WHERE `+owned+` ORDER BY f.user_id, f.position, f.id`,
		s.ownedArgs()...)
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
func (s *Store) UpdateFeed(ctx context.Context, id int64, name, schedule string) error {
	if other, err := s.GetFeed(ctx, name); err == nil && other.ID != id {
		return fmt.Errorf("feed %q: %w", name, ErrExists)
	} else if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE feeds SET name = ?, schedule = ? WHERE id = ? AND user_id = ?`, name, schedule, id, s.user)
	return err
}

// DeleteFeed deletes the feed, its sources and its record of what it has
// published. Its editions are the archive's, and stay. If the feed is the
// home page, "Editions" is instead.
func (s *Store) DeleteFeed(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.resetHome(ctx, tx, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM feeds WHERE id IN (SELECT id FROM feeds f WHERE f.id = ? AND `+owned+`)`,
		append([]any{id}, s.ownedArgs()...)...); err != nil {
		return err
	}
	return tx.Commit()
}
