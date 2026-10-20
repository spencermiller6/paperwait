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
	Hide = "hide" // leave them out
	Only = "only" // leave out everything else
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

// A Filter decides which stories make it into editions. It belongs to
// everything (FeedID and SourceID zero), to one feed or to one source, and
// Enabled turns it on there. Below where it belongs, a feed or source can
// choose otherwise for itself. Every filter that's on narrows what's shown:
// a story appears only if no Hide filter matches it and every Only filter does.
type Filter struct {
	ID       int64
	FeedID   int64 // set for a feed's own filter
	SourceID int64 // set for a source's own filter
	Name     string
	Action   string // Hide or Only
	Field    string // FieldLink, FieldTitle, FieldAuthor or FieldSummary
	Match    string // MatchContains, MatchPrefix or MatchRegex
	Pattern  string
	Enabled  bool
}

// Check reports what's wrong with a filter, if anything.
func (f Filter) Check() error {
	switch {
	case strings.TrimSpace(f.Name) == "":
		return errors.New("a filter needs a name")
	case f.Action != Hide && f.Action != Only:
		return fmt.Errorf("unknown action %q", f.Action)
	case !slices.Contains(fields, f.Field):
		return fmt.Errorf("unknown field %q", f.Field)
	case !slices.Contains(matches, f.Match):
		return fmt.Errorf("unknown match %q", f.Match)
	case f.Pattern == "":
		return errors.New("a filter needs some text to look for")
	case f.Match == MatchRegex:
		if _, err := compile(f.Pattern); err != nil {
			return fmt.Errorf("%q isn't a regular expression myfeed understands (%s)", f.Pattern,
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

// Keeps reports whether a story passes the filter.
func (f Filter) Keeps(it Item) bool { return f.Matches(it) == (f.Action == Only) }

// Describe says what the filter does, such as `Hides stories whose link
// contains "youtube.com/shorts/"`.
func (f Filter) Describe() string {
	verb, how := "Hides", "contains"
	if f.Action == Only {
		verb = "Only shows"
	}
	switch f.Match {
	case MatchPrefix:
		how = "starts with"
	case MatchRegex:
		how = "matches the pattern"
	}
	// Quoted as typed: Go's %q would double a regex's backslashes.
	return fmt.Sprintf(`%s stories whose %s %s "%s"`, verb, f.Field, how, f.Pattern)
}

// Choices are a feed's or source's own on/off choices, by filter ID. A filter
// without one goes along with the level above.
type Choices map[int64]bool

// Shared reports whether the filter belongs to everything rather than to one
// feed or source.
func (f Filter) Shared() bool { return f.FeedID == 0 && f.SourceID == 0 }

// Applies reports whether a filter reaches a source of a feed, whether or not
// it's on there.
func (f Filter) Applies(feedID, sourceID int64) bool {
	switch {
	case f.SourceID != 0:
		return f.SourceID == sourceID
	case f.FeedID != 0:
		return f.FeedID == feedID
	}
	return true
}

// Active returns the filters that are on for a source of a feed, given the
// feed's and the source's own choices: a shared filter follows the source's
// choice, else the feed's, else its own setting; a feed's filter follows the
// source's choice, else its own setting; a source's filter is simply on or off.
func Active(filters []Filter, feedID, sourceID int64, feed, source Choices) []Filter {
	var out []Filter
	for _, f := range filters {
		if !f.Applies(feedID, sourceID) {
			continue
		}
		on := f.Enabled
		if c, ok := feed[f.ID]; ok && f.Shared() {
			on = c
		}
		if c, ok := source[f.ID]; ok && f.SourceID == 0 {
			on = c
		}
		if on {
			out = append(out, f)
		}
	}
	return out
}

// ListFilters returns every filter, wherever it belongs, by name.
func (s *Store) ListFilters(ctx context.Context) ([]Filter, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, COALESCE(feed_id, 0), COALESCE(source_id, 0),
		name, action, field, match, pattern, enabled FROM filters ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Filter
	for rows.Next() {
		var f Filter
		if err := rows.Scan(&f.ID, &f.FeedID, &f.SourceID, &f.Name, &f.Action, &f.Field, &f.Match, &f.Pattern, &f.Enabled); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// SaveFilter adds a filter (ID zero) where FeedID and SourceID say it belongs,
// or changes one, which stays where it belongs, returning it as saved.
// Another filter with the same name in the same place fails with ErrExists.
func (s *Store) SaveFilter(ctx context.Context, f Filter) (Filter, error) {
	f.Name = strings.TrimSpace(f.Name)
	if err := f.Check(); err != nil {
		return f, err
	}
	if f.FeedID != 0 && f.SourceID != 0 {
		return f, errors.New("a filter belongs to a feed or a source, not both")
	}
	var err error
	if f.ID == 0 {
		var res sql.Result
		res, err = s.db.ExecContext(ctx, `INSERT INTO filters (feed_id, source_id, name, action, field, match, pattern, enabled, created_at)
			VALUES (NULLIF(?, 0), NULLIF(?, 0), ?, ?, ?, ?, ?, ?, ?)`,
			f.FeedID, f.SourceID, f.Name, f.Action, f.Field, f.Match, f.Pattern, f.Enabled, time.Now().Unix())
		if err == nil {
			f.ID, err = res.LastInsertId()
		}
	} else {
		var res sql.Result
		res, err = s.db.ExecContext(ctx, `UPDATE filters SET name = ?, action = ?, field = ?, match = ?, pattern = ?, enabled = ?
			WHERE id = ?`, f.Name, f.Action, f.Field, f.Match, f.Pattern, f.Enabled, f.ID)
		if err == nil {
			if n, _ := res.RowsAffected(); n == 0 {
				return f, fmt.Errorf("filter %d: %w", f.ID, ErrNotFound)
			}
		}
	}
	switch {
	case err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed"):
		return f, fmt.Errorf("filter %q: %w", f.Name, ErrExists)
	case err != nil && strings.Contains(err.Error(), "FOREIGN KEY constraint failed"):
		return f, fmt.Errorf("the filter's feed or source: %w", ErrNotFound)
	}
	return f, err
}

// DeleteFilter removes a filter, along with every feed's and source's choice
// about it. Deleting a feed or source deletes its own filters too.
func (s *Store) DeleteFilter(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM filters WHERE id = ?`, id)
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
