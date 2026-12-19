package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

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
-- Imported color schemes for the web UI; palette is a JSON object of the
-- scheme's colors (base00 to base0F).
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
`}, {rebuild: true, code: dropUnblockedEditions}, {code: dropPreviews}, {sql: `
-- Editions are rendered from the stored stories when they're read, so
-- neither the editions made so far nor the record of making them are kept.
-- Their files are left where they are.
DROP TABLE editions;
DROP TABLE published;
`}, {sql: `
-- Sources have no fields any more: a feed is laid out by its sections and
-- sorted as arranged or by name. What a feed reports about itself, such as
-- its author, is still kept on the source.
DROP TABLE field_values;
DROP TABLE fields;
UPDATE feeds SET sort_sources = '' WHERE sort_sources LIKE 'field:%';
ALTER TABLE feeds DROP COLUMN layout;
`}, {code: everySourceInASection}, {sql: `
-- Stories are capped per section now, by a global number and each source's own.
ALTER TABLE feeds DROP COLUMN max_per_source;
UPDATE settings SET key = 'max_per_section' WHERE key = 'max_per_source';
`}, {sql: `
-- Stories saved for later. Each is a copy, so it outlives the source and
-- feed it came from; item_id is the story it was saved from while that's
-- still stored.
CREATE TABLE saved (
	id           INTEGER PRIMARY KEY,
	item_id      INTEGER UNIQUE REFERENCES items(id) ON DELETE SET NULL,
	feed_name    TEXT NOT NULL,
	source_name  TEXT NOT NULL,
	timezone     TEXT NOT NULL, -- the feed's, to show when it was published
	title        TEXT NOT NULL,
	link         TEXT NOT NULL,
	summary      TEXT NOT NULL,
	author       TEXT NOT NULL,
	published_at INTEGER NOT NULL,
	saved_at     INTEGER NOT NULL
);
`}, {sql: `
-- A saved story is known by its source's URL and its guid, which are the
-- same in every feed with a copy of the source, instead of by one copy of
-- it. A saved story whose own is gone already gets a guid of its own.
CREATE TABLE saved_new (
	id           INTEGER PRIMARY KEY,
	source_url   TEXT NOT NULL,
	guid         TEXT NOT NULL,
	feed_name    TEXT NOT NULL,
	source_name  TEXT NOT NULL,
	timezone     TEXT NOT NULL, -- the feed's, to show when it was published
	title        TEXT NOT NULL,
	link         TEXT NOT NULL,
	summary      TEXT NOT NULL,
	author       TEXT NOT NULL,
	published_at INTEGER NOT NULL,
	saved_at     INTEGER NOT NULL,
	UNIQUE (source_url, guid)
);
INSERT INTO saved_new
SELECT v.id, COALESCE(s.url, ''), COALESCE(i.guid, 'saved:' || v.id), v.feed_name, v.source_name, v.timezone,
	v.title, v.link, v.summary, v.author, v.published_at, v.saved_at
