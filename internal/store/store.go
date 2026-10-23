// Package store persists feeds, sources, items, what feeds have published and
// the archive of editions in SQLite.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("already exists")
)

// A Feed is a curated "newspaper": a named set of sources with a schedule.
type Feed struct {
	ID       int64
	Name     string
	Schedule string // 5-field cron expression
	Timezone string // IANA zone the schedule is evaluated in
	// MaxPerSource caps the stories each source gets in an edition, unless
	// the source sets its own; zero means use the global setting.
	MaxPerSource int
	// SortSources and SortSections keep the feed's sources, and its
	// sections, in an order of their own instead of the one they were
	// arranged in.
	SortSources  SortOrder
	SortSections SortOrder
	// Layout is how the feed groups its sources: under its sections, or
	// under one heading per value of a field.
	Layout      Layout
	CreatedAt   time.Time
	SourceCount int
}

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

// A Source is a single RSS/Atom URL belonging to a feed. Its fields mirror an
// OPML outline: Title is text/title, URL is xmlUrl, SiteURL is htmlUrl, and
// its section is the enclosing outline.
type Source struct {
	ID            int64
	FeedID        int64
	URL           string
	Title         string           // chosen by the user; empty means use FeedTitle
	FeedTitle     string           // the title the feed itself reports, updated on fetch
	Values        map[int64]string // the user's own value for each field, by its ID
	FeedAuthor    string           // the author the feed itself reports, updated on fetch
	SiteURL       string
	SectionID     int64     // zero for a source at the top of the feed
	SectionPath   []string  // names from the top-level section down to its own
	MaxPerSource  int       // stories per edition; zero means use the feed's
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

// SectionName is the source's section path for display, like "Tech / Go".
func (s Source) SectionName() string { return strings.Join(s.SectionPath, " / ") }

// SourceFields are the user-editable parts of a source.
type SourceFields struct {
	URL          string
	Title        string
	Values       map[int64]string // by field ID; empty ones are left out
	SiteURL      string
	SectionID    int64 // zero for the top of the feed; must belong to the same feed
	MaxPerSource int   // zero to use the feed's
}

// A SourceEdit is one row of a bulk edit: ID 0 adds a source, Remove deletes it,
// anything else updates it.
type SourceEdit struct {
	ID     int64
	Remove bool
	SourceFields
}

// NewItem is an item parsed from a source, ready to be stored.
type NewItem struct {
	GUID        string
	Title       string
	Link        string
	Summary     string
	Author      string
	PublishedAt time.Time
}

// Item is a stored item along with the source it came from.
type Item struct {
	ID          int64
	SourceID    int64
	SourceName  string
	Title       string
	Link        string
	Summary     string
	Author      string
	PublishedAt time.Time
}

type Store struct {
	db *sql.DB
}

// Open opens (creating if needed) the database at path and applies migrations.
func Open(ctx context.Context, path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	dsn := "file:" + path + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection keeps SQLite writes serialised; never hold rows open
	// while issuing another query.
	db.SetMaxOpenConns(1)
	if err := migrate(ctx, db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// A migration is SQL to run, optionally followed by Go code for changes SQL
// can't express easily. One that rebuilds a table others refer to sets
// rebuild, which turns foreign keys off while it runs (so dropping the old
// table doesn't cascade) and checks them before committing.
type migration struct {
	sql     string
	code    func(context.Context, *sql.Tx) error
	rebuild bool
}

var migrations = []migration{{sql: `
CREATE TABLE feeds (
	id         INTEGER PRIMARY KEY,
	name       TEXT NOT NULL UNIQUE,
	schedule   TEXT NOT NULL DEFAULT '',
	timezone   TEXT NOT NULL DEFAULT 'UTC',
	created_at INTEGER NOT NULL
);
CREATE TABLE sources (
	id              INTEGER PRIMARY KEY,
	feed_id         INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
	url             TEXT NOT NULL,
	title           TEXT NOT NULL DEFAULT '',
	last_fetched_at INTEGER,
	last_error      TEXT NOT NULL DEFAULT '',
	created_at      INTEGER NOT NULL,
	UNIQUE (feed_id, url)
);
CREATE TABLE deliveries (
	id          INTEGER PRIMARY KEY,
	feed_id     INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
	destination TEXT NOT NULL,
	item_count  INTEGER NOT NULL,
	sent_at     INTEGER NOT NULL
);
CREATE TABLE items (
	id           INTEGER PRIMARY KEY,
	source_id    INTEGER NOT NULL REFERENCES sources(id) ON DELETE CASCADE,
	guid         TEXT NOT NULL,
	title        TEXT NOT NULL,
	link         TEXT NOT NULL DEFAULT '',
	summary      TEXT NOT NULL DEFAULT '',
	author       TEXT NOT NULL DEFAULT '',
	published_at INTEGER NOT NULL,
	fetched_at   INTEGER NOT NULL,
	delivery_id  INTEGER REFERENCES deliveries(id) ON DELETE SET NULL,
	UNIQUE (source_id, guid)
);
CREATE INDEX items_pending ON items (source_id, published_at) WHERE delivery_id IS NULL;
`}, {sql: `
ALTER TABLE sources ADD COLUMN feed_title TEXT NOT NULL DEFAULT '';
ALTER TABLE sources ADD COLUMN site_url   TEXT NOT NULL DEFAULT '';
ALTER TABLE sources ADD COLUMN folder     TEXT NOT NULL DEFAULT '';
-- Until now title held whatever the feed last reported, so it moves to feed_title.
UPDATE sources SET feed_title = title, title = '';
`}, {sql: `
CREATE TABLE sections (
	id         INTEGER PRIMARY KEY,
	feed_id    INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
	parent_id  INTEGER REFERENCES sections(id) ON DELETE CASCADE, -- NULL at the top of the feed
	name       TEXT NOT NULL,
	position   INTEGER NOT NULL,
	created_at INTEGER NOT NULL
);
-- Sibling sections have distinct names, ignoring case.
CREATE UNIQUE INDEX sections_name ON sections (feed_id, COALESCE(parent_id, 0), name COLLATE NOCASE);
ALTER TABLE sources ADD COLUMN section_id INTEGER REFERENCES sections(id) ON DELETE SET NULL;
`, code: foldersToSections}, {sql: `
-- Sources are ordered by position within their section, starting in the
-- order they were added.
ALTER TABLE sources ADD COLUMN position INTEGER NOT NULL DEFAULT 0;
UPDATE sources SET position = id;
`}, {sql: `
-- App-wide settings, one row per setting; a missing row means the default.
CREATE TABLE settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
-- NULL means inherit: a source from its feed, a feed from the settings.
ALTER TABLE feeds   ADD COLUMN max_per_source INTEGER;
ALTER TABLE sources ADD COLUMN max_per_source INTEGER;
`}, {sql: `
-- Imported colour schemes for the web UI; palette is a JSON object of the
-- scheme's colours (base00 to base0F).
CREATE TABLE themes (
	slug    TEXT PRIMARY KEY,
	name    TEXT NOT NULL,
	author  TEXT NOT NULL DEFAULT '',
	variant TEXT NOT NULL DEFAULT '',
	palette TEXT NOT NULL
);
`}, {sql: `
-- Filters hide stories from editions, or show only some. Every filter is
-- available to every feed and source: enabled is whether it's on by default,
-- and a feed or source can choose differently for itself in filter_choices,
-- where no row means it goes along with the level above.
CREATE TABLE filters (
	id         INTEGER PRIMARY KEY,
	name       TEXT NOT NULL,
	action     TEXT NOT NULL, -- 'hide' or 'only'
	field      TEXT NOT NULL, -- 'link', 'title', 'author' or 'summary'
	match      TEXT NOT NULL, -- 'contains', 'prefix' or 'regex'
	pattern    TEXT NOT NULL,
	enabled    INTEGER NOT NULL DEFAULT 0, -- on by default, everywhere
	created_at INTEGER NOT NULL
);
-- Names are unique, ignoring case.
CREATE UNIQUE INDEX filters_name ON filters (name COLLATE NOCASE);
CREATE TABLE filter_choices (
	filter_id INTEGER NOT NULL REFERENCES filters(id) ON DELETE CASCADE,
	feed_id   INTEGER REFERENCES feeds(id) ON DELETE CASCADE,
	source_id INTEGER REFERENCES sources(id) ON DELETE CASCADE,
	enabled   INTEGER NOT NULL,
	CHECK ((feed_id IS NULL) != (source_id IS NULL))
);
CREATE UNIQUE INDEX filter_choices_feed ON filter_choices (filter_id, feed_id) WHERE feed_id IS NOT NULL;
CREATE UNIQUE INDEX filter_choices_source ON filter_choices (filter_id, source_id) WHERE source_id IS NOT NULL;
-- Ships off; switch it on in Settings to hide Shorts everywhere.
INSERT INTO filters (name, action, field, match, pattern, enabled, created_at)
VALUES ('Hide YouTube Shorts', 'hide', 'link', 'contains', 'youtube.com/shorts/', 0, CAST(strftime('%s', 'now') AS INTEGER));
`}, {sql: `
-- How a feed keeps its sources and its sections ordered: '' as arranged, or
-- 'name' for A–Z. Positions are kept either way, for going back to manual.
ALTER TABLE feeds ADD COLUMN sort_sources  TEXT NOT NULL DEFAULT '';
ALTER TABLE feeds ADD COLUMN sort_sections TEXT NOT NULL DEFAULT '';
`}, {sql: `
-- Who makes a source: author is the user's choice, feed_author what the
-- feed reports, kept apart like title and feed_title.
ALTER TABLE sources ADD COLUMN author      TEXT NOT NULL DEFAULT '';
ALTER TABLE sources ADD COLUMN feed_author TEXT NOT NULL DEFAULT '';
`}, {sql: `
-- Fields are things every source can have a value for, shared by all feeds.
-- fills is what a source shows without a value of its own: '' for nothing,
-- or 'author' for the author its feed reports (sources.feed_author).
CREATE TABLE fields (
	id         INTEGER PRIMARY KEY,
	name       TEXT NOT NULL,
	fills      TEXT NOT NULL DEFAULT '',
	position   INTEGER NOT NULL,
	created_at INTEGER NOT NULL
);
-- Names are unique, ignoring case.
CREATE UNIQUE INDEX fields_name ON fields (name COLLATE NOCASE);
CREATE TABLE field_values (
	source_id INTEGER NOT NULL REFERENCES sources(id) ON DELETE CASCADE,
	field_id  INTEGER NOT NULL REFERENCES fields(id) ON DELETE CASCADE,
	value     TEXT NOT NULL,
	PRIMARY KEY (source_id, field_id)
);
-- Author becomes the first field, and a feed sorted by author is now sorted by it.
INSERT INTO fields (name, fills, position, created_at)
VALUES ('Author', 'author', 1, CAST(strftime('%s', 'now') AS INTEGER));
INSERT INTO field_values (source_id, field_id, value)
SELECT id, (SELECT id FROM fields WHERE fills = 'author'), author FROM sources WHERE author != '';
UPDATE feeds SET sort_sources = 'field:' || (SELECT id FROM fields WHERE fills = 'author') WHERE sort_sources = 'author';
ALTER TABLE sources DROP COLUMN author;
`}, {sql: `
-- How a feed groups its sources: '' under its sections, or 'field:' and a
-- field's ID for one heading per value of that field. Sections are kept either way.
ALTER TABLE feeds ADD COLUMN layout TEXT NOT NULL DEFAULT '';
`}, {rebuild: true, sql: `
-- Editions outlive their feed: each keeps the feed's name and zone, and
-- loses only the link when the feed is deleted.
CREATE TABLE deliveries_new (
	id          INTEGER PRIMARY KEY,
	feed_id     INTEGER REFERENCES feeds(id) ON DELETE SET NULL,
	feed_name   TEXT NOT NULL,
	timezone    TEXT NOT NULL,
	destination TEXT NOT NULL,
	item_count  INTEGER NOT NULL,
	sent_at     INTEGER NOT NULL
);
INSERT INTO deliveries_new (id, feed_id, feed_name, timezone, destination, item_count, sent_at)
SELECT d.id, d.feed_id, f.name, f.timezone, d.destination, d.item_count, d.sent_at
FROM deliveries d JOIN feeds f ON f.id = d.feed_id;
DROP TABLE deliveries;
ALTER TABLE deliveries_new RENAME TO deliveries;
CREATE INDEX deliveries_feed ON deliveries (feed_id, sent_at);
`}, {rebuild: true, sql: `
-- Editions take the stories published in a period, set by the feed's
-- schedule, instead of whatever hasn't been sent: stories no longer say
-- which edition they went in, and each edition says what period it covers.
-- Older editions covered everything up to when they were sent.
ALTER TABLE deliveries ADD COLUMN period_start INTEGER NOT NULL DEFAULT 0;
ALTER TABLE deliveries ADD COLUMN period_end   INTEGER NOT NULL DEFAULT 0;
UPDATE deliveries SET period_end = sent_at;
CREATE TABLE items_new (
	id           INTEGER PRIMARY KEY,
	source_id    INTEGER NOT NULL REFERENCES sources(id) ON DELETE CASCADE,
	guid         TEXT NOT NULL,
	title        TEXT NOT NULL,
	link         TEXT NOT NULL DEFAULT '',
	summary      TEXT NOT NULL DEFAULT '',
	author       TEXT NOT NULL DEFAULT '',
	published_at INTEGER NOT NULL,
	fetched_at   INTEGER NOT NULL,
	UNIQUE (source_id, guid)
);
INSERT INTO items_new (id, source_id, guid, title, link, summary, author, published_at, fetched_at)
SELECT id, source_id, guid, title, link, summary, author, published_at, fetched_at FROM items;
DROP TABLE items;
ALTER TABLE items_new RENAME TO items;
CREATE INDEX items_published ON items (source_id, published_at);
`}, {sql: `
-- A scheduled feed's editions each belong to a block of its schedule,
-- ending at block_end, a scheduled run. An edition published early by hand
-- covers its block so far (period_end is before block_end), until the
-- complete one replaces it. NULL for a feed without a schedule, and for
-- editions from before blocks.
ALTER TABLE deliveries ADD COLUMN block_end INTEGER;
CREATE INDEX deliveries_block ON deliveries (feed_id, block_end);
`}, {sql: `
-- Publishing and reading are kept apart. What a feed has published, which
-- decides what it publishes next, is the publisher's own record here, gone
-- with the feed. Editions belong to the archive: each keeps what it was
-- published with, and goes with its feed's editions by series, the feed's
-- ID, which no later feed is given. Editions of feeds deleted before this get
-- a series per name, below zero. An edition replaced by a newer one of the
-- same block points to it, and stays.
CREATE TABLE published (
	id           INTEGER PRIMARY KEY,
	feed_id      INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
	period_start INTEGER NOT NULL,
	period_end   INTEGER NOT NULL,
	block_end    INTEGER, -- NULL for a feed without a schedule
	made_at      INTEGER NOT NULL
);
CREATE INDEX published_feed ON published (feed_id, period_end);
INSERT INTO published (feed_id, period_start, period_end, block_end, made_at)
SELECT feed_id, period_start, period_end, block_end, sent_at FROM deliveries WHERE feed_id IS NOT NULL;
CREATE TABLE deliveries_new (
	id           INTEGER PRIMARY KEY,
	series       INTEGER NOT NULL,
	feed_name    TEXT NOT NULL,
	timezone     TEXT NOT NULL,
	destination  TEXT NOT NULL,
	item_count   INTEGER NOT NULL,
	sent_at      INTEGER NOT NULL,
	period_start INTEGER NOT NULL,
	period_end   INTEGER NOT NULL,
	block_end    INTEGER,
	replaced_by  INTEGER
);
INSERT INTO deliveries_new (id, series, feed_name, timezone, destination, item_count, sent_at, period_start, period_end, block_end)
SELECT id, COALESCE(feed_id, -(SELECT MIN(o.id) FROM deliveries o WHERE o.feed_id IS NULL AND o.feed_name = d.feed_name)),
	feed_name, timezone, destination, item_count, sent_at, period_start, period_end, block_end
FROM deliveries d;
DROP TABLE deliveries;
ALTER TABLE deliveries_new RENAME TO deliveries;
CREATE INDEX deliveries_series ON deliveries (series, period_end);
CREATE INDEX deliveries_block ON deliveries (series, block_end);
`}, {sql: `
-- Every feed has a schedule, so each story belongs to one block of it. A
-- feed that was published only by hand comes out daily at 06:00 in its zone.
UPDATE feeds SET schedule = '0 6 * * *' WHERE schedule = '';
`}, {rebuild: true, code: dropUnblockedEditions}, {code: dropPreviews}}

// dropUnblockedEditions makes every edition, and every record of one
// published, belong to a block. Ones from before blocks go, with their files
// (one already gone is fine), along with what was recorded of them; and the
// archive's table is named for what it holds.
func dropUnblockedEditions(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT destination FROM deliveries WHERE block_end IS NULL`)
	if err != nil {
		return err
	}
	var files []string
	for rows.Next() {
		var dest string
		if err := rows.Scan(&dest); err != nil {
			rows.Close()
			return err
		}
		files = append(files, dest)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM published WHERE block_end IS NULL;
CREATE TABLE published_new (
	id           INTEGER PRIMARY KEY,
	feed_id      INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
	period_start INTEGER NOT NULL,
	period_end   INTEGER NOT NULL,
	block_end    INTEGER NOT NULL,
	made_at      INTEGER NOT NULL
);
INSERT INTO published_new SELECT id, feed_id, period_start, period_end, block_end, made_at FROM published;
DROP TABLE published;
ALTER TABLE published_new RENAME TO published;
CREATE INDEX published_feed ON published (feed_id, block_end);
CREATE TABLE editions (
	id           INTEGER PRIMARY KEY,
	series       INTEGER NOT NULL, -- the feed's ID, which no later feed is given
	feed_name    TEXT NOT NULL,
	timezone     TEXT NOT NULL,
	destination  TEXT NOT NULL,
	item_count   INTEGER NOT NULL,
	sent_at      INTEGER NOT NULL,
	period_start INTEGER NOT NULL,
	period_end   INTEGER NOT NULL,
	block_end    INTEGER NOT NULL,
	replaced_by  INTEGER -- the newer edition of the same block that replaces it
);
INSERT INTO editions SELECT id, series, feed_name, timezone, destination, item_count, sent_at,
	period_start, period_end, block_end, replaced_by FROM deliveries WHERE block_end IS NOT NULL;
DROP TABLE deliveries;
CREATE INDEX editions_series ON editions (series, block_end);
`); err != nil {
		return err
	}
	return removeEditionFiles(files, nil)
}

// removeEditionFiles removes editions' files, as the file deliverer wrote
// them: each destination's HTML and its text alongside, unless another
// edition kept uses it. A file that's already gone is fine.
func removeEditionFiles(dests []string, kept map[string]bool) error {
	for _, dest := range dests {
		base, ok := strings.CutSuffix(dest, ".html")
		if !ok || !filepath.IsAbs(dest) || kept[dest] {
			continue
		}
		for _, f := range []string{dest, base + ".txt"} {
			if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

// dropPreviews leaves each block one edition, its full one, as editions are
// no longer published early: previews and the editions they were replaced
// by go, with their files and what was recorded of publishing them, and a
// block can't have a second edition.
func dropPreviews(ctx context.Context, tx *sql.Tx) error {
	const gone = `period_end < block_end OR replaced_by IS NOT NULL`
	var drop []string
	kept := map[string]bool{}
	rows, err := tx.QueryContext(ctx, `SELECT destination, `+gone+` FROM editions`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var dest string
		var goes bool
		if err := rows.Scan(&dest, &goes); err != nil {
			rows.Close()
			return err
		}
		if goes {
			drop = append(drop, dest)
		} else {
			kept[dest] = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM editions WHERE `+gone+`;
DELETE FROM published WHERE period_end < block_end;
ALTER TABLE editions DROP COLUMN replaced_by;
DROP INDEX editions_series;
CREATE UNIQUE INDEX editions_block ON editions (series, block_end);
`); err != nil {
		return err
	}
	return removeEditionFiles(drop, kept)
}

// foldersToSections turns each source's folder path ("News / Local") into
// nested sections, then drops the folder column.
func foldersToSections(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, feed_id, folder FROM sources WHERE folder != '' ORDER BY id`)
	if err != nil {
		return err
	}
	type foldered struct {
		id, feedID int64
		folder     string
	}
	var todo []foldered
	for rows.Next() {
		var f foldered
		if err := rows.Scan(&f.id, &f.feedID, &f.folder); err != nil {
			rows.Close()
			return err
		}
		todo = append(todo, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, f := range todo {
		sectionID, err := ensureSection(ctx, tx, f.feedID, strings.Split(f.folder, " / "))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE sources SET section_id = NULLIF(?, 0) WHERE id = ?`, sectionID, f.id); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `ALTER TABLE sources DROP COLUMN folder`)
	return err
}

func migrate(ctx context.Context, db *sql.DB) error {
	var v int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	for i := v; i < len(migrations); i++ {
		if err := runMigration(ctx, db, migrations[i], i+1); err != nil {
			return err
		}
	}
	return nil
}

// runMigration applies m and sets the schema version to version.
func runMigration(ctx context.Context, db *sql.DB, m migration, version int) error {
	if m.rebuild {
		// Only takes effect outside a transaction; the pool's one
		// connection is the one the transaction below uses.
		if _, err := db.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
			return err
		}
		defer db.ExecContext(ctx, "PRAGMA foreign_keys = ON")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if m.sql != "" {
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			return err
		}
	}
	if m.code != nil {
		if err := m.code(ctx, tx); err != nil {
			return err
		}
	}
	if m.rebuild {
		rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
		if err != nil {
			return err
		}
		broken := rows.Next()
		rows.Close()
		if broken {
			return fmt.Errorf("migration %d leaves broken references", version)
		}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
		return err
	}
	return tx.Commit()
}

// ---- feeds ----

const feedCols = `f.id, f.name, f.schedule, f.timezone, COALESCE(f.max_per_source, 0), f.sort_sources, f.sort_sections, f.layout, f.created_at,
	(SELECT COUNT(*) FROM sources WHERE feed_id = f.id)`

func scanFeed(sc interface{ Scan(...any) error }) (Feed, error) {
	var f Feed
	var created int64
	err := sc.Scan(&f.ID, &f.Name, &f.Schedule, &f.Timezone, &f.MaxPerSource, &f.SortSources, &f.SortSections, &f.Layout, &created, &f.SourceCount)
	f.CreatedAt = time.Unix(created, 0)
	return f, err
}

func (s *Store) CreateFeed(ctx context.Context, name, schedule, tz string) (Feed, error) {
	if _, err := s.GetFeed(ctx, name); err == nil {
		return Feed{}, fmt.Errorf("feed %q: %w", name, ErrExists)
	} else if !errors.Is(err, ErrNotFound) {
		return Feed{}, err
	}
	// Editions in the archive go by their feed's ID, so a new feed never
	// takes the ID of one that has editions, even once it's deleted.
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO feeds (id, name, schedule, timezone, created_at)
		VALUES (MAX((SELECT COALESCE(MAX(id), 0) FROM feeds), (SELECT COALESCE(MAX(series), 0) FROM editions)) + 1, ?, ?, ?, ?)`,
		name, schedule, tz, time.Now().Unix()); err != nil {
		return Feed{}, err
	}
	return s.GetFeed(ctx, name)
}

func (s *Store) GetFeed(ctx context.Context, name string) (Feed, error) {
	f, err := scanFeed(s.db.QueryRowContext(ctx,
		`SELECT `+feedCols+` FROM feeds f WHERE f.name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return Feed{}, fmt.Errorf("feed %q: %w", name, ErrNotFound)
	}
	return f, err
}

func (s *Store) GetFeedByID(ctx context.Context, id int64) (Feed, error) {
	f, err := scanFeed(s.db.QueryRowContext(ctx,
		`SELECT `+feedCols+` FROM feeds f WHERE f.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Feed{}, fmt.Errorf("feed %d: %w", id, ErrNotFound)
	}
	return f, err
}

func (s *Store) ListFeeds(ctx context.Context) ([]Feed, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+feedCols+` FROM feeds f ORDER BY f.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Feed
	for rows.Next() {
		f, err := scanFeed(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// UpdateFeed renames a feed and sets its schedule. It returns ErrExists if
// another feed already has the name.
func (s *Store) UpdateFeed(ctx context.Context, id int64, name, schedule, tz string) error {
	if other, err := s.GetFeed(ctx, name); err == nil && other.ID != id {
		return fmt.Errorf("feed %q: %w", name, ErrExists)
	} else if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE feeds SET name = ?, schedule = ?, timezone = ? WHERE id = ?`, name, schedule, tz, id)
	return err
}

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

// DeleteFeed deletes the feed, its sources and its record of what it has
// published. Its editions are the archive's, and stay.
func (s *Store) DeleteFeed(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM feeds WHERE id = ?`, id)
	return err
}

// ---- sources ----

// AddSource adds a source to the feed; added is false if its URL was already present.
func (s *Store) AddSource(ctx context.Context, feedID int64, f SourceFields) (added bool, err error) {
	if err := checkSection(ctx, s.db, feedID, f.SectionID); err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO sources (feed_id, url, title, site_url, section_id, max_per_source, position, created_at)
		VALUES (?, ?, ?, ?, NULLIF(?, 0), NULLIF(?, 0), `+nextSourcePosition+`, ?)`,
		feedID, f.URL, f.Title, f.SiteURL, f.SectionID, f.MaxPerSource, feedID, time.Now().Unix())
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return false, err
	}
	return true, setValues(ctx, s.db, id, f.Values)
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
	for _, e := range edits {
		if e.Remove {
			continue
		}
		if err := checkSection(ctx, tx, feedID, e.SectionID); err != nil {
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
		if err := setValues(ctx, tx, e.ID, e.Values); err != nil {
			return nil, err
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
		if err := setValues(ctx, tx, id, e.Values); err != nil {
			return nil, err
		}
		unfetched = append(unfetched, id)
	}
	return unfetched, tx.Commit()
}

// nextSourcePosition puts a new source after the feed's others. It takes the
// feed ID as its one parameter.
const nextSourcePosition = `(SELECT COALESCE(MAX(position), 0) + 1 FROM sources WHERE feed_id = ?)`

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

// ListAllSources returns every source across all feeds.
func (s *Store) ListAllSources(ctx context.Context) ([]Source, error) {
	return s.querySources(ctx, ``)
}

func (s *Store) querySources(ctx context.Context, where string, args ...any) ([]Source, error) {
	out, err := s.scanSources(ctx, where, args...)
	if err != nil {
		return nil, err
	}
	if err := loadValues(ctx, s.db, out, where, args...); err != nil {
		return nil, err
	}
	sections, err := s.querySections(ctx, where, args...)
	if err != nil {
		return nil, err
	}
	paths := SectionPaths(sections)
	for i := range out {
		out[i].SectionPath = paths[out[i].SectionID]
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

// SuggestFeedTitle sets the title a source reports, if it hasn't reported
// one itself; it's how an imported title shows until the first fetch.
func (s *Store) SuggestFeedTitle(ctx context.Context, sourceID int64, title string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sources SET feed_title = ? WHERE id = ? AND feed_title = ''`, title, sourceID)
	return err
}

// ---- items ----

// UpsertItems stores items, ignoring ones already seen, and returns how many were new.
func (s *Store) UpsertItems(ctx context.Context, sourceID int64, items []NewItem) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO items (source_id, guid, title, link, summary, author, published_at, fetched_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (source_id, guid) DO NOTHING`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	now := time.Now().Unix()
	inserted := 0
	for _, it := range items {
		res, err := stmt.ExecContext(ctx, sourceID, it.GUID, it.Title, it.Link, it.Summary,
			it.Author, it.PublishedAt.Unix(), now)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		inserted += int(n)
	}
	return inserted, tx.Commit()
}

// A Period is the stretch of time an edition covers: stories published
// after Start, up to and including End.
type Period struct {
	Start, End time.Time
}

// StoryTimes returns when each of the feed's stories published in p was
// published, oldest first.
func (s *Store) StoryTimes(ctx context.Context, feedID int64, p Period) ([]time.Time, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT i.published_at FROM items i JOIN sources s ON s.id = i.source_id
		WHERE s.feed_id = ? AND i.published_at > ? AND i.published_at <= ?
		ORDER BY i.published_at`, feedID, p.Start.Unix(), p.End.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []time.Time
	for rows.Next() {
		var t int64
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, time.Unix(t, 0))
	}
	return out, rows.Err()
}

// LatestStoryBefore returns when the feed's latest story published at or
// before t was published, and false if there's none.
func (s *Store) LatestStoryBefore(ctx context.Context, feedID int64, t time.Time) (time.Time, bool, error) {
	return s.lastTime(ctx, `SELECT MAX(i.published_at) FROM items i JOIN sources s ON s.id = i.source_id
		WHERE s.feed_id = ? AND i.published_at <= ?`, feedID, t.Unix())
}

// EarliestStoryAfter returns when the feed's earliest story published after
// t was published, and false if there's none.
func (s *Store) EarliestStoryAfter(ctx context.Context, feedID int64, t time.Time) (time.Time, bool, error) {
	return s.lastTime(ctx, `SELECT MIN(i.published_at) FROM items i JOIN sources s ON s.id = i.source_id
		WHERE s.feed_id = ? AND i.published_at > ?`, feedID, t.Unix())
}

// PeriodItems returns the feed's items published in p, grouped by source (in
// source order), newest first within each. Stories published in the grace
// before p are included too if they arrived late: after the edition whose
// period they belong to was made, or with no such edition at all.
func (s *Store) PeriodItems(ctx context.Context, feedID int64, p Period, grace time.Duration) ([]Item, error) {
	start := p.Start.Unix()
	rows, err := s.db.QueryContext(ctx, `
		SELECT i.id, i.source_id, COALESCE(NULLIF(s.title, ''), NULLIF(s.feed_title, ''), s.url),
		       i.title, i.link, i.summary, i.author, i.published_at
		FROM items i JOIN sources s ON s.id = i.source_id
		WHERE s.feed_id = ? AND i.published_at <= ? AND (i.published_at > ?
			OR i.published_at > ? AND NOT EXISTS (
				SELECT 1 FROM published p
				WHERE p.feed_id = s.feed_id AND p.period_start < i.published_at
				  AND i.published_at <= p.period_end AND i.fetched_at <= p.made_at))
		ORDER BY s.id, i.published_at DESC, i.id DESC`,
		feedID, p.End.Unix(), start, start-int64(grace/time.Second))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		var it Item
		var pub int64
		if err := rows.Scan(&it.ID, &it.SourceID, &it.SourceName, &it.Title, &it.Link,
			&it.Summary, &it.Author, &pub); err != nil {
			return nil, err
		}
		it.PublishedAt = time.Unix(pub, 0)
		out = append(out, it)
	}
	return out, rows.Err()
}
