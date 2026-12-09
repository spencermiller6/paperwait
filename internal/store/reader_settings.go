package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Settings are an account's, and apply to every one of its feeds.
type Settings struct {
	MaxPerSection int      // the newest stories each section shows per edition; zero for every story
	SkipEmpty     bool     // older and newer links skip editions with nothing in them
	Theme         string   // the web UI's theme: a built-in or imported one's slug, or "auto"
	CustomCSS     string   // added after the theme, to restyle anything
	Motion        string   // whether the web UI moves, such as its top bar sliding away: "auto", "on" or "off"
	Links         string   // where the web UI's links to its pages go: "bar" (the top bar) or "sidebar"
	Home          string   // the web UI's page the site's address opens: "editions", "saved", "feeds", "filters" or "settings"
	Help          string   // whether the web UI shows its help text, such as hints under fields: "show" or "hide"
	DateOrder     string   // the order dates are shown in: "mdy", "dmy" or "ymd"
	Clock         string   // how times are shown: "12" (3:04 PM) or "24" (15:04)
	NewSaved      string   // where a newly saved story goes in its folder: "top" or "bottom"
	PickFolder    string   // whether saving a story opens its folder menu: "on" or "off"
	Handles       string   // whether items that can be dragged show their handles: "show" or "hide"
	Pinned        []string // the item actions shown on their items instead of in ⋯ menus, such as "delete"
	EmailTo       string   // where feeds delivered by email are sent
}

// DefaultSettings are used for any setting that hasn't been saved.
var DefaultSettings = Settings{Theme: "auto", Motion: "auto", Links: "bar", Home: "editions", Help: "show",
	Handles: "show", DateOrder: "mdy", Clock: "24", NewSaved: "top", PickFolder: "off", Pinned: []string{"save"}}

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
		case "max_per_section":
			if n, err := strconv.Atoi(value); err == nil && n > 0 {
				out.MaxPerSection = n
			}
		case "skip_empty":
			out.SkipEmpty = value == "1"
		case "theme":
			if value != "" {
				out.Theme = value
			}
		case "custom_css":
			out.CustomCSS = value
		case "motion":
			if value != "" {
				out.Motion = value
			}
		case "links":
			if value != "" {
				out.Links = value
			}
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
		"max_per_section": strconv.Itoa(set.MaxPerSection),
		"skip_empty":      map[bool]string{true: "1", false: "0"}[set.SkipEmpty],
		"theme":           set.Theme,
		"custom_css":      set.CustomCSS,
		"motion":          set.Motion,
		"links":           set.Links,
		"home":            set.Home,
		"help":            set.Help,
		"handles":         set.Handles,
		"date_order":      set.DateOrder,
		"clock":           set.Clock,
		"new_saved":       set.NewSaved,
		"pick_folder":     set.PickFolder,
		"pinned":          strings.Join(set.Pinned, ","),
		"email_to":        set.EmailTo,
	} {
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (user_id, key, value) VALUES (?, ?, ?)
			ON CONFLICT (user_id, key) DO UPDATE SET value = excluded.value`, s.user, key, value); err != nil {
			return err
		}
	}
	return tx.Commit()
}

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