FROM saved v LEFT JOIN items i ON i.id = v.item_id LEFT JOIN sources s ON s.id = i.source_id;
DROP TABLE saved;
ALTER TABLE saved_new RENAME TO saved;
`}, {sql: `
-- How a feed's editions are delivered besides the web, such as by email,
-- and the latest block delivered that way, so each is sent once.
CREATE TABLE feed_delivery (
	feed_id        INTEGER PRIMARY KEY REFERENCES feeds(id) ON DELETE CASCADE,
	mode           TEXT NOT NULL,
	sent_block_end INTEGER NOT NULL DEFAULT 0
);
`}, {sql: `
-- Signed-in browsers, by a hash of the token in each one's cookie. The
-- password's hash is in settings, as password_hash.
CREATE TABLE sessions (
	token_hash TEXT PRIMARY KEY,
	created_at INTEGER NOT NULL
);
`}, {rebuild: true, sql: `
-- Accounts, each logging in by its email, ignoring case. One without a
-- password can't log in until it's given one.
CREATE TABLE users (
	id            INTEGER PRIMARY KEY,
	email         TEXT NOT NULL,
	password_hash TEXT NOT NULL DEFAULT '',
	created_at    INTEGER NOT NULL
);
CREATE UNIQUE INDEX users_email ON users (email COLLATE NOCASE);
`, code: accountsOwnEverything}, {sql: `
-- Saved stories go in folders, named by the account, or in none (''). A
-- saved story isn't shown with its feed any more, and can be saved from a
-- link instead of a feed.
ALTER TABLE saved ADD COLUMN folder TEXT NOT NULL DEFAULT '';
ALTER TABLE saved DROP COLUMN feed_name;
`}, {sql: `
-- Folders are kept even with nothing in them, until they're deleted, and
-- their names are distinct ignoring case. Deleting one puts its stories in
-- none.
CREATE TABLE folders (
	id         INTEGER PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name       TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX folders_name ON folders (user_id, name COLLATE NOCASE);
INSERT INTO folders (user_id, name, created_at)
SELECT user_id, MIN(folder), MIN(saved_at) FROM saved WHERE folder != '' GROUP BY user_id, folder COLLATE NOCASE;
ALTER TABLE saved ADD COLUMN folder_id INTEGER REFERENCES folders(id) ON DELETE SET NULL;
UPDATE saved SET folder_id = (SELECT f.id FROM folders f WHERE f.user_id = saved.user_id AND f.name = saved.folder COLLATE NOCASE)
WHERE folder != '';
ALTER TABLE saved DROP COLUMN folder;
`}, {sql: `
-- Every account has a default folder, which can't be deleted: Unsorted
-- until it's renamed, or the account's folder called that already. Saved
-- stories in it keep no folder_id. Folders are kept in an order of the
-- account's choosing, starting with the default and the rest A–Z.
ALTER TABLE folders ADD COLUMN is_default INTEGER NOT NULL DEFAULT 0;
ALTER TABLE folders ADD COLUMN position INTEGER NOT NULL DEFAULT 0;
UPDATE folders SET is_default = 1 WHERE name = 'Unsorted' COLLATE NOCASE;
INSERT INTO folders (user_id, name, created_at, is_default)
SELECT id, 'Unsorted', created_at, 1 FROM users WHERE id NOT IN (SELECT user_id FROM folders WHERE is_default);
UPDATE saved SET folder_id = NULL WHERE folder_id IN (SELECT id FROM folders WHERE is_default);
UPDATE folders SET position = 1 + (SELECT COUNT(*) FROM folders o WHERE o.user_id = folders.user_id AND NOT o.is_default
	AND (o.name < folders.name COLLATE NOCASE OR (o.name = folders.name COLLATE NOCASE AND o.id < folders.id)))
WHERE NOT is_default;
CREATE UNIQUE INDEX folders_default ON folders (user_id) WHERE is_default;
`}, {sql: `
-- Two-factor login: an account with a TOTP secret also needs a code from
-- it to log in. totp_step is the time step of the last code used, so no code
-- works twice. A login waiting for its code is pending, by a hash of the
-- token in the browser's cookie, until it gets the code, too many wrong
-- ones, or too old.
ALTER TABLE users ADD COLUMN totp_secret TEXT NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN totp_step INTEGER NOT NULL DEFAULT 0;
CREATE TABLE pending_logins (
	token_hash TEXT PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	attempts   INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);
-- Admins log in to the admin site, which manages accounts. They're nobody's
-- account, and each has a password and a TOTP secret, both needed to log
-- in. Their sessions end at a fixed time, however much they're used.
CREATE TABLE admins (
	id            INTEGER PRIMARY KEY,
	name          TEXT NOT NULL,
	password_hash TEXT NOT NULL,
	totp_secret   TEXT NOT NULL,
	totp_step     INTEGER NOT NULL DEFAULT 0,
	created_at    INTEGER NOT NULL
);
CREATE UNIQUE INDEX admins_name ON admins (name COLLATE NOCASE);
CREATE TABLE admin_sessions (
	token_hash TEXT PRIMARY KEY,
	admin_id   INTEGER NOT NULL REFERENCES admins(id) ON DELETE CASCADE,
	expires_at INTEGER NOT NULL
);
`}, {sql: `
-- Backup codes, each used in place of a two-factor code once, for when the
-- authenticator app isn't to hand. Kept by a hash of the code.
CREATE TABLE backup_codes (
	user_id   INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	code_hash TEXT NOT NULL,
	PRIMARY KEY (user_id, code_hash)
);
CREATE TABLE admin_backup_codes (
	admin_id  INTEGER NOT NULL REFERENCES admins(id) ON DELETE CASCADE,
	code_hash TEXT NOT NULL,
	PRIMARY KEY (admin_id, code_hash)
);
`}, {sql: `
-- Saved stories are kept in an order of the account's choosing, within
-- each folder, starting with the order they were saved in, newest first.
ALTER TABLE saved ADD COLUMN position INTEGER NOT NULL DEFAULT 0;
UPDATE saved SET position = 1 + (SELECT COUNT(*) FROM saved o WHERE o.user_id = saved.user_id
	AND (o.saved_at > saved.saved_at OR (o.saved_at = saved.saved_at AND o.id > saved.id)));
`}, {sql: `
-- Feeds are kept in an order of the account's choosing, starting with the
-- order they were listed in, by name.
ALTER TABLE feeds ADD COLUMN position INTEGER NOT NULL DEFAULT 0;
UPDATE feeds SET position = 1 + (SELECT COUNT(*) FROM feeds o WHERE o.user_id = feeds.user_id
	AND (o.name < feeds.name OR (o.name = feeds.name AND o.id < feeds.id)));
`}, {sql: `
-- Save, new among the item actions, starts pinned, as an account that
-- hasn't chosen yet has it.
UPDATE settings SET value = CASE value WHEN '' THEN 'save' ELSE 'save,' || value END WHERE key = 'pinned';
`}, {sql: `
-- API tokens let a program, such as a hosted service's sign-up, manage
-- accounts through the admin API. Each is named, and kept by a hash of the
-- token, which is shown once when it's made.
CREATE TABLE api_tokens (
	id         INTEGER PRIMARY KEY,
	name       TEXT NOT NULL,
	token_hash TEXT NOT NULL UNIQUE,
	created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX api_tokens_name ON api_tokens (name COLLATE NOCASE);
-- A password link, emailed to an account's address, sets its password
-- once, within a day. An account has at most one: a new one replaces it.
CREATE TABLE password_links (
	user_id    INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
	token_hash TEXT NOT NULL UNIQUE,
	created_at INTEGER NOT NULL
);
`}, {sql: `
-- A suspended account's feeds aren't fetched and its editions aren't sent;
-- logging in to it shows only that it's suspended, and its backups.
ALTER TABLE users ADD COLUMN suspended INTEGER NOT NULL DEFAULT 0;
`}, {sql: `
-- Sections aren't capped any more: only each source's own number is.
DELETE FROM settings WHERE key = 'max_per_section';
`}, {sql: `
-- Editions are kept for a year, and a story as long as its edition. A story
-- its feed gave no date is dated when it's first fetched, so once it's
-- deleted, expired_stories remembers it, or the next fetch would store it
-- again as new.
ALTER TABLE items ADD COLUMN undated INTEGER NOT NULL DEFAULT 0;
CREATE TABLE expired_stories (
	source_id INTEGER NOT NULL REFERENCES sources(id) ON DELETE CASCADE,
	guid      TEXT NOT NULL,
	PRIMARY KEY (source_id, guid)
);
`}, {sql: `
-- An account's feeds' schedules run in one time zone, the account's, and
-- its dates and times are shown in it. Each account takes the zone most of
-- its feeds had (the first of them in its order when it's a tie); feeds in
-- another zone keep their times of day in the new one. Saved stories show
-- in the account's zone too.
INSERT INTO settings (user_id, key, value)
SELECT user_id, 'timezone', timezone FROM (
	SELECT user_id, timezone, ROW_NUMBER() OVER (PARTITION BY user_id ORDER BY COUNT(*) DESC, MIN(position), MIN(id)) AS n
	FROM feeds GROUP BY user_id, timezone)
WHERE n = 1
ON CONFLICT (user_id, key) DO UPDATE SET value = excluded.value;
ALTER TABLE feeds DROP COLUMN timezone;
ALTER TABLE saved DROP COLUMN timezone;
`}, {sql: `
-- Feeds pinned to the site's links, in the sidebar or top bar, each
-- linking to its latest edition.
CREATE TABLE feed_pins (
	feed_id INTEGER PRIMARY KEY REFERENCES feeds(id) ON DELETE CASCADE
);
`}, {sql: `
-- The site's links are always in the sidebar: the Links setting is gone.
DELETE FROM settings WHERE key = 'links';
`}, {sql: `
-- Imported design themes for the web UI: stylesheets, kept as imported.
CREATE TABLE designs (
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	slug    TEXT NOT NULL,
	name    TEXT NOT NULL,
	author  TEXT NOT NULL DEFAULT '',
	css     TEXT NOT NULL,
	PRIMARY KEY (user_id, slug)
);
`}, {sql: `
-- Older and newer always skip empty editions: the setting is gone.
DELETE FROM settings WHERE key = 'skip_empty';
`}, {code: customCSSToDesigns}, {sql: `
-- Wrong two-factor codes in a row make an account or admin wait longer and
-- longer to try another, however it logs in, so a pending login no longer
-- counts its own.
ALTER TABLE users ADD COLUMN wrong_codes INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN code_after INTEGER NOT NULL DEFAULT 0;
ALTER TABLE admins ADD COLUMN wrong_codes INTEGER NOT NULL DEFAULT 0;
ALTER TABLE admins ADD COLUMN code_after INTEGER NOT NULL DEFAULT 0;
ALTER TABLE pending_logins DROP COLUMN attempts;
-- The address an account's editions are emailed to has to be confirmed, with
-- a code sent to it. Ones from before this are taken as confirmed. Codes are
-- kept for a day, to limit how many are sent; open is whether one can still
-- be used.
CREATE TABLE email_codes (
	id      INTEGER PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	address TEXT NOT NULL,
	code    TEXT NOT NULL,
	sent_at INTEGER NOT NULL,
	tries   INTEGER NOT NULL DEFAULT 0,
	open    INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX email_codes_user ON email_codes (user_id);
`}, {code: flattenSections, rebuild: true}, {sql: `
-- Sources no longer keep a website: nothing showed it.
ALTER TABLE sources DROP COLUMN site_url;
`}}

// customCSSToDesigns makes each account's custom CSS, a setting until now, an
// imported CSS theme called Custom CSS. It becomes the chosen one, starting
// with the CSS of the one chosen before, as both applied.
func customCSSToDesigns(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT c.user_id, c.value, COALESCE(s.value, ''), COALESCE(d.css, '') FROM settings c
		LEFT JOIN settings s ON s.user_id = c.user_id AND s.key = 'design'
		LEFT JOIN designs d ON d.user_id = c.user_id AND d.slug = s.value
		WHERE c.key = 'custom_css' AND TRIM(c.value) != ''`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type custom struct {
		user                int64
		css, design, before string
	}
	var all []custom
	for rows.Next() {
		var c custom
		if err := rows.Scan(&c.user, &c.css, &c.design, &c.before); err != nil {
			return err
		}
		all = append(all, c)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range all {
		if c.design == "soft" {
			c.before = softDesign
		}
		css := "/* ==UserStyle==\n@name Custom CSS\n==/UserStyle== */\n\n"
		if c.before != "" {
			css += c.before + "\n\n"
		}
		// Importing a file called Custom CSS may have taken the name.
		name, slug := "Custom CSS", "custom-css"
		for n := 2; ; n++ {
			var taken bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM designs WHERE user_id = ? AND slug = ?)`,
				c.user, slug).Scan(&taken); err != nil {
				return err
			}
			if !taken {
				break
			}
			name, slug = fmt.Sprintf("Custom CSS %d", n), fmt.Sprintf("custom-css-%d", n)
		}
		css = strings.Replace(css, "@name Custom CSS", "@name "+name, 1)
		if _, err := tx.ExecContext(ctx, `INSERT INTO designs (user_id, slug, name, css) VALUES (?, ?, ?, ?)`,
			c.user, slug, name, css+c.css); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (user_id, key, value) VALUES (?, 'design', ?)
			ON CONFLICT (user_id, key) DO UPDATE SET value = excluded.value`, c.user, slug); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM settings WHERE key = 'custom_css'`)
	return err
}

// softDesign is the CSS of the built-in "Rounded", then called "Soft", as it was for
// customCSSToDesigns, but for its blur behind dialogs. It stays as it is when
// "Rounded" changes.
const softDesign = `:root {
  --radius: 14px;
  --radius-sm: 8px;
  --shadow-1: 0 1px 2px rgb(0 0 0 / 14%), 0 2px 6px rgb(0 0 0 / 8%);
  --shadow-2: 0 2px 6px rgb(0 0 0 / 12%), 0 10px 24px rgb(0 0 0 / 16%);
  --shadow-3: 0 4px 12px rgb(0 0 0 / 16%), 0 24px 56px rgb(0 0 0 / 26%);
  --shadow-sheet: 0 1px 3px rgb(0 0 0 / 8%), 0 12px 40px rgb(0 0 0 / 12%);
}

/* The sheet, menus and dialogs stand out by their shadows, not a border. */
.paper, details.menu .items, dialog.act { border-color: transparent; }
header.bar.scrolled { box-shadow: var(--shadow-2); }

/* Buttons press in when clicked. */
:is(button, a.button, summary.button, label.button):active {
  transform: translateY(1px);
  box-shadow: none;
}

/* Fields sit slightly into the page. */
input[type=text], input[type=url], input[type=number], input[type=password], input[type=email],
input[type=time], select, textarea {
  box-shadow: inset 0 1px 2px rgb(0 0 0 / 10%);
}

/* A row lights up under the pointer. */
ul.rows > li { margin: 0 -10px; padding-left: 10px; padding-right: 10px; border-radius: var(--radius-sm);
               transition: background-color .15s; }
ul.rows > li:hover { background-color: var(--tint); }

code { border-radius: 4px; }`

// accountsOwnEverything gives everything an account: feeds (and with them
// their sources, sections and stories), filters, saved stories, settings,
// themes and sessions. If a password was set or there are feeds or saved
// stories, it all goes to a new account called "owner", with the password,
// and the browsers signed in with it stay signed in. Otherwise nothing is
// kept, so a new database starts with no accounts and nothing in it.
func accountsOwnEverything(ctx context.Context, tx *sql.Tx) error {
	var hash string
	var used bool
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT value FROM settings WHERE key = 'password_hash'), ''),
		EXISTS (SELECT 1 FROM feeds) OR EXISTS (SELECT 1 FROM saved)`).Scan(&hash, &used); err != nil {
		return err
	}
	var owner int64
	if hash != "" || used {
		res, err := tx.ExecContext(ctx, `INSERT INTO users (email, password_hash, created_at) VALUES ('owner', ?, ?)`,
			hash, time.Now().Unix())
		if err != nil {
			return err
		}
		if owner, err = res.LastInsertId(); err != nil {
			return err
		}
	} else if _, err := tx.ExecContext(ctx, `DELETE FROM filter_choices; DELETE FROM filters; DELETE FROM saved; DELETE FROM settings;
		DELETE FROM themes; DELETE FROM sessions;`); err != nil {
		return err
	}
	// owner is a number, so it's written into the SQL.
	_, err := tx.ExecContext(ctx, fmt.Sprintf(`
DELETE FROM settings WHERE key = 'password_hash';

CREATE TABLE feeds_new (
	id            INTEGER PRIMARY KEY,
	user_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name          TEXT NOT NULL,
	schedule      TEXT NOT NULL DEFAULT '',
	timezone      TEXT NOT NULL DEFAULT 'UTC',
	created_at    INTEGER NOT NULL,
	sort_sources  TEXT NOT NULL DEFAULT '',
	sort_sections TEXT NOT NULL DEFAULT '',
	UNIQUE (user_id, name)
);
INSERT INTO feeds_new (id, user_id, name, schedule, timezone, created_at, sort_sources, sort_sections)
SELECT id, %[1]d, name, schedule, timezone, created_at, sort_sources, sort_sections FROM feeds;
DROP TABLE feeds;
ALTER TABLE feeds_new RENAME TO feeds;

CREATE TABLE filters_new (
	id         INTEGER PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name       TEXT NOT NULL,
	action     TEXT NOT NULL,
	field      TEXT NOT NULL,
	match      TEXT NOT NULL,
	pattern    TEXT NOT NULL,
	enabled    INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);
INSERT INTO filters_new SELECT id, %[1]d, name, action, field, match, pattern, enabled, created_at FROM filters;
DROP TABLE filters;
ALTER TABLE filters_new RENAME TO filters;
-- An account's filters have distinct names, ignoring case.
CREATE UNIQUE INDEX filters_name ON filters (user_id, name COLLATE NOCASE);

CREATE TABLE saved_new (
	id           INTEGER PRIMARY KEY,
	user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	source_url   TEXT NOT NULL,
	guid         TEXT NOT NULL,
	feed_name    TEXT NOT NULL,
	source_name  TEXT NOT NULL,
	timezone     TEXT NOT NULL,
	title        TEXT NOT NULL,
	link         TEXT NOT NULL,
	summary      TEXT NOT NULL,
	author       TEXT NOT NULL,
	published_at INTEGER NOT NULL,
	saved_at     INTEGER NOT NULL,
	UNIQUE (user_id, source_url, guid)
);
INSERT INTO saved_new SELECT id, %[1]d, source_url, guid, feed_name, source_name, timezone, title, link, summary,
	author, published_at, saved_at FROM saved;
DROP TABLE saved;
ALTER TABLE saved_new RENAME TO saved;

CREATE TABLE settings_new (
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	key     TEXT NOT NULL,
	value   TEXT NOT NULL,
	PRIMARY KEY (user_id, key)
);
INSERT INTO settings_new SELECT %[1]d, key, value FROM settings;
DROP TABLE settings;
ALTER TABLE settings_new RENAME TO settings;

CREATE TABLE themes_new (
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	slug    TEXT NOT NULL,
	name    TEXT NOT NULL,
	author  TEXT NOT NULL DEFAULT '',
	variant TEXT NOT NULL DEFAULT '',
	palette TEXT NOT NULL,
	PRIMARY KEY (user_id, slug)
);
INSERT INTO themes_new SELECT %[1]d, slug, name, author, variant, palette FROM themes;
DROP TABLE themes;
ALTER TABLE themes_new RENAME TO themes;

CREATE TABLE sessions_new (
	token_hash TEXT PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	created_at INTEGER NOT NULL
);
INSERT INTO sessions_new SELECT token_hash, %[1]d, created_at FROM sessions;
DROP TABLE sessions;
ALTER TABLE sessions_new RENAME TO sessions;
`, owner))
	return err
}

// everySourceInASection gives every feed a section, and puts the sources at
// the top of a feed in its "General" section, made if it's missing.
func everySourceInASection(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM feeds WHERE id IN (SELECT feed_id FROM sources WHERE section_id IS NULL)
		OR id NOT IN (SELECT feed_id FROM sections)`)
	if err != nil {
		return err
	}
	var feeds []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		feeds = append(feeds, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, feed := range feeds {
		section, err := ensureSection(ctx, tx, feed, []string{DefaultSection})
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE sources SET section_id = ? WHERE feed_id = ? AND section_id IS NULL`,
			section, feed); err != nil {
			return err
		}
	}
	return nil
}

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

// flattenSections makes every section a top-level one: each section inside
// another is named for its path, like "Tech – Go", and comes after the
// section it was in, followed by its own. One whose name is taken already
// gives its sources to the section with that name. Then the sections table
// loses parent_id, and its names are unique in each feed.
func flattenSections(ctx context.Context, tx *sql.Tx) error {
	type section struct {
		id, feedID, parentID int64
		name                 string
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, feed_id, COALESCE(parent_id, 0), name FROM sections ORDER BY feed_id, position, id`)
	if err != nil {
		return err
	}
	var all []section
	for rows.Next() {
		var sec section
		if err := rows.Scan(&sec.id, &sec.feedID, &sec.parentID, &sec.name); err != nil {
			rows.Close()
			return err
		}
		all = append(all, sec)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	children := map[int64][]section{} // by parent; a feed's top level is under its negated ID
	for _, sec := range all {
		parent := sec.parentID
		if parent == 0 {
			parent = -sec.feedID
		}
		children[parent] = append(children[parent], sec)
	}
	type placed struct {
		id       int64
		position int
		name     string
	}
	var keep []placed
	merge := map[int64]int64{} // a section whose name is taken, to the one with it
	feeds := map[int64]bool{}
	for _, sec := range all {
		if feeds[sec.feedID] {
			continue
		}
		feeds[sec.feedID] = true
		taken := map[string]int64{}
		var place func(sec section, path []string)
		place = func(sec section, path []string) {
			path = append(path[:len(path):len(path)], sec.name)
			name := SectionName(path)
			if id, ok := taken[strings.ToLower(name)]; ok {
				merge[sec.id] = id
			} else {
				taken[strings.ToLower(name)] = sec.id
				keep = append(keep, placed{sec.id, len(taken), name})
			}
			for _, child := range children[sec.id] {
				place(child, path)
			}
		}
		for _, top := range children[-sec.feedID] {
			place(top, nil)
		}
	}
	for from, to := range merge {
		if _, err := tx.ExecContext(ctx, `UPDATE sources SET section_id = ? WHERE section_id = ?`, to, from); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
CREATE TABLE sections_new (
	id         INTEGER PRIMARY KEY,
	feed_id    INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
	name       TEXT NOT NULL,
	position   INTEGER NOT NULL,
	created_at INTEGER NOT NULL
);`); err != nil {
		return err
	}
	for _, p := range keep {
		if _, err := tx.ExecContext(ctx, `INSERT INTO sections_new (id, feed_id, name, position, created_at)
			SELECT id, feed_id, ?, ?, created_at FROM sections WHERE id = ?`, p.name, p.position, p.id); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `
DROP TABLE sections;
ALTER TABLE sections_new RENAME TO sections;
-- A feed's sections have distinct names, ignoring case.
CREATE UNIQUE INDEX sections_name ON sections (feed_id, name COLLATE NOCASE);
`)
	return err
}

func migrate(ctx context.Context, db *sql.DB, path string, now time.Time) (copied string, err error) {
	var v int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return "", err
	}
	if v > len(migrations) {
		return "", newerError{have: v, know: len(migrations)}
	}
	// A database with something in it is copied before it's changed, so
	// going back to the Paperwait that made it only takes putting the copy
	// back. Without a copy, it isn't changed.
	if v > 0 && v < len(migrations) {
		if copied, err = copyBeforeUpdate(ctx, db, path, now); err != nil {
			return "", fmt.Errorf("copy the database before updating it: %w", err)
		}
	}
	for i := v; i < len(migrations); i++ {
		if err := runMigration(ctx, db, migrations[i], i+1); err != nil {
			return copied, err
		}
	}
	return copied, nil
}

// SchemaVersion is the database version this build makes and knows: one
// for each migration. It only goes up.
func SchemaVersion() int { return len(migrations) }

// newerError is a database a newer Paperwait has updated past what this one
// knows, so this one leaves it alone.
type newerError struct{ have, know int }

func (e newerError) Error() string {
	return fmt.Sprintf("this database was updated by a newer Paperwait (database version %d; this one knows up to %d): "+
		"run that version or a newer one, or put back the copy made before the update", e.have, e.know)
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
	// Another process may have run it while this one waited for the lock.
	var v int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v >= version {
		return nil
	}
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
