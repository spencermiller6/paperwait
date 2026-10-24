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
	// SortByField makes the rest. Sections have no fields, so for them a
	// field's order is the same as SortName.
)

// Valid reports whether o is one of the orders above, or sorts by a field.
func (o SortOrder) Valid() bool {
	_, byField := o.FieldID()
	return o == SortManual || o == SortName || byField
}

// SectionName is the source's section path for display, like "Tech / Go".
func (s Source) SectionName() string { return strings.Join(s.SectionPath, " / ") }

// SetFeedMaxPerSource sets how many stories each of the feed's sources gets
// per edition; zero goes back to the global setting.
func (s *Store) SetFeedMaxPerSource(ctx context.Context, id int64, n int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE feeds SET max_per_source = NULLIF(?, 0) WHERE id = ?`, n, id)
	return err
}

// SetFeedSort sets how the feed keeps its sources and its sections ordered.
func (s *Store) SetFeedSort(ctx context.Context, id int64, sources, sections SortOrder) error {
	_, err := s.db.ExecContext(ctx, `UPDATE feeds SET sort_sources = ?, sort_sections = ? WHERE id = ?`,
		sources, sections, id)
	return err
}

// SetFeedLayout sets how the feed groups its sources.
func (s *Store) SetFeedLayout(ctx context.Context, id int64, layout Layout) error {
	_, err := s.db.ExecContext(ctx, `UPDATE feeds SET layout = ? WHERE id = ?`, layout, id)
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
	if err := checkSection(ctx, tx, feedID, sectionID); err != nil {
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
