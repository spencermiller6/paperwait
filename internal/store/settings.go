package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
)

// Settings apply to every feed unless a feed or source overrides them.
type Settings struct {
	MaxPerSource int    // stories each source gets per edition
	Theme        string // the web UI's theme: a built-in or imported one's slug, or "auto"
	CustomCSS    string // added after the theme, to restyle anything
}

// DefaultSettings are used for any setting that hasn't been saved.
var DefaultSettings = Settings{MaxPerSource: 10, Theme: "auto"}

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
		case "theme":
			if value != "" {
				out.Theme = value
			}
		case "custom_css":
			out.CustomCSS = value
		}
	}
	return out, rows.Err()
}

// SaveSettings stores every setting. To change one, get them all, change it
// and save them all.
func (s *Store) SaveSettings(ctx context.Context, set Settings) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for key, value := range map[string]string{
		"max_per_source": strconv.Itoa(set.MaxPerSource),
		"theme":          set.Theme,
		"custom_css":     set.CustomCSS,
	} {
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value); err != nil {
			return err
		}
	}
	return tx.Commit()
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

// ---- imported themes ----

// A Theme is an imported colour scheme, kept as the scheme's own colours
// (Base16's base00 to base0F) so it can be exported again unchanged.
type Theme struct {
	Slug    string
	Name    string
	Author  string
	Variant string // "light" or "dark"
	Palette map[string]string
}

// ListThemes returns the imported themes, by name.
func (s *Store) ListThemes(ctx context.Context) ([]Theme, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT slug, name, author, variant, palette FROM themes ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Theme
	for rows.Next() {
		var t Theme
		var palette string
		if err := rows.Scan(&t.Slug, &t.Name, &t.Author, &t.Variant, &palette); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(palette), &t.Palette); err != nil {
			return nil, fmt.Errorf("theme %q: %w", t.Slug, err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SaveTheme adds an imported theme, or replaces the one with the same slug.
func (s *Store) SaveTheme(ctx context.Context, t Theme) error {
	palette, err := json.Marshal(t.Palette)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO themes (slug, name, author, variant, palette) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (slug) DO UPDATE SET name = excluded.name, author = excluded.author,
			variant = excluded.variant, palette = excluded.palette`,
		t.Slug, t.Name, t.Author, t.Variant, string(palette))
	return err
}

// DeleteTheme removes an imported theme. If it was the chosen one, the UI
// goes back to following the system.
func (s *Store) DeleteTheme(ctx context.Context, slug string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM themes WHERE slug = ?`, slug)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("theme %q: %w", slug, ErrNotFound)
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM settings WHERE key = 'theme' AND value = ?`, slug)
	return err
}
