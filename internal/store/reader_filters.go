package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// What a filter does with the stories it matches.
const (
	Hide   = "hide"   // leave them out
	Only   = "only"   // leave out everything else
	Prefer = "prefer" // keep them first when a cap leaves stories out
)

// What a filter looks at, and how.
const (
	FieldLink     = "link"
	FieldTitle    = "title"
	FieldAuthor   = "author"
	FieldSummary  = "summary"
	MatchContains = "contains"
	MatchPrefix   = "prefix" // starts with
	MatchRegex    = "regex"  // a Go (RE2) regular expression
)

var (
	fields  = []string{FieldLink, FieldTitle, FieldAuthor, FieldSummary}
	matches = []string{MatchContains, MatchPrefix, MatchRegex}
)

// A Filter decides which stories make it into editions. Every filter is
// available to every feed and source: Enabled is whether it's on by default,
// and any feed or source can choose otherwise for itself (see Active). Every
// filter set to "Hide" or "Only" that's on narrows what's shown: a story
// appears only if no hide filter matches it and every filter set to "Only"
// does. A prefer filter hides
// nothing: when a source or section has more stories than its cap, the
// stories it matches are kept first.
type Filter struct {
	ID      int64
	Name    string
	Action  string // Hide, Only or Prefer
	Field   string // FieldLink, FieldTitle, FieldAuthor or FieldSummary
	Match   string // MatchContains, MatchPrefix or MatchRegex
	Pattern string
	Enabled bool // on by default, everywhere
}

// Check reports what's wrong with a filter, if anything.
func (f Filter) Check() error {
	switch {
	case strings.TrimSpace(f.Name) == "":
		return errors.New("a filter needs a name")
	case f.Action != Hide && f.Action != Only && f.Action != Prefer:
		return fmt.Errorf("unknown action %q", f.Action)
	case !slices.Contains(fields, f.Field):
		return fmt.Errorf("unknown field %q", f.Field)
	case !slices.Contains(matches, f.Match):
		return fmt.Errorf("unknown match %q", f.Match)
	case f.Pattern == "":
		return errors.New("a filter needs some text to look for")
	case f.Match == MatchRegex:
		if _, err := compile(f.Pattern); err != nil {
			return fmt.Errorf("%q isn't a regular expression Paperwait understands (%s)", f.Pattern,
				strings.TrimPrefix(err.Error(), "error parsing regexp: "))
		}
	}
	return nil
}

// regexps caches compiled patterns, as each is used on many stories.
var regexps sync.Map // pattern -> *regexp.Regexp

// compile compiles a filter's regular expression, ignoring case.
func compile(pattern string) (*regexp.Regexp, error) {
	if re, ok := regexps.Load(pattern); ok {
		return re.(*regexp.Regexp), nil
	}
	re, err := regexp.Compile("(?i)" + pattern)
	if err != nil {
		return nil, err
	}
	regexps.Store(pattern, re)
	return re, nil
}

// Matches reports whether the story's field fits the pattern, ignoring case.
// A summary is the start of the story's text, without its formatting.
func (f Filter) Matches(it Item) bool {
	text := map[string]string{FieldLink: it.Link, FieldTitle: it.Title, FieldAuthor: it.Author, FieldSummary: it.Summary}[f.Field]
	switch f.Match {
	case MatchRegex:
		re, err := compile(f.Pattern)
		return err == nil && re.MatchString(text)
	case MatchPrefix:
		return strings.HasPrefix(strings.ToLower(text), strings.ToLower(f.Pattern))
	}
	return strings.Contains(strings.ToLower(text), strings.ToLower(f.Pattern))
}

// Keeps reports whether a story passes the filter. Every story passes a
// prefer filter.
func (f Filter) Keeps(it Item) bool {
	if f.Action == Prefer {
		return true
	}
	return f.Matches(it) == (f.Action == Only)
}

// Prefers reports whether the filter puts a story first.
func (f Filter) Prefers(it Item) bool { return f.Action == Prefer && f.Matches(it) }

// Describe says what the filter does, such as `Hide links containing
// "youtube.com/shorts/"`.
func (f Filter) Describe() string {
	verb, how := "Hide", "containing"
	switch f.Action {
	case Only:
		verb = "Only show"
	case Prefer:
		verb = "Prefer"
	}
	switch f.Match {
	case MatchPrefix:
		how = "starting with"
	case MatchRegex:
		how = "matching"
	}
	field := map[string]string{FieldLink: "links", FieldTitle: "titles", FieldAuthor: "authors", FieldSummary: "summaries"}[f.Field]
	// Quoted as typed: Go's %q would double a regex's backslashes.
	return fmt.Sprintf(`%s %s %s "%s"`, verb, field, how, f.Pattern)
}

