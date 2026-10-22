package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// ErrCycle is returned when a section would be moved inside itself.
var ErrCycle = errors.New("a section can't go inside itself")

// A Section groups some of a feed's sources under a heading, like a folder
// outline in OPML. Sections nest: ParentID is the enclosing section, or zero
// for one at the top of the feed. Siblings are ordered by Position.
type Section struct {
	ID       int64
	FeedID   int64
	ParentID int64
	Name     string
	Position int
}

// querier is what *sql.DB and *sql.Tx have in common.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// ListSections returns a feed's sections, siblings in order.
func (s *Store) ListSections(ctx context.Context, feedID int64) ([]Section, error) {
	return s.querySections(ctx, `WHERE feed_id = ?`, feedID)
}

func (s *Store) querySections(ctx context.Context, where string, args ...any) ([]Section, error) {
	return listSections(ctx, s.db, where, args...)
}

func listSections(ctx context.Context, q querier, where string, args ...any) ([]Section, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, feed_id, COALESCE(parent_id, 0), name, position FROM sections `+where+` ORDER BY position, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Section
	for rows.Next() {
		var sec Section
		if err := rows.Scan(&sec.ID, &sec.FeedID, &sec.ParentID, &sec.Name, &sec.Position); err != nil {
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

// nextPosition is the position after the last child of parentID.
func nextPosition(ctx context.Context, q querier, feedID, parentID int64) (int, error) {
	var pos int
	err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), 0) + 1 FROM sections
		WHERE feed_id = ? AND COALESCE(parent_id, 0) = ?`, feedID, parentID).Scan(&pos)
	return pos, err
}

// CreateSection adds a section at the end of parentID (zero for the top of
// the feed). A sibling with the same name fails with ErrExists.
func (s *Store) CreateSection(ctx context.Context, feedID, parentID int64, name string) (Section, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Section{}, err
	}
	defer tx.Rollback()
	if err := checkSection(ctx, tx, feedID, parentID); err != nil {
		return Section{}, err
	}
	pos, err := nextPosition(ctx, tx, feedID, parentID)
	if err != nil {
		return Section{}, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO sections (feed_id, parent_id, name, position, created_at)
		VALUES (?, NULLIF(?, 0), ?, ?, ?)`, feedID, parentID, name, pos, time.Now().Unix())
	if err != nil {
		return Section{}, sectionNameErr(err, name)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Section{}, err
	}
	return Section{ID: id, FeedID: feedID, ParentID: parentID, Name: name, Position: pos}, tx.Commit()
}

