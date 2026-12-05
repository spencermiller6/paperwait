package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// A SortOrder is how a feed keeps its sources, or its sections, ordered
// among their siblings.
type SortOrder string

const (
	SortManual SortOrder = ""     // as arranged on the feed page
	SortName   SortOrder = "name" // A–Z by name, ignoring case
)

// Valid reports whether o is one of the orders above.
func (o SortOrder) Valid() bool { return o == SortManual || o == SortName }

// SectionName is the source's section path for display, like "Tech / Go".
func (s Source) SectionName() string { return strings.Join(s.SectionPath, " / ") }

// SetFeedSort sets how the feed keeps its sources and its sections ordered.
func (s *Store) SetFeedSort(ctx context.Context, id int64, sources, sections SortOrder) error {
	_, err := s.db.ExecContext(ctx, `UPDATE feeds SET sort_sources = ?, sort_sections = ? WHERE id = ? AND user_id = ?`,
		sources, sections, id, s.user)
	return err
}

// MoveSource puts a source into a section (zero for the top of the feed),
// just before the source beforeID, or after the section's other sources if
// beforeID is zero. beforeID must already be in that section.
func (s *Store) MoveSource(ctx context.Context, feedID, sourceID, sectionID, beforeID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkSource(ctx, tx, feedID, sourceID); err != nil {
		return err
	}
	if sectionID, err = sourceSection(ctx, tx, feedID, sectionID); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(section_id, 0) FROM sources
		WHERE feed_id = ? ORDER BY position, id`, feedID)
	if err != nil {
		return err
	}
	type placed struct{ id, section int64 }
	var order []placed
	for rows.Next() {
		var p placed
		if err := rows.Scan(&p.id, &p.section); err != nil {
			rows.Close()
			return err
		}
		if p.id != sourceID {
			order = append(order, p)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	// Positions only matter within a section, so going after the section's
	// last source (or anywhere, if it has none) is the same as the end.
	at := len(order)
	for i, p := range order {
		if beforeID != 0 && p.id == beforeID {
			if p.section != sectionID {
				return fmt.Errorf("source %d isn't in section %d: %w", beforeID, sectionID, ErrNotFound)
			}
			at = i
			break
		}
	}
	if beforeID != 0 && at == len(order) {
		return fmt.Errorf("source %d: %w", beforeID, ErrNotFound)
	}
	order = slices.Insert(order, at, placed{sourceID, sectionID})

	if _, err := tx.ExecContext(ctx, `UPDATE sources SET section_id = NULLIF(?, 0) WHERE id = ?`, sectionID, sourceID); err != nil {
		return err
	}
	for i, p := range order {
		if _, err := tx.ExecContext(ctx, `UPDATE sources SET position = ? WHERE id = ?`, i+1, p.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MoveFeed puts the account's feed with the ID before the one with beforeID
// in the account's order of its feeds, or at the end if beforeID is 0.
func (s *Store) MoveFeed(ctx context.Context, id, beforeID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id FROM feeds WHERE user_id = ? ORDER BY position, id`, s.user)
	if err != nil {
		return err
	}
	var order []int64
	found := false
	for rows.Next() {
		var f int64
		if err := rows.Scan(&f); err != nil {
			rows.Close()
			return err
		}
		if f == id {
			found = true
		} else {
			order = append(order, f)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("feed %d: %w", id, ErrNotFound)
	}
	at := len(order)
	if beforeID != 0 {
		if at = slices.Index(order, beforeID); at < 0 {
			return fmt.Errorf("feed %d: %w", beforeID, ErrNotFound)
		}
	}
	order = slices.Insert(order, at, id)
	for i, f := range order {
		if _, err := tx.ExecContext(ctx, `UPDATE feeds SET position = ? WHERE id = ?`, i+1, f); err != nil {
			return err
		}
	}
	return tx.Commit()
}
