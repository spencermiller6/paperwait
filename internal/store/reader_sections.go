package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// A Section groups some of a feed's sources under a heading, like a folder
// outline in OPML. Sections don't nest: they're ordered by Position at the
// top of the feed, and a path of nested folders, from OPML or an old backup,
// becomes one section named for it (see SectionName).
type Section struct {
	ID       int64
	FeedID   int64
	Name     string
	Position int
}

// SectionName is the one name a path of nested sections or folders gets,
// such as "Tech – Go" for ["Tech", "Go"], leaving out empty names.
func SectionName(path []string) string {
	var names []string
	for _, name := range path {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	return strings.Join(names, SectionJoin)
}

// SectionJoin goes between the names of a path in a section's name.
const SectionJoin = " – "

// querier is what *sql.DB and *sql.Tx have in common.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// ListSections returns a feed's sections, in order.
func (s *Store) ListSections(ctx context.Context, feedID int64) ([]Section, error) {
	return s.querySections(ctx, `WHERE feed_id = ?`, feedID)
}

func (s *Store) querySections(ctx context.Context, where string, args ...any) ([]Section, error) {
	return listSections(ctx, s.db, where, args...)
}

func listSections(ctx context.Context, q querier, where string, args ...any) ([]Section, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, feed_id, name, position FROM sections `+where+` ORDER BY position, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Section
	for rows.Next() {
		var sec Section
		if err := rows.Scan(&sec.ID, &sec.FeedID, &sec.Name, &sec.Position); err != nil {
			return nil, err
		}
		out = append(out, sec)
	}
	return out, rows.Err()
}

// GetSection returns one of a feed's sections.
func (s *Store) GetSection(ctx context.Context, feedID, id int64) (Section, error) {
	return getSection(ctx, s.db, feedID, id)
}

func getSection(ctx context.Context, q querier, feedID, id int64) (Section, error) {
	secs, err := listSections(ctx, q, `WHERE feed_id = ? AND id = ?`, feedID, id)
	if err != nil {
		return Section{}, err
	}
	if len(secs) == 0 {
		return Section{}, fmt.Errorf("section %d: %w", id, ErrNotFound)
	}
	return secs[0], nil
}

// checkSection returns ErrNotFound unless id is zero (the top of the feed)
// or one of the feed's sections.
func checkSection(ctx context.Context, q querier, feedID, id int64) error {
	if id == 0 {
		return nil
	}
	_, err := getSection(ctx, q, feedID, id)
	return err
}

// DefaultSection is the section a new feed starts with, and that sources
// go in when they're given none and the feed has no section to put them in.
const DefaultSection = "General"

// ErrLastSection is deleting a feed's last section while sources are in it,
// which would leave them nowhere.
var ErrLastSection = errors.New("the feed's last section still has sources")

// sourceSection returns where a source given section id goes: that
// section, which must be in the feed, or for zero, the feed's first
// section, made as DefaultSection if it has none. Every source is in a
// section.
func sourceSection(ctx context.Context, q querier, feedID, id int64) (int64, error) {
	if id != 0 {
		return id, checkSection(ctx, q, feedID, id)
	}
	err := q.QueryRowContext(ctx, `SELECT id FROM sections WHERE feed_id = ?
		ORDER BY position, id LIMIT 1`, feedID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ensureSection(ctx, q, feedID, []string{DefaultSection})
	}
	return id, err
}

// nextPosition is the position after the feed's last section.
func nextPosition(ctx context.Context, q querier, feedID int64) (int, error) {
	var pos int
	err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), 0) + 1 FROM sections WHERE feed_id = ?`, feedID).Scan(&pos)
	return pos, err
}

// CreateSection adds a section at the end of the feed. One with the same name
// fails with ErrExists.
func (s *Store) CreateSection(ctx context.Context, feedID int64, name string) (Section, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Section{}, err
	}
	defer tx.Rollback()
	id, pos, err := insertSection(ctx, tx, feedID, name)
	if err != nil {
		return Section{}, sectionNameErr(err, name)
	}
	return Section{ID: id, FeedID: feedID, Name: name, Position: pos}, tx.Commit()
}

func insertSection(ctx context.Context, q querier, feedID int64, name string) (id int64, pos int, err error) {
	if pos, err = nextPosition(ctx, q, feedID); err != nil {
		return 0, 0, err
	}
	res, err := q.ExecContext(ctx, `INSERT INTO sections (feed_id, name, position, created_at) VALUES (?, ?, ?, ?)`,
		feedID, name, pos, time.Now().Unix())
	if err != nil {
		return 0, 0, err
	}
	id, err = res.LastInsertId()
	return id, pos, err
}

// RenameSection renames a section. One with the same name fails with ErrExists.
func (s *Store) RenameSection(ctx context.Context, feedID, id int64, name string) error {
	if _, err := s.GetSection(ctx, feedID, id); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE sections SET name = ? WHERE id = ?`, name, id); err != nil {
		return sectionNameErr(err, name)
	}
	return nil
}