// UpdateSection renames a section and moves it under parentID. Moving it puts
// it last among its new siblings; moving it inside itself fails with ErrCycle.
func (s *Store) UpdateSection(ctx context.Context, feedID, id, parentID int64, name string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	sec, err := getSection(ctx, tx, feedID, id)
	if err != nil {
		return err
	}
	pos := sec.Position
	if parentID != sec.ParentID {
		all, err := listSections(ctx, tx, `WHERE feed_id = ?`, feedID)
		if err != nil {
			return err
		}
		if err := checkSection(ctx, tx, feedID, parentID); err != nil {
			return err
		}
		parents := map[int64]int64{}
		for _, other := range all {
			parents[other.ID] = other.ParentID
		}
		for p := parentID; p != 0; p = parents[p] {
			if p == id {
				return ErrCycle
			}
		}
		if pos, err = nextPosition(ctx, tx, feedID, parentID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sections SET name = ?, parent_id = NULLIF(?, 0), position = ? WHERE id = ?`,
		name, parentID, pos, id); err != nil {
		return sectionNameErr(err, name)
	}
	return tx.Commit()
}

// MoveSection swaps a section with the sibling before it (up) or after it.
// At either end it does nothing.
func (s *Store) MoveSection(ctx context.Context, feedID, id int64, up bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	sec, err := getSection(ctx, tx, feedID, id)
	if err != nil {
		return err
	}
	siblings, err := listSections(ctx, tx, `WHERE feed_id = ? AND COALESCE(parent_id, 0) = ?`, feedID, sec.ParentID)
	if err != nil {
		return err
	}
	i := 0
	for siblings[i].ID != id {
		i++
	}
	j := i + 1
	if up {
		j = i - 1
	}
	if j < 0 || j >= len(siblings) {
		return nil
	}
	siblings[i], siblings[j] = siblings[j], siblings[i]
	// Renumber them all, which also tidies up gaps left by deletions.
	for n, sib := range siblings {
		if _, err := tx.ExecContext(ctx, `UPDATE sections SET position = ? WHERE id = ?`, n+1, sib.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteSection deletes a section and the sections inside it. Their sources
// stay in the feed, moved up to the deleted section's parent.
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
	if _, err := tx.ExecContext(ctx, `
		WITH RECURSIVE doomed(id) AS (
			SELECT ? UNION ALL SELECT s.id FROM sections s JOIN doomed d ON s.parent_id = d.id)
		UPDATE sources SET section_id = NULLIF(?, 0) WHERE section_id IN (SELECT id FROM doomed)`,
		id, sec.ParentID); err != nil {
		return err
	}
	// Subsections go with it through ON DELETE CASCADE.
	if _, err := tx.ExecContext(ctx, `DELETE FROM sections WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// EnsureSection returns the section at path (names from the top of the feed
// down), creating any that are missing. An empty path is the top, zero.
func (s *Store) EnsureSection(ctx context.Context, feedID int64, path []string) (int64, error) {
	return ensureSection(ctx, s.db, feedID, path)
}

func ensureSection(ctx context.Context, q querier, feedID int64, path []string) (int64, error) {
	var parent int64
	for _, name := range path {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		var id int64
		err := q.QueryRowContext(ctx, `SELECT id FROM sections
			WHERE feed_id = ? AND COALESCE(parent_id, 0) = ? AND name = ? COLLATE NOCASE`,
			feedID, parent, name).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			pos, err := nextPosition(ctx, q, feedID, parent)
			if err != nil {
				return 0, err
			}
			res, err := q.ExecContext(ctx, `INSERT INTO sections (feed_id, parent_id, name, position, created_at)
				VALUES (?, NULLIF(?, 0), ?, ?, ?)`, feedID, parent, name, pos, time.Now().Unix())
			if err != nil {
				return 0, err
			}
			if id, err = res.LastInsertId(); err != nil {
				return 0, err
			}
		} else if err != nil {
			return 0, err
		}
		parent = id
	}
	return parent, nil
}

// sectionNameErr turns SQLite's unique-constraint failure into ErrExists.
func sectionNameErr(err error, name string) error {
	if strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return fmt.Errorf("section %q: %w", name, ErrExists)
	}
	return err
}

// SectionPaths maps each section's ID to its names from the top of the feed
// down, such as ["Tech", "Go"].
func SectionPaths(sections []Section) map[int64][]string {
	byID := map[int64]Section{}
	for _, sec := range sections {
		byID[sec.ID] = sec
	}
	paths := map[int64][]string{}
	var path func(id int64) []string
	path = func(id int64) []string {
		if p, ok := paths[id]; ok || id == 0 {
			return p
		}
		sec, ok := byID[id]
		if !ok {
			return nil
		}
		parent := path(sec.ParentID)
		p := append(parent[:len(parent):len(parent)], sec.Name)
		paths[id] = p
		return p
	}
	for _, sec := range sections {
		path(sec.ID)
	}
	return paths
}

// An Outline is a feed arranged as a tree: a section, the sources directly
// in it, and the sections inside it. The root's Section is zero and holds
// the sources at the top of the feed.
type Outline struct {
	Section  Section
	Sources  []Source
	Children []*Outline
}

// BuildOutline arranges a feed's sections (as from ListSections) and sources
// into a tree, keeping the order of each list.
func BuildOutline(sections []Section, sources []Source) *Outline {
	root := &Outline{}
	nodes := map[int64]*Outline{0: root}
	for _, sec := range sections {
		nodes[sec.ID] = &Outline{Section: sec}
	}
	for _, sec := range sections {
		parent, ok := nodes[sec.ParentID]
		if !ok {
			parent = root
		}
		parent.Children = append(parent.Children, nodes[sec.ID])
	}
	for _, src := range sources {
		node, ok := nodes[src.SectionID]
		if !ok {
			node = root
		}
		node.Sources = append(node.Sources, src)
	}
	return root
}

// OtherGroup is the heading for sources with no value, when a feed groups
// its sources by a field.
const OtherGroup = "Other"

// Arrange lays out a feed the way it's shown: under its sections, or, when
// it groups by a field, under one heading per value of that field, A–Z and
// ignoring case, with the sources that have none last under OtherGroup.
// Either way, sources are sorted the way the feed keeps them. fields are
// every field.
func Arrange(f Feed, sections []Section, sources []Source, fields []Field) *Outline {
	id, grouped := f.Layout.FieldID()
	i := slices.IndexFunc(fields, func(fl Field) bool { return fl.ID == id })
	if !grouped || i < 0 {
		root := BuildOutline(sections, sources)
		root.Sort(f, fields)
		return root
	}
	field := fields[i]
	// A heading is spelled the way the first source as arranged spells it,
	// so sorting doesn't change it.
	spelling := map[string]string{}
	for _, src := range sources {
		if v := src.Value(field); v != "" && spelling[strings.ToLower(v)] == "" {
			spelling[strings.ToLower(v)] = v
		}
	}
	all := &Outline{Sources: slices.Clone(sources)}
	all.Sort(Feed{SortSources: f.SortSources}, fields)

	root := &Outline{}
	groups := map[string]*Outline{}
	var other *Outline
	for _, src := range all.Sources {
		v := src.Value(field)
		if v == "" {
			if other == nil {
				other = &Outline{Section: Section{Name: OtherGroup}}
			}
			other.Sources = append(other.Sources, src)
			continue
		}
		key := strings.ToLower(v)
		g := groups[key]
		if g == nil {
			g = &Outline{Section: Section{Name: spelling[key]}}
			groups[key] = g
			root.Children = append(root.Children, g)
		}
		g.Sources = append(g.Sources, src)
	}
	slices.SortStableFunc(root.Children, func(a, b *Outline) int {
		return strings.Compare(strings.ToLower(a.Section.Name), strings.ToLower(b.Section.Name))
	})
	if other != nil {
		root.Children = append(root.Children, other)
	}
	return root
}

// Sort orders each section's sources, and its subsections, the way the feed
// keeps them; what it keeps as arranged stays in the order it was listed.
// fields are every field, for a feed whose sources are sorted by one.
func (o *Outline) Sort(f Feed, fields []Field) {
	byName := func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) }
	if f.SortSources == SortName {
		slices.SortStableFunc(o.Sources, func(a, b Source) int { return byName(a.DisplayName(), b.DisplayName()) })
	} else if id, ok := f.SortSources.FieldID(); ok {
		if i := slices.IndexFunc(fields, func(fl Field) bool { return fl.ID == id }); i >= 0 {
			field := fields[i]
			slices.SortStableFunc(o.Sources, func(a, b Source) int {
				x, y := a.Value(field), b.Value(field)
				switch {
				case x == "" && y != "":
					return 1 // no value goes last
				case x != "" && y == "":
					return -1
				}
				return cmp.Or(byName(x, y), byName(a.DisplayName(), b.DisplayName()))
			})
		}
	}
	if f.SortSections != SortManual {
		slices.SortStableFunc(o.Children, func(a, b *Outline) int { return byName(a.Section.Name, b.Section.Name) })
	}
	for _, c := range o.Children {
		c.Sort(f, fields)
	}
}

// Walk calls fn for each section below o, depth first, with depth 1 for o's
// own children.
func (o *Outline) Walk(fn func(node *Outline, depth int)) {
	var walk func(n *Outline, depth int)
	walk = func(n *Outline, depth int) {
		for _, c := range n.Children {
			fn(c, depth)
			walk(c, depth+1)
		}
	}
	walk(o, 1)
}

// SourceCount counts the sources in o and every section inside it.
func (o *Outline) SourceCount() int {
	n := len(o.Sources)
	for _, c := range o.Children {
		n += c.SourceCount()
	}
	return n
}