// Choices are a feed's or source's own on/off choices, by filter ID. A filter
// without one goes along with the level above.
type Choices map[int64]bool

// Active returns the filters that are on for a source, given its feed's and
// its own choices: the source's choice wins, else the feed's, else the
// filter's default.
func Active(filters []Filter, feed, source Choices) []Filter {
	var out []Filter
	for _, f := range filters {
		on := f.Enabled
		if c, ok := feed[f.ID]; ok {
			on = c
		}
		if c, ok := source[f.ID]; ok {
			on = c
		}
		if on {
			out = append(out, f)
		}
	}
	return out
}

// ListFilters returns the account's filters, by name.
func (s *Store) ListFilters(ctx context.Context) ([]Filter, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, action, field, match, pattern, enabled
		FROM filters WHERE user_id = ? ORDER BY name COLLATE NOCASE`, s.user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Filter
	for rows.Next() {
		var f Filter
		if err := rows.Scan(&f.ID, &f.Name, &f.Action, &f.Field, &f.Match, &f.Pattern, &f.Enabled); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// SaveFilter adds a filter (ID zero) or changes one, returning it as saved.
// Another filter with the same name fails with ErrExists.
func (s *Store) SaveFilter(ctx context.Context, f Filter) (Filter, error) {
	f.Name = strings.TrimSpace(f.Name)
	if err := f.Check(); err != nil {
		return f, err
	}
	if err := s.own(); err != nil {
		return f, err
	}
	var err error
	if f.ID == 0 {
		var res sql.Result
		res, err = s.db.ExecContext(ctx, `INSERT INTO filters (user_id, name, action, field, match, pattern, enabled, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			s.user, f.Name, f.Action, f.Field, f.Match, f.Pattern, f.Enabled, time.Now().Unix())
		if err == nil {
			f.ID, err = res.LastInsertId()
		}
	} else {
		var res sql.Result
		res, err = s.db.ExecContext(ctx, `UPDATE filters SET name = ?, action = ?, field = ?, match = ?, pattern = ?, enabled = ?
			WHERE id = ? AND user_id = ?`, f.Name, f.Action, f.Field, f.Match, f.Pattern, f.Enabled, f.ID, s.user)
		if err == nil {
			if n, _ := res.RowsAffected(); n == 0 {
				return f, fmt.Errorf("filter %d: %w", f.ID, ErrNotFound)
			}
		}
	}
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return f, fmt.Errorf("filter %q: %w", f.Name, ErrExists)
	}
	return f, err
}

// DeleteFilter removes a filter, along with every feed's and source's choice
// about it. Deleting a feed or source only deletes its choices.
func (s *Store) DeleteFilter(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM filters WHERE id = ? AND user_id = ?`, id, s.user)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("filter %d: %w", id, ErrNotFound)
	}
	return nil
}

// FeedChoices returns a feed's own filter choices.
func (s *Store) FeedChoices(ctx context.Context, feedID int64) (Choices, error) {
	out := Choices{}
	err := s.scanChoices(ctx, func(_, filter int64, on bool) { out[filter] = on },
		`SELECT 0, filter_id, enabled FROM filter_choices WHERE feed_id = ?`, feedID)
	return out, err
}

// SourceChoices returns the filter choices of each of a feed's sources that
// has any, by source ID.
func (s *Store) SourceChoices(ctx context.Context, feedID int64) (map[int64]Choices, error) {
	out := map[int64]Choices{}
	err := s.scanChoices(ctx, func(source, filter int64, on bool) {
		if out[source] == nil {
			out[source] = Choices{}
		}
		out[source][filter] = on
	}, `SELECT c.source_id, c.filter_id, c.enabled FROM filter_choices c
		JOIN sources s ON s.id = c.source_id WHERE s.feed_id = ?`, feedID)
	return out, err
}

func (s *Store) scanChoices(ctx context.Context, add func(owner, filter int64, on bool), query string, args ...any) error {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var owner, filter int64
		var on bool
		if err := rows.Scan(&owner, &filter, &on); err != nil {
			return err
		}
		add(owner, filter, on)
	}
	return rows.Err()
}

// A Use is a feed's or source's own choice about a filter.
type Use struct {
	FeedID     int64
	FeedName   string
	SourceID   int64  // zero for the feed's choice
	SourceName string // the source's DisplayName
	On         bool
}

// FilterUses returns every one of the account's feeds' and sources' own choice, by filter ID, a
// feed's before its sources' and in the order they're listed.
func (s *Store) FilterUses(ctx context.Context) (map[int64][]Use, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.filter_id, f.id, f.name, COALESCE(s.id, 0),
			COALESCE(s.title, ''), COALESCE(s.feed_title, ''), COALESCE(s.url, ''), c.enabled
		FROM filter_choices c
		LEFT JOIN sources s ON s.id = c.source_id
		JOIN feeds f ON f.id = COALESCE(c.feed_id, s.feed_id)
		WHERE f.user_id = ?
		ORDER BY f.name COLLATE NOCASE, c.source_id IS NOT NULL, s.position, s.id`, s.user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]Use{}
	for rows.Next() {
		var id int64
		var u Use
		var src Source
		if err := rows.Scan(&id, &u.FeedID, &u.FeedName, &u.SourceID, &src.Title, &src.FeedTitle, &src.URL, &u.On); err != nil {
			return nil, err
		}
		if u.SourceID != 0 {
			u.SourceName = src.DisplayName()
		}
		out[id] = append(out[id], u)
	}
	return out, rows.Err()
}

