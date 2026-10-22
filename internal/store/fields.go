package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// A Field is something every source can have a value for, such as its
// author. Fields are shared by all feeds, and every value is optional.
type Field struct {
	ID       int64
	Name     string
	Fills    Fill // what a source shows when it has no value of its own
	Position int
}

// A Fill is something a feed reports about itself that a field shows until
// the user gives a value of their own.
type Fill string

const (
	FillNone   Fill = ""
	FillAuthor Fill = "author" // the feed's own author
)

// Valid reports whether f is one of the fills above.
func (f Fill) Valid() bool { return f == FillNone || f == FillAuthor }

// BuiltInFields are the fields myfeed starts with. Deleting one can be
// undone with RestoreField.
var BuiltInFields = []Field{{Name: "Author", Fills: FillAuthor}}

// Value is a source's value for a field: its own, else what the feed
// reports for it; empty if neither says.
func (s Source) Value(f Field) string {
	if v := s.Values[f.ID]; v != "" {
		return v
	}
	if f.Fills == FillAuthor {
		return s.FeedAuthor
	}
	return ""
}

// SortByField orders sources by a field's value, then by name, with
// sources that have no value last.
func SortByField(id int64) SortOrder { return SortOrder("field:" + strconv.FormatInt(id, 10)) }

// FieldID is the field o sorts by, if it sorts by one.
func (o SortOrder) FieldID() (int64, bool) { return fieldRef(string(o)) }

// A Layout is how a feed groups its sources.
type Layout string

// LayoutSections groups sources under the feed's sections.
const LayoutSections Layout = ""

// GroupByField groups sources under one heading per value of a field,
// ignoring sections.
func GroupByField(id int64) Layout { return Layout("field:" + strconv.FormatInt(id, 10)) }

// FieldID is the field l groups by, if it groups by one.
func (l Layout) FieldID() (int64, bool) { return fieldRef(string(l)) }

// fieldRef reads "field:" and a field's ID.
func fieldRef(s string) (int64, bool) {
	raw, ok := strings.CutPrefix(s, "field:")
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	return id, err == nil && id > 0
}

// ListFields returns every field, in order.
func (s *Store) ListFields(ctx context.Context) ([]Field, error) {
	return listFields(ctx, s.db, ``)
}

