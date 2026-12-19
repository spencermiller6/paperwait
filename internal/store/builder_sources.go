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

// A Source is a single RSS/Atom URL belonging to a feed. Its fields mirror an
// OPML outline: Title is text/title, URL is xmlUrl, SiteURL is htmlUrl, and
// its section is the enclosing outline.
type Source struct {
	ID            int64
	FeedID        int64
	URL           string
	Title         string // chosen by the user; empty means use FeedTitle
	FeedTitle     string // the title the feed itself reports, updated on fetch
	FeedAuthor    string // the author the feed itself reports, updated on fetch
	SiteURL       string
	SectionID     int64     // every source is in a section
	SectionName   string    // its section's name
	MaxPerSource  int       // caps its stories in an edition; zero for no cap of its own
	LastFetchedAt time.Time // zero if never fetched
	LastError     string
}

// DisplayName is the chosen title, else the feed's own, else the URL.
func (s Source) DisplayName() string {
	switch {
	case s.Title != "":
		return s.Title
	case s.FeedTitle != "":
		return s.FeedTitle
	}
	return s.URL
}

// SourceFields are the user-editable parts of a source.
type SourceFields struct {
	URL          string
	Title        string
	SiteURL      string
	SectionID    int64 // must belong to the same feed; zero for the feed's first section
	MaxPerSource int   // zero for no cap of its own
}

// A SourceEdit is one row of a bulk edit: ID 0 adds a source, Remove deletes it,
// anything else updates it.
type SourceEdit struct {
	ID     int64
	Remove bool
	SourceFields
}

// AddSource adds a source to the feed; added is false if its URL was already
// present. Without a section, it goes in the feed's first.
func (s *Store) AddSource(ctx context.Context, feedID int64, f SourceFields) (added bool, err error) {
	if f.SectionID, err = sourceSection(ctx, s.db, feedID, f.SectionID); err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO sources (feed_id, url, title, site_url, section_id, max_per_source, position, created_at)
		VALUES (?, ?, ?, ?, NULLIF(?, 0), NULLIF(?, 0), `+nextSourcePosition+`, ?)`,
		feedID, f.URL, f.Title, f.SiteURL, f.SectionID, f.MaxPerSource, feedID, time.Now().Unix())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// EditSources applies a bulk edit to a feed's sources in one transaction:
// removals first, then updates, then additions. It returns the IDs of sources
// that were added or whose URL changed, which haven't been fetched yet. A URL
// used twice in the feed fails with ErrExists, and a section that isn't in the
// feed with ErrNotFound; either way nothing changes.
func (s *Store) EditSources(ctx context.Context, feedID int64, edits []SourceEdit) (unfetched []int64, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	for _, e := range edits {
		if e.Remove && e.ID != 0 {
			if _, err := tx.ExecContext(ctx, `DELETE FROM sources WHERE id = ? AND feed_id = ?`, e.ID, feedID); err != nil {
				return nil, err
			}
		}
	}
	edits = slices.Clone(edits)
	for i := range edits {
		e := &edits[i]
		if e.Remove {
			continue
		}
		if e.SectionID, err = sourceSection(ctx, tx, feedID, e.SectionID); err != nil {
			return nil, err
		}
		if e.ID == 0 {
			continue
		}
		var oldURL string
		err := tx.QueryRowContext(ctx, `SELECT url FROM sources WHERE id = ? AND feed_id = ?`, e.ID, feedID).Scan(&oldURL)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("source %d: %w", e.ID, ErrNotFound)
		} else if err != nil {
			return nil, err
		}
		query := `UPDATE sources SET url = ?, title = ?, site_url = ?, section_id = NULLIF(?, 0),
			max_per_source = NULLIF(?, 0) WHERE id = ?`
		if e.URL != oldURL {
			// A new URL is effectively a new feed, so forget what the old one reported.
			query = `UPDATE sources SET url = ?, title = ?, site_url = ?, section_id = NULLIF(?, 0),
				max_per_source = NULLIF(?, 0), feed_title = '', feed_author = '', last_fetched_at = NULL, last_error = ''
				WHERE id = ?`
			unfetched = append(unfetched, e.ID)
		}
		if _, err := tx.ExecContext(ctx, query, e.URL, e.Title, e.SiteURL, e.SectionID, e.MaxPerSource, e.ID); err != nil {
			return nil, uniqueErr(err, e.URL)
		}
	}
	for _, e := range edits {
		if e.Remove || e.ID != 0 {
			continue
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO sources (feed_id, url, title, site_url, section_id, max_per_source, position, created_at)
			VALUES (?, ?, ?, ?, NULLIF(?, 0), NULLIF(?, 0), `+nextSourcePosition+`, ?)`,
			feedID, e.URL, e.Title, e.SiteURL, e.SectionID, e.MaxPerSource, feedID, time.Now().Unix())
		if err != nil {
			return nil, uniqueErr(err, e.URL)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return nil, err
		}
		unfetched = append(unfetched, id)
	}
	return unfetched, tx.Commit()
}

// nextSourcePosition puts a new source after the feed's others. It takes the
// feed ID as its one parameter.
const nextSourcePosition = `(SELECT COALESCE(MAX(position), 0) + 1 FROM sources WHERE feed_id = ?)`

