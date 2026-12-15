package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Settings are an account's, and apply to every one of its feeds.
type Settings struct {
	SkipEmpty  bool     // older and newer links skip editions with nothing in them
	Theme      string   // the web UI's color theme: a built-in or imported one's slug, or "auto"
	Design     string   // the web UI's design theme: a built-in or imported one's slug
	CustomCSS  string   // added after the themes, to restyle anything
	Home       string   // the web UI's page the site's address opens: "editions", "saved", "feeds", "filters", "settings" or a pinned feed's latest edition (see HomeFeed)
	Help       string   // whether the web UI shows its help text, such as hints under fields: "show" or "hide"
	DateOrder  string   // the order dates are shown in: "mdy", "dmy" or "ymd"
	Clock      string   // how times are shown: "12" (3:04 PM) or "24" (15:04)
	NewSaved   string   // where a newly saved story goes in its folder: "top" or "bottom"
	PickFolder string   // whether saving a story opens its folder menu: "on" or "off"
	Handles    string   // whether items that can be dragged show their handles: "show" or "hide"
	Pinned     []string // the item actions shown on their items instead of in ⋯ menus, such as "delete"
	EmailTo    string   // where feeds delivered by email are sent
	Timezone   string   // the IANA zone the account's feeds' schedules run in, and its dates and times are shown in
}

// DefaultSettings are used for any setting that hasn't been saved.
var DefaultSettings = Settings{Theme: "auto", Design: "plain", Home: "editions", Help: "show",
	Handles: "show", DateOrder: "mdy", Clock: "24", NewSaved: "top", PickFolder: "off", Pinned: []string{"save"}, Timezone: "UTC"}

// GetSettings returns the account's saved settings, with defaults for the rest.
func (s *Store) GetSettings(ctx context.Context) (Settings, error) {
	out := DefaultSettings
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings WHERE user_id = ?`, s.user)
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
		case "skip_empty":
			out.SkipEmpty = value == "1"
		case "theme":
			if value != "" {
				out.Theme = value
			}
		case "design":
			if value != "" {
				out.Design = value
			}
		case "custom_css":
			out.CustomCSS = value
		case "home":
			if value != "" {
				out.Home = value
			}
		case "help":
			if value != "" {
				out.Help = value
			}
		case "handles":
			if value != "" {
				out.Handles = value
			}
		case "date_order":
			if value != "" {
				out.DateOrder = value
			}
		case "clock":
			if value != "" {
				out.Clock = value
			}
		case "new_saved":
			if value != "" {
				out.NewSaved = value
			}
		case "pick_folder":
			if value != "" {
				out.PickFolder = value
			}
		case "pinned":
			out.Pinned = nil
			if value != "" {
				out.Pinned = strings.Split(value, ",")
			}
		case "email_to":
			out.EmailTo = value
		case "timezone":
			if value != "" {
				out.Timezone = value
			}
		}
	}
	return out, rows.Err()
}

// SaveSettings stores every setting. To change one, get them all, change it
// and save them all.
func (s *Store) SaveSettings(ctx context.Context, set Settings) error {
	if err := s.own(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for key, value := range map[string]string{
		"skip_empty":  map[bool]string{true: "1", false: "0"}[set.SkipEmpty],
		"theme":       set.Theme,
		"design":      set.Design,
		"custom_css":  set.CustomCSS,
		"home":        set.Home,
		"help":        set.Help,
		"handles":     set.Handles,
		"date_order":  set.DateOrder,
		"clock":       set.Clock,
		"new_saved":   set.NewSaved,
		"pick_folder": set.PickFolder,
		"pinned":      strings.Join(set.Pinned, ","),
		"email_to":    set.EmailTo,
		"timezone":    set.Timezone,
	} {
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (user_id, key, value) VALUES (?, ?, ?)
			ON CONFLICT (user_id, key) DO UPDATE SET value = excluded.value`, s.user, key, value); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ---- imported themes ----

// A Theme is an imported color scheme, kept as the scheme's own colors
// (Base16's base00 to base0F) so it can be exported again unchanged.
type Theme struct {
	Slug    string
	Name    string
	Author  string
	Variant string // "light" or "dark"
	Palette map[string]string
}

// ListThemes returns the account's imported themes, by name.
func (s *Store) ListThemes(ctx context.Context) ([]Theme, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT slug, name, author, variant, palette FROM themes WHERE user_id = ?
		ORDER BY name COLLATE NOCASE`, s.user)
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
	if err := s.own(); err != nil {
		return err
	}
	palette, err := json.Marshal(t.Palette)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO themes (user_id, slug, name, author, variant, palette) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (user_id, slug) DO UPDATE SET name = excluded.name, author = excluded.author,
			variant = excluded.variant, palette = excluded.palette`,
		s.user, t.Slug, t.Name, t.Author, t.Variant, string(palette))
	return err
}

// DeleteTheme removes an imported theme. If it was the chosen one, the UI
// goes back to following the system.
func (s *Store) DeleteTheme(ctx context.Context, slug string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM themes WHERE slug = ? AND user_id = ?`, slug, s.user)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("theme %q: %w", slug, ErrNotFound)
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM settings WHERE key = 'theme' AND value = ? AND user_id = ?`, slug, s.user)
	return err
}

// ---- imported designs ----

// A Design is an imported design theme: a stylesheet, kept as it was
// imported.
type Design struct {
	Slug   string
	Name   string
	Author string
	CSS    string
}

// ListDesigns returns the account's imported designs, by name.
func (s *Store) ListDesigns(ctx context.Context) ([]Design, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT slug, name, author, css FROM designs WHERE user_id = ?
		ORDER BY name COLLATE NOCASE`, s.user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Design
	for rows.Next() {
		var d Design
		if err := rows.Scan(&d.Slug, &d.Name, &d.Author, &d.CSS); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// GetDesign returns the imported design with slug.
func (s *Store) GetDesign(ctx context.Context, slug string) (Design, error) {
	d := Design{Slug: slug}
	err := s.db.QueryRowContext(ctx, `SELECT name, author, css FROM designs WHERE slug = ? AND user_id = ?`,
		slug, s.user).Scan(&d.Name, &d.Author, &d.CSS)
	if errors.Is(err, sql.ErrNoRows) {
		return d, fmt.Errorf("design %q: %w", slug, ErrNotFound)
	}
	return d, err
}

// SaveDesign adds an imported design, or replaces the one with the same slug.
func (s *Store) SaveDesign(ctx context.Context, d Design) error {
	if err := s.own(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO designs (user_id, slug, name, author, css) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (user_id, slug) DO UPDATE SET name = excluded.name, author = excluded.author, css = excluded.css`,
		s.user, d.Slug, d.Name, d.Author, d.CSS)
	return err
}

// DeleteDesign removes an imported design. If it was the chosen one, the UI
// goes back to the plain design.
func (s *Store) DeleteDesign(ctx context.Context, slug string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM designs WHERE slug = ? AND user_id = ?`, slug, s.user)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("design %q: %w", slug, ErrNotFound)
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM settings WHERE key = 'design' AND value = ? AND user_id = ?`, slug, s.user)
	return err
}