// SetFeedChoice sets one feed's choice about a filter, leaving its others.
func (s *Store) SetFeedChoice(ctx context.Context, feedID, filterID int64, on bool) error {
	return s.setChoice(ctx, "feed_id", feedID, filterID, on)
}

// SetSourceChoice sets one source's choice about a filter, leaving its others.
func (s *Store) SetSourceChoice(ctx context.Context, sourceID, filterID int64, on bool) error {
	return s.setChoice(ctx, "source_id", sourceID, filterID, on)
}

// setChoice sets one choice of one feed or source; column is "feed_id" or
// "source_id", never anything from a request.
func (s *Store) setChoice(ctx context.Context, column string, owner, filter int64, on bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.checkChoices(ctx, tx, column, owner, Choices{filter: on}); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM filter_choices WHERE filter_id = ? AND `+column+` = ?`, filter, owner); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO filter_choices (filter_id, `+column+`, enabled) VALUES (?, ?, ?)`,
		filter, owner, on); err != nil {
		if strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
			return fmt.Errorf("filter %d or its %s: %w", filter, strings.TrimSuffix(column, "_id"), ErrNotFound)
		}
		return err
	}
	return tx.Commit()
}

// SetFeedChoices replaces a feed's own filter choices.
func (s *Store) SetFeedChoices(ctx context.Context, feedID int64, c Choices) error {
	return s.setChoices(ctx, "feed_id", feedID, c)
}

// SetSourceChoices replaces a source's own filter choices.
func (s *Store) SetSourceChoices(ctx context.Context, sourceID int64, c Choices) error {
	return s.setChoices(ctx, "source_id", sourceID, c)
}

// setChoices replaces the choices of one feed or source; column is
// "feed_id" or "source_id", never anything from a request.
func (s *Store) setChoices(ctx context.Context, column string, owner int64, c Choices) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.checkChoices(ctx, tx, column, owner, c); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM filter_choices WHERE `+column+` = ?`, owner); err != nil {
		return err
	}
	for filter, on := range c {
		if _, err := tx.ExecContext(ctx, `INSERT INTO filter_choices (filter_id, `+column+`, enabled) VALUES (?, ?, ?)`,
			filter, owner, on); err != nil {
			if strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
				return fmt.Errorf("filter %d: %w", filter, ErrNotFound)
			}
			return err
		}
	}
	return tx.Commit()
}

// checkChoices returns ErrNotFound unless the feed or source (column is
// "feed_id" or "source_id") and every filter in c are the account's.
func (s *Store) checkChoices(ctx context.Context, q querier, column string, owner int64, c Choices) error {
	feed := `SELECT f.id FROM feeds f WHERE f.id = ? AND f.user_id = ?`
	if column == "source_id" {
		feed = `SELECT f.id FROM sources s JOIN feeds f ON f.id = s.feed_id WHERE s.id = ? AND f.user_id = ?`
	}
	var id int64
	err := q.QueryRowContext(ctx, feed, owner, s.user).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%s %d: %w", strings.TrimSuffix(column, "_id"), owner, ErrNotFound)
	} else if err != nil {
		return err
	}
	for filter := range c {
		err := q.QueryRowContext(ctx, `SELECT id FROM filters WHERE id = ? AND user_id = ?`, filter, s.user).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("filter %d: %w", filter, ErrNotFound)
		} else if err != nil {
			return err
		}
	}
	return nil
}