func listFields(ctx context.Context, q querier, where string, args ...any) ([]Field, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, name, fills, position FROM fields `+where+` ORDER BY position, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Field
	for rows.Next() {
		var f Field
		if err := rows.Scan(&f.ID, &f.Name, &f.Fills, &f.Position); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// GetField returns one field.
func (s *Store) GetField(ctx context.Context, id int64) (Field, error) {
	fields, err := listFields(ctx, s.db, `WHERE id = ?`, id)
	if err != nil {
		return Field{}, err
	}
	if len(fields) == 0 {
		return Field{}, fmt.Errorf("field %d: %w", id, ErrNotFound)
	}
	return fields[0], nil
}

// CreateField adds a field after the others. A field with the same name,
// ignoring case, fails with ErrExists.
func (s *Store) CreateField(ctx context.Context, name string, fills Fill) (Field, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO fields (name, fills, position, created_at)
		VALUES (?, ?, (SELECT COALESCE(MAX(position), 0) + 1 FROM fields), ?)`, name, fills, time.Now().Unix())
	if err != nil {
		return Field{}, fieldNameErr(err, name)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Field{}, err
	}
	return s.GetField(ctx, id)
}

// EnsureField returns the field with a name, ignoring case, creating it if
// there isn't one.
func (s *Store) EnsureField(ctx context.Context, name string) (Field, error) {
	fields, err := listFields(ctx, s.db, `WHERE name = ? COLLATE NOCASE`, name)
	if err != nil || len(fields) > 0 {
		return firstField(fields), err
	}
	return s.CreateField(ctx, name, FillNone)
}

func firstField(fields []Field) Field {
	if len(fields) == 0 {
		return Field{}
	}
	return fields[0]
}

// RestoreField adds a built-in field back, under its own name, unless a
// field already fills the same thing. A field with that name that fills
// nothing takes the job instead.
func (s *Store) RestoreField(ctx context.Context, fills Fill) (Field, error) {
	var builtIn Field
	for _, f := range BuiltInFields {
		if f.Fills == fills {
			builtIn = f
		}
	}
	if builtIn.Name == "" {
		return Field{}, fmt.Errorf("built-in field %q: %w", fills, ErrNotFound)
	}
	if fields, err := listFields(ctx, s.db, `WHERE fills = ?`, fills); err != nil || len(fields) > 0 {
		return firstField(fields), err
	}
	f, err := s.EnsureField(ctx, builtIn.Name)
	if err != nil {
		return f, err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE fields SET fills = ? WHERE id = ?`, fills, f.ID); err != nil {
		return f, err
	}
	f.Fills = fills
	return f, nil
}

// RenameField renames a field; another with the name fails with ErrExists.
func (s *Store) RenameField(ctx context.Context, id int64, name string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE fields SET name = ? WHERE id = ?`, name, id)
	if err != nil {
		return fieldNameErr(err, name)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("field %d: %w", id, ErrNotFound)
	}
	return nil
}

// MoveField swaps a field with the one before it (up) or after it.
func (s *Store) MoveField(ctx context.Context, id int64, up bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	fields, err := listFields(ctx, tx, ``)
	if err != nil {
		return err
	}
	i := 0
	for i < len(fields) && fields[i].ID != id {
		i++
	}
	if i == len(fields) {
		return fmt.Errorf("field %d: %w", id, ErrNotFound)
	}
	j := i + 1
	if up {
		j = i - 1
	}
	if j < 0 || j >= len(fields) {
		return nil
	}
	fields[i], fields[j] = fields[j], fields[i]
	for n, f := range fields {
		if _, err := tx.ExecContext(ctx, `UPDATE fields SET position = ? WHERE id = ?`, n+1, f.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteField deletes a field and every source's value for it. Feeds sorted
// by it go back to the order they were arranged in, and feeds grouped by it
// go back to their sections.
func (s *Store) DeleteField(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE feeds SET sort_sources = '' WHERE sort_sources = ?`, SortByField(id)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE feeds SET layout = '' WHERE layout = ?`, GroupByField(id)); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM fields WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("field %d: %w", id, ErrNotFound)
	}
	return tx.Commit()
}

// FieldUses counts the sources with a value of their own for each field.
func (s *Store) FieldUses(ctx context.Context) (map[int64]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT field_id, COUNT(*) FROM field_values GROUP BY field_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

func fieldNameErr(err error, name string) error {
	if strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return fmt.Errorf("field %q: %w", name, ErrExists)
	}
	return err
}

// setValues replaces a source's values with the non-empty ones given,
// skipping fields that no longer exist.
func setValues(ctx context.Context, q querier, sourceID int64, values map[int64]string) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM field_values WHERE source_id = ?`, sourceID); err != nil {
		return err
	}
	for id, v := range values {
		if v = strings.TrimSpace(v); v == "" {
			continue
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO field_values (source_id, field_id, value)
			SELECT ?, id, ? FROM fields WHERE id = ?`, sourceID, v, id); err != nil {
			return err
		}
	}
	return nil
}

// loadValues fills in the values of sources found by a sources query's
// where clause.
func loadValues(ctx context.Context, q querier, sources []Source, where string, args ...any) error {
	rows, err := q.QueryContext(ctx, `SELECT source_id, field_id, value FROM field_values
		WHERE source_id IN (SELECT id FROM sources `+where+`)`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	index := map[int64]int{}
	for i, src := range sources {
		index[src.ID] = i
	}
	for rows.Next() {
		var sourceID, fieldID int64
		var v string
		if err := rows.Scan(&sourceID, &fieldID, &v); err != nil {
			return err
		}
		if i, ok := index[sourceID]; ok {
			if sources[i].Values == nil {
				sources[i].Values = map[int64]string{}
			}
			sources[i].Values[fieldID] = v
		}
	}
	return rows.Err()
}
