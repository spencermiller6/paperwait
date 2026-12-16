package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// oldDatabase is a database from just before accounts, with what setup
// puts in it.
func oldDatabase(t *testing.T, setup ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	migrateTo(t, db, slices.IndexFunc(migrations, func(m migration) bool { return strings.Contains(m.sql, "CREATE TABLE users") }))
	for _, q := range setup {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return path
}

func TestMigrationMakesOwner(t *testing.T) {
	ctx := context.Background()
	path := oldDatabase(t,
		`INSERT INTO settings (key, value) VALUES ('password_hash', 'HASH'), ('email_to', 'me@example.com')`,
		`INSERT INTO sessions (token_hash, created_at) VALUES ('TOKEN', 0)`,
		`INSERT INTO feeds (name, schedule, timezone, created_at) VALUES ('Morning', '0 6 * * *', 'UTC', 0)`,
		`INSERT INTO sections (feed_id, name, position, created_at) VALUES (1, 'General', 1, 0)`,
		`INSERT INTO sources (feed_id, url, section_id, created_at) VALUES (1, 'http://a', 1, 0)`,
		`INSERT INTO items (source_id, guid, title, published_at, fetched_at) VALUES (1, 'g', 'Story', 5, 5)`,
		`INSERT INTO saved (source_url, guid, feed_name, source_name, timezone, title, link, summary, author, published_at, saved_at)
			VALUES ('http://a', 'g', 'Morning', 'A', 'UTC', 'Story', '', '', '', 5, 5)`,
		`INSERT INTO themes (slug, name, palette) VALUES ('mine', 'Mine', '{}')`,
		`UPDATE filters SET enabled = 1`,
		`INSERT INTO filter_choices (filter_id, feed_id, enabled) VALUES (1, 1, 0)`,
	)
	root, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	accounts, err := root.ListAccounts(ctx)
	if err != nil || len(accounts) != 1 || accounts[0].Email != "owner" || !accounts[0].HasPassword {
		t.Fatalf("accounts: %+v, %v", accounts, err)
	}
	owner := accounts[0].ID
	if hash, _ := root.PasswordHash(ctx, owner); string(hash) != "HASH" {
		t.Errorf("password hash: %q", hash)
	}
	if id, _, _ := root.SessionAccount(ctx, "TOKEN"); id != owner {
		t.Errorf("the signed-in browser is signed in to %d, want the owner", id)
	}
	st := root.As(owner)
	feeds, _ := st.ListFeeds(ctx)
	if len(feeds) != 1 || feeds[0].Name != "Morning" || feeds[0].UserID != owner {
		t.Fatalf("owner's feeds: %+v", feeds)
	}
	if srcs, _ := st.ListSources(ctx, feeds[0].ID); len(srcs) != 1 {
		t.Errorf("owner's sources: %+v", srcs)
	}
	if set, _ := st.GetSettings(ctx); set.EmailTo != "me@example.com" {
		t.Errorf("owner's settings: %+v", set)
	}
	if saved, _ := st.ListSaved(ctx); len(saved) != 1 {
		t.Errorf("owner's saved stories: %+v", saved)
	}
	if themes, _ := st.ListThemes(ctx); len(themes) != 1 {
		t.Errorf("owner's themes: %+v", themes)
	}
	filters, _ := st.ListFilters(ctx)
	if len(filters) != 1 || !filters[0].Enabled {
		t.Errorf("owner's filters: %+v", filters)
	}
	if c, _ := st.FeedChoices(ctx, feeds[0].ID); len(c) != 1 {
		t.Errorf("feed's filter choices: %+v", c)
	}
}

func TestMigrationWithNothingMakesNoAccount(t *testing.T) {
	ctx := context.Background()
	root, err := Open(ctx, oldDatabase(t, `INSERT INTO themes (slug, name, palette) VALUES ('mine', 'Mine', '{}')`))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if accounts, _ := root.ListAccounts(ctx); len(accounts) != 0 {
		t.Fatalf("accounts: %+v", accounts)
	}
	// Nothing is left over for a new account to find.
	acc, err := root.AddAccount(ctx, "new@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	st := root.As(acc.ID)
	if filters, _ := st.ListFilters(ctx); len(filters) != 0 {
		t.Errorf("a new account's filters: %+v", filters)
	}
	if themes, _ := st.ListThemes(ctx); len(themes) != 0 {
		t.Errorf("a new account's themes: %+v", themes)
	}
}

func TestAccounts(t *testing.T) {
	ctx := context.Background()
	root, err := Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	a, err := root.AddAccount(ctx, "a@example.com", []byte("HASH"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.AddAccount(ctx, "A@Example.com", nil); !errors.Is(err, ErrExists) {
		t.Errorf("same email in another case: %v, want ErrExists", err)
	}
	b, _ := root.AddAccount(ctx, "b@example.com", nil)
	if err := root.SetEmail(ctx, b.ID, "a@EXAMPLE.com"); !errors.Is(err, ErrExists) {
		t.Errorf("changing to a taken email: %v, want ErrExists", err)
	}
	if got, hash, err := root.FindAccount(ctx, "A@EXAMPLE.COM"); err != nil || got.ID != a.ID || string(hash) != "HASH" {
		t.Errorf("find: %+v %q %v", got, hash, err)
	}
	if _, hash, _ := root.FindAccount(ctx, "b@example.com"); hash != nil {
		t.Errorf("no password: hash %q, want nil", hash)
	}

	root.AddSession(ctx, a.ID, "one")
	root.AddSession(ctx, a.ID, "two")
	root.AddSession(ctx, b.ID, "b's")
	if err := root.SetPassword(ctx, a.ID, []byte("NEW"), "one"); err != nil {
		t.Fatal(err)
	}
	for token, want := range map[string]int64{"one": a.ID, "two": 0, "b's": b.ID} {
		if got, _, _ := root.SessionAccount(ctx, token); got != want {
			t.Errorf("session %s after a's new password: account %d, want %d", token, got, want)
		}
	}

	// Each account sees only its own.
	sa, sb := root.As(a.ID), root.As(b.ID)
	fa, _ := sa.CreateFeed(ctx, "News", "0 6 * * *")
	if _, err := sb.CreateFeed(ctx, "News", "0 6 * * *"); err != nil {
		t.Errorf("same feed name in another account: %v", err)
	}
	if _, err := sa.CreateFeed(ctx, "News", "0 6 * * *"); !errors.Is(err, ErrExists) {
		t.Errorf("same feed name in the same account: %v, want ErrExists", err)
	}
	if _, err := sb.GetFeedByID(ctx, fa.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("b getting a's feed: %v, want ErrNotFound", err)
	}
	if all, _ := root.ListFeeds(ctx); len(all) != 2 {
		t.Errorf("the whole store's feeds: %+v", all)
	}
	if _, err := root.As(0).CreateFeed(ctx, "Nobody's", "0 6 * * *"); err == nil {
		t.Error("made a feed without an account")
	}
	sa.AddSource(ctx, fa.ID, SourceFields{URL: "http://a"})
	srcs, _ := sa.ListSources(ctx, fa.ID)
	now := time.Now()
	sa.UpsertItems(ctx, srcs[0].ID, []NewItem{{GUID: "g", Title: "Story", PublishedAt: now}})
	items, _ := sa.PeriodItems(ctx, fa.ID, Period{Start: now.Add(-time.Hour), End: now.Add(time.Hour)})
	if len(items) != 1 {
		t.Fatalf("items: %+v", items)
	}
	if _, err := sb.SaveStory(ctx, items[0].ID, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("b saving a's story: %v, want ErrNotFound", err)
	}
	if all, _ := sb.ListAllSources(ctx); len(all) != 0 {
		t.Errorf("b's sources: %+v", all)
	}

	fil, _ := sa.SaveFilter(ctx, Filter{Name: "F", Action: Hide, Field: FieldTitle, Match: MatchContains, Pattern: "x"})
	if got, _ := sb.ListFilters(ctx); len(got) != 0 {
		t.Errorf("b's filters: %+v", got)
	}
	if err := sb.DeleteFilter(ctx, fil.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("b deleting a's filter: %v, want ErrNotFound", err)
	}
	fb, _ := sb.GetFeed(ctx, "News")
	if err := sb.SetFeedChoice(ctx, fb.ID, fil.ID, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("b choosing a's filter: %v, want ErrNotFound", err)
	}
	if err := sb.SetSourceChoices(ctx, srcs[0].ID, Choices{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("b choosing for a's source: %v, want ErrNotFound", err)
	}

	sa.SaveSettings(ctx, Settings{EmailTo: "a-editions@example.com"})
	if set, _ := sb.GetSettings(ctx); set.EmailTo != "" {
		t.Errorf("b's settings: %+v", set)
	}

	// Deleting an account deletes what's its own.
	if err := root.DeleteAccount(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if all, _ := root.ListFeeds(ctx); len(all) != 1 || all[0].UserID != b.ID {
		t.Errorf("feeds after deleting a: %+v", all)
	}
	if got, _, _ := root.SessionAccount(ctx, "one"); got != 0 {
		t.Error("a's session outlived it")
	}
}

// Folders named on saved stories become folders of their own, one for names
// that differ only in case.
func TestMigrationMakesFolders(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	migrateTo(t, db, slices.IndexFunc(migrations, func(m migration) bool { return strings.Contains(m.sql, "CREATE TABLE folders") }))
	for _, q := range []string{
		`INSERT INTO users (email, created_at) VALUES ('a@example.com', 0)`,
		`INSERT INTO saved (user_id, source_url, guid, source_name, timezone, title, link, summary, author, published_at, saved_at, folder)
			VALUES (1, '', 'x', 'S', 'UTC', 'One', '', '', '', 0, 1, 'Tech'),
			       (1, '', 'y', 'S', 'UTC', 'Two', '', '', '', 0, 2, 'tech'),
			       (1, '', 'z', 'S', 'UTC', 'Three', '', '', '', 0, 3, '')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	root, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	st := root.As(1)
	if names, _ := st.FolderNames(ctx); !slices.Equal(names, []string{"Unsorted", "Tech"}) {
		t.Errorf("folders = %q", names)
	}
	saved, _ := st.ListSaved(ctx)
	if len(saved) != 3 || saved[0].Folder != "Unsorted" || saved[1].Folder != "Tech" || saved[2].Folder != "Tech" {
		t.Errorf("saved = %+v", saved)
	}
}

// Every account gets a default folder: a new Unsorted first, or its own
// folder called that, with the rest after it A–Z.
func TestMigrationOrdersSaved(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	migrateTo(t, db, slices.IndexFunc(migrations, func(m migration) bool { return strings.Contains(m.sql, "saved ADD COLUMN position") }))
	for _, q := range []string{
		`INSERT INTO users (email, created_at) VALUES ('a@example.com', 0)`,
		`INSERT INTO folders (user_id, name, created_at, is_default) VALUES (1, 'Unsorted', 0, 1)`,
		`INSERT INTO saved (user_id, source_url, guid, source_name, timezone, title, link, summary, author, published_at, saved_at)
			VALUES (1, '', 'x', 'S', 'UTC', 'old', '', '', '', 0, 1), (1, '', 'y', 'S', 'UTC', 'new', '', '', '', 0, 2),
			(1, '', 'z', 'S', 'UTC', 'middle', '', '', '', 0, 1)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	root, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	// Newest saved first, as they were listed before.
	if saved, _ := root.As(1).ListSaved(ctx); len(saved) != 3 || saved[0].Title != "new" || saved[1].Title != "middle" || saved[2].Title != "old" {
		t.Errorf("saved = %+v", saved)
	}
}

// Feeds keep the order they were listed in, by name, then new ones go at
// the end, and can be moved.
func TestFeedOrder(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	migrateTo(t, db, slices.IndexFunc(migrations, func(m migration) bool { return strings.Contains(m.sql, "feeds ADD COLUMN position") }))
	for _, q := range []string{
		`INSERT INTO users (email, created_at) VALUES ('a@example.com', 0), ('b@example.com', 0)`,
		`INSERT INTO feeds (user_id, name, created_at) VALUES (1, 'Zed', 0), (2, 'Other', 0), (1, 'Alpha', 0), (1, 'Mid', 0)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	root, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	st := root.As(1)
	names := func() string {
		feeds, err := st.ListFeeds(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, f := range feeds {
			out = append(out, f.Name)
		}
		return strings.Join(out, " ")
	}
	if got := names(); got != "Alpha Mid Zed" {
		t.Errorf("after the migration: %s", got)
	}
	if _, err := st.CreateFeed(ctx, "Beta", "0 6 * * *"); err != nil {
		t.Fatal(err)
	}
	if got := names(); got != "Alpha Mid Zed Beta" {
		t.Errorf("a new feed should go at the end: %s", got)
	}
	feeds, _ := st.ListFeeds(ctx)
	if err := st.MoveFeed(ctx, feeds[3].ID, feeds[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := st.MoveFeed(ctx, feeds[1].ID, 0); err != nil {
		t.Fatal(err)
	}
	if got := names(); got != "Beta Alpha Zed Mid" {
		t.Errorf("after moving: %s", got)
	}
	// Another account's feed can't be moved, or moved before.
	if err := st.MoveFeed(ctx, 2, 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("moving another account's feed: %v", err)
	}
	if err := st.MoveFeed(ctx, feeds[0].ID, 2); !errors.Is(err, ErrNotFound) {
		t.Errorf("moving before another account's feed: %v", err)
	}
}

func TestMigrationAddsDefaultFolder(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	migrateTo(t, db, slices.IndexFunc(migrations, func(m migration) bool { return strings.Contains(m.sql, "is_default") }))
	for _, q := range []string{
		`INSERT INTO users (email, created_at) VALUES ('a@example.com', 0), ('b@example.com', 0)`,
		`INSERT INTO folders (user_id, name, created_at) VALUES (1, 'zebra', 0), (1, 'Apple', 0), (2, 'Tech', 0), (2, 'unsorted', 0)`,
		`INSERT INTO saved (user_id, source_url, guid, source_name, timezone, title, link, summary, author, published_at, saved_at, folder_id)
			VALUES (2, '', 'x', 'S', 'UTC', 'In it', '', '', '', 0, 1, 4), (2, '', 'y', 'S', 'UTC', 'In none', '', '', '', 0, 2, NULL)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	root, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	a, b := root.As(1), root.As(2)
	if folders, _ := a.ListFolders(ctx); len(folders) != 3 || folders[0].Name != "Unsorted" || !folders[0].Default ||
		folders[1].Name != "Apple" || folders[2].Name != "zebra" {
		t.Errorf("a's folders = %+v", folders)
	}
	if folders, _ := b.ListFolders(ctx); len(folders) != 2 || folders[0].Name != "unsorted" || !folders[0].Default {
		t.Errorf("b's folders = %+v", folders)
	}
	if saved, _ := b.ListSaved(ctx); len(saved) != 2 || saved[0].Folder != "unsorted" || saved[1].Folder != "unsorted" {
		t.Errorf("b's saved = %+v", saved)
	}
	if err := b.DeleteFolder(ctx, 4); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting the default folder: %v", err)
	}
}

// The cap on each section is gone, so its saved value goes too; other
// settings stay.
func TestMigrationDropsSectionCap(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	migrateTo(t, db, slices.IndexFunc(migrations, func(m migration) bool { return strings.Contains(m.sql, "key = 'max_per_section';") }))
	for _, q := range []string{
		`INSERT INTO users (email, created_at) VALUES ('a@example.com', 0)`,
		`INSERT INTO settings (user_id, key, value) VALUES (1, 'max_per_section', '6'), (1, 'clock', '12')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	root, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var keys []string
	rows, err := root.db.QueryContext(ctx, `SELECT key FROM settings ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k string
		rows.Scan(&k)
		keys = append(keys, k)
	}
	rows.Close()
	if !slices.Equal(keys, []string{"clock"}) {
		t.Errorf("settings left: %q", keys)
	}
}

// Save, new among the item actions, starts pinned for accounts that chose
// their pinned actions before it, as for those that haven't.
func TestMigrationPinsSave(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	migrateTo(t, db, slices.IndexFunc(migrations, func(m migration) bool { return strings.Contains(m.sql, "Save, new among") }))
	for _, q := range []string{
		`INSERT INTO users (email, created_at) VALUES ('a@example.com', 0), ('b@example.com', 0), ('c@example.com', 0)`,
		`INSERT INTO settings (user_id, key, value) VALUES (1, 'pinned', ''), (2, 'pinned', 'delete,remove'), (3, 'theme', 'auto')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	root, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for user, want := range map[int64][]string{1: {"save"}, 2: {"save", "delete", "remove"}, 3: {"save"}} {
		if set, _ := root.As(user).GetSettings(ctx); !slices.Equal(set.Pinned, want) {
			t.Errorf("account %d pinned = %q, want %q", user, set.Pinned, want)
		}
	}
}

// Feeds' schedules run in their account's time zone: each account takes the
// zone most of its feeds had, the first in its order on a tie, and the
// feeds and saved stories no longer keep one.
func TestMigrationAccountTimezone(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	migrateTo(t, db, slices.IndexFunc(migrations, func(m migration) bool { return strings.Contains(m.sql, "'timezone', timezone") }))
	for _, q := range []string{
		`INSERT INTO users (email, created_at) VALUES ('a@example.com', 0), ('b@example.com', 0), ('c@example.com', 0)`,
		`INSERT INTO feeds (user_id, name, schedule, timezone, created_at, position) VALUES
			(1, 'A1', '0 6 * * *', 'UTC', 0, 1), (1, 'A2', '0 6 * * *', 'Europe/Berlin', 0, 2), (1, 'A3', '0 6 * * *', 'Europe/Berlin', 0, 3),
			(2, 'B1', '0 6 * * *', 'UTC', 0, 2), (2, 'B2', '0 6 * * *', 'Asia/Tokyo', 0, 1)`,
		`INSERT INTO settings (user_id, key, value) VALUES (1, 'clock', '12')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	root, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for user, want := range map[int64]string{1: "Europe/Berlin", 2: "Asia/Tokyo", 3: "UTC"} {
		if set, err := root.As(user).GetSettings(ctx); err != nil || set.Timezone != want {
			t.Errorf("account %d's zone = %q, want %q (err %v)", user, set.Timezone, want, err)
		}
	}
	if set, _ := root.As(1).GetSettings(ctx); set.Clock != "12" {
		t.Error("other settings should stay")
	}
	for _, table := range []string{"feeds", "saved"} {
		var n int
		root.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = 'timezone'`, table).Scan(&n)
		if n != 0 {
			t.Errorf("%s still has a timezone column", table)
		}
	}
}

// Custom CSS becomes a CSS theme, chosen, starting with the one chosen
// before.
func TestMigrationMakesCustomCSSATheme(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	migrateTo(t, db, slices.IndexFunc(migrations, func(m migration) bool { return strings.Contains(m.sql, "key = 'skip_empty'") })+1)
	for _, q := range []string{
		`INSERT INTO users (email, created_at) VALUES ('a@example.com', 0), ('b@example.com', 0), ('c@example.com', 0), ('d@example.com', 0)`,
		`INSERT INTO designs (user_id, slug, name, css) VALUES (2, 'camo', 'Camo', 'camo {}'), (2, 'custom-css', 'Custom CSS', 'old {}')`,
		`INSERT INTO settings (user_id, key, value) VALUES (1, 'custom_css', 'one {}'),
			(2, 'custom_css', 'two {}'), (2, 'design', 'camo'),
			(3, 'custom_css', 'three {}'), (3, 'design', 'soft'),
			(4, 'custom_css', ''), (4, 'design', 'soft')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	root, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for user, want := range map[int64]Design{
		1: {Slug: "custom-css", Name: "Custom CSS", CSS: "/* ==UserStyle==\n@name Custom CSS\n==/UserStyle== */\n\none {}"},
		2: {Slug: "custom-css-2", Name: "Custom CSS 2", CSS: "/* ==UserStyle==\n@name Custom CSS 2\n==/UserStyle== */\n\ncamo {}\n\ntwo {}"},
		3: {Slug: "custom-css", Name: "Custom CSS", CSS: "/* ==UserStyle==\n@name Custom CSS\n==/UserStyle== */\n\n" + softDesign + "\n\nthree {}"},
	} {
		set, _ := root.As(user).GetSettings(ctx)
		if d, err := root.As(user).GetDesign(ctx, set.Design); err != nil || d != want {
			t.Errorf("account %d's CSS theme = %+v (err %v), want %+v", user, d, err, want)
		}
	}
	if set, _ := root.As(4).GetSettings(ctx); set.Design != "soft" {
		t.Errorf("without custom CSS, the theme should stay: %q", set.Design)
	}
	var n int
	root.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings WHERE key = 'custom_css'`).Scan(&n)
	if n != 0 {
		t.Error("the setting should be gone")
	}
}
