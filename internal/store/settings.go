package store

import (
	"context"
	"strconv"
)

// Settings apply to every feed unless a feed or source overrides them.
type Settings struct {
	MaxPerSource int // stories each source gets per edition
}

// DefaultSettings are used for any setting that hasn't been saved.
var DefaultSettings = Settings{MaxPerSource: 10}

// GetSettings returns the saved settings, with defaults for the rest.
func (s *Store) GetSettings(ctx context.Context) (Settings, error) {
	out := DefaultSettings
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return out, err
		}
		switch key {
		case "max_per_source":
			if n, err := strconv.Atoi(value); err == nil && n > 0 {
				out.MaxPerSource = n
			}
		}
	}
	return out, rows.Err()
}

// SaveSettings stores every setting.
func (s *Store) SaveSettings(ctx context.Context, set Settings) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('max_per_source', ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, strconv.Itoa(set.MaxPerSource))
	return err
}

// PerSource is how many stories src gets in an edition of f: its own limit,
// else the feed's, else the global one.
func (set Settings) PerSource(f Feed, src Source) int {
	switch {
	case src.MaxPerSource > 0:
		return src.MaxPerSource
	case f.MaxPerSource > 0:
		return f.MaxPerSource
	}
	return set.MaxPerSource
}

// FeedPerSource is what a source of f without its own limit gets.
func (set Settings) FeedPerSource(f Feed) int { return set.PerSource(f, Source{}) }