// checkSource returns ErrNotFound unless the source belongs to the feed.
func checkSource(ctx context.Context, q querier, feedID, sourceID int64) error {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT id FROM sources WHERE id = ? AND feed_id = ?`, sourceID, feedID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("source %d: %w", sourceID, ErrNotFound)
	}
	return err
}

// uniqueErr turns SQLite's unique-constraint failure into ErrExists.
func uniqueErr(err error, url string) error {
	if strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return fmt.Errorf("source %q: %w", url, ErrExists)
	}
	return err
}

// ChangeSourceURL changes a source's URL to where its feed has moved for good,
// keeping its stories and everything else. moved is false, and nothing
// changes, if its feed has a source at that URL already.
func (s *Store) ChangeSourceURL(ctx context.Context, id int64, url string) (moved bool, err error) {
	if _, err := s.db.ExecContext(ctx, `UPDATE sources SET url = ? WHERE id = ?`, url, id); err != nil {
		if err = uniqueErr(err, url); errors.Is(err, ErrExists) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (s *Store) RemoveSource(ctx context.Context, feedID int64, url string) error {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM sources WHERE feed_id = ? AND url = ?`, feedID, url)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("source %q: %w", url, ErrNotFound)
	}
	return nil
}

// ListSources returns the sources of one feed.
func (s *Store) ListSources(ctx context.Context, feedID int64) ([]Source, error) {
	return s.querySources(ctx, `WHERE feed_id = ?`, feedID)
}

// SourceIn is the feed's source with the id; ErrNotFound if it has none.
func (s *Store) SourceIn(ctx context.Context, feedID, id int64) (Source, error) {
	sources, err := s.ListSources(ctx, feedID)
	if err != nil {
		return Source{}, err
	}
	for _, src := range sources {
		if src.ID == id {
			return src, nil
		}
	}
	return Source{}, fmt.Errorf("source %d: %w", id, ErrNotFound)
}

// SourcesAt returns the sources, in any of the feeds this store may see,
// with the URL.
func (s *Store) SourcesAt(ctx context.Context, url string) ([]Source, error) {
	all, err := s.ListAllSources(ctx)
	return slices.DeleteFunc(all, func(src Source) bool { return src.URL != url }), err
}

// ListAllSources returns every source across the account's feeds, or from
// the whole store every account's.
func (s *Store) ListAllSources(ctx context.Context) ([]Source, error) {
	return s.querySources(ctx, `WHERE feed_id IN (SELECT id FROM feeds f WHERE `+owned+`)`, s.ownedArgs()...)
}

func (s *Store) querySources(ctx context.Context, where string, args ...any) ([]Source, error) {
	out, err := s.scanSources(ctx, where, args...)
	if err != nil {
		return nil, err
	}
	sections, err := s.querySections(ctx, where, args...)
	if err != nil {
		return nil, err
	}
	names := map[int64]string{}
	for _, sec := range sections {
		names[sec.ID] = sec.Name
	}
	for i := range out {
		out[i].SectionName = names[out[i].SectionID]
	}
	return out, nil
}

func (s *Store) scanSources(ctx context.Context, where string, args ...any) ([]Source, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, feed_id, url, title, feed_title, feed_author, site_url, COALESCE(section_id, 0), COALESCE(max_per_source, 0),
		        last_fetched_at, last_error
		 FROM sources `+where+` ORDER BY position, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Source
	for rows.Next() {
		var src Source
		var fetched sql.NullInt64
		if err := rows.Scan(&src.ID, &src.FeedID, &src.URL, &src.Title, &src.FeedTitle, &src.FeedAuthor, &src.SiteURL,
			&src.SectionID, &src.MaxPerSource, &fetched, &src.LastError); err != nil {
			return nil, err
		}
		if fetched.Valid {
			src.LastFetchedAt = time.Unix(fetched.Int64, 0)
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

// RecordFetch stores the outcome of fetching a source. A non-empty title or
// author replaces the one the feed reported (never the user's), and siteURL
// fills in the website if none is set.
func (s *Store) RecordFetch(ctx context.Context, sourceID int64, title, author, siteURL string, fetchErr error) error {
	msg := ""
	if fetchErr != nil {
		msg = fetchErr.Error()
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE sources SET last_fetched_at = ?, last_error = ?,
			feed_title = COALESCE(NULLIF(?, ''), feed_title),
			feed_author = COALESCE(NULLIF(?, ''), feed_author),
			site_url = COALESCE(NULLIF(site_url, ''), ?)
		WHERE id = ?`,
		time.Now().Unix(), msg, title, author, siteURL, sourceID)
	return err
}

// NameFromFeed gives a source with no name of its own the title its feed
// reports, as its name, so it doesn't change when the feed's title does.
func (s *Store) NameFromFeed(ctx context.Context, sourceID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sources SET title = feed_title WHERE id = ? AND title = ''`, sourceID)
	return err
}

// SuggestFeedTitle sets the title a source reports, if it hasn't reported
// one itself; it's how an imported title shows until the first fetch.
func (s *Store) SuggestFeedTitle(ctx context.Context, sourceID int64, title string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sources SET feed_title = ? WHERE id = ? AND feed_title = ''`, title, sourceID)
	return err
}