// MoveSection swaps a section with the one before it (up) or after it.
// At either end it does nothing.
func (s *Store) MoveSection(ctx context.Context, feedID, id int64, up bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := getSection(ctx, tx, feedID, id); err != nil {
		return err
	}
	all, err := listSections(ctx, tx, `WHERE feed_id = ?`, feedID)
	if err != nil {
		return err
	}
	i := 0
	for all[i].ID != id {
		i++
	}
	j := i + 1
	if up {
		j = i - 1
	}
	if j < 0 || j >= len(all) {
		return nil
	}
	all[i], all[j] = all[j], all[i]
	// Renumber them all, which also tidies up gaps left by deletions.
	for n, sec := range all {
		if _, err := tx.ExecContext(ctx, `UPDATE sections SET position = ? WHERE id = ?`, n+1, sec.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteSection deletes a section. Its sources stay in the feed, moved to its
// first other section; with none, it fails with ErrLastSection if the
// section has any sources.
func (s *Store) DeleteSection(ctx context.Context, feedID, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	sec, err := getSection(ctx, tx, feedID, id)
	if err != nil {
		return err
	}
	var to int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM sections WHERE feed_id = ? AND id != ?
		ORDER BY position, id LIMIT 1`, feedID, id).Scan(&to)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if to == 0 {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sources WHERE section_id = ?`, id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("section %q: %w", sec.Name, ErrLastSection)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sources SET section_id = NULLIF(?, 0) WHERE section_id = ?`, to, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sections WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// EnsureSection returns the section named for path (see SectionName),
// creating it at the end of the feed if it's missing. An empty path is none,
// zero.
func (s *Store) EnsureSection(ctx context.Context, feedID int64, path []string) (int64, error) {
	return ensureSection(ctx, s.db, feedID, path)
}

func ensureSection(ctx context.Context, q querier, feedID int64, path []string) (int64, error) {
	name := SectionName(path)
	if name == "" {
		return 0, nil
	}
	var id int64
	err := q.QueryRowContext(ctx, `SELECT id FROM sections WHERE feed_id = ? AND name = ? COLLATE NOCASE`,
		feedID, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		id, _, err = insertSection(ctx, q, feedID, name)
	}
	return id, err
}

// sectionNameErr turns SQLite's unique-constraint failure into ErrExists.
func sectionNameErr(err error, name string) error {
	if strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return fmt.Errorf("section %q: %w", name, ErrExists)
	}
	return err
}

// A Group is one of a feed's sections, with the sources in it.
type Group struct {
	Section Section
	Sources []Source
}

// Groups puts a feed's sources (as from ListSources) in its sections (as from
// ListSections), keeping the order of each list. Every source is in a
// section, so any whose section isn't listed are left out.
func Groups(sections []Section, sources []Source) []Group {
	out := make([]Group, len(sections))
	at := map[int64]int{}
	for i, sec := range sections {
		out[i].Section = sec
		at[sec.ID] = i
	}
	for _, src := range sources {
		if i, ok := at[src.SectionID]; ok {
			out[i].Sources = append(out[i].Sources, src)
		}
	}
	return out
}

// Arrange lays out a feed the way it's shown: its Groups, with sections and
// each one's sources sorted the way the feed keeps them.
func Arrange(f Feed, sections []Section, sources []Source) []Group {
	groups := Groups(sections, sources)
	byName := func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) }
	if f.SortSections != SortManual {
		slices.SortStableFunc(groups, func(a, b Group) int { return byName(a.Section.Name, b.Section.Name) })
	}
	if f.SortSources == SortName {
		for _, g := range groups {
			slices.SortStableFunc(g.Sources, func(a, b Source) int { return byName(a.DisplayName(), b.DisplayName()) })
		}
	}
	return groups
}
