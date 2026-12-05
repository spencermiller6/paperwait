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

// A SavedStory is a story saved for later: a copy of it, kept after its
// source or feed is removed. One saved from a feed is known by its source's
// URL and its guid, so it's saved in every feed with a copy of the source.
// One saved from a link has no source URL, and is known by its link.
type SavedStory struct {
	ID          int64
	SourceName  string
	Timezone    string // its feed's, or for a link the account's first feed's
	Title       string
	Link        string
	Summary     string
	Author      string
	PublishedAt time.Time // for a link, when it was saved
	SavedAt     time.Time
	Folder      string // its folder's name
}

// A Folder holds saved stories. It's kept with nothing in it until it's
// deleted, and its name is the account's only one like it, ignoring case.
// Each account has one default folder, which holds the stories saved
// without a folder or left by a deleted one, and can be renamed and moved
// but not deleted. Its stories have no folder_id.
type Folder struct {
	ID      int64
	Name    string
	Default bool
}

// defaultFolder is the name an account's default folder starts with.
const defaultFolder = "Unsorted"

// addDefaultFolder gives a new account its default folder.
func addDefaultFolder(ctx context.Context, tx querier, userID int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO folders (user_id, name, created_at, is_default, position)
		VALUES (?, ?, ?, 1, 0)`, userID, defaultFolder, time.Now().Unix())
	return err
}

// topSaved is the SQL for a position before every saved story of the
// account (bound once, as ?), so a story saved or filed there is first in
// its folder.
const topSaved = `(SELECT COALESCE(MIN(position), 1) - 1 FROM saved WHERE user_id = ?)`

// newSaved is the SQL for a newly saved story's position: first in its
// folder, or last if the account (bound three times, as ?) chose bottom.
const newSaved = `(CASE WHEN (SELECT value FROM settings WHERE user_id = ? AND key = 'new_saved') = 'bottom'
	THEN (SELECT COALESCE(MAX(position), 0) + 1 FROM saved WHERE user_id = ?) ELSE ` + topSaved + ` END)`

// defaultName is the SQL for the name of the account (bound once, as ?)
// default folder, for a saved story with no folder_id.
const defaultName = `(SELECT name FROM folders WHERE user_id = ? AND is_default)`

// SaveStory saves a copy of the stored story itemID in the folder named
// ("" for the default), making the folder if there isn't one called that,
// unless it's saved already; added says whether it was. It returns
// ErrNotFound if there's no such story in the account's feeds.
func (s *Store) SaveStory(ctx context.Context, itemID int64, folder string) (added bool, err error) {
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM items i JOIN sources s ON s.id = i.source_id
		JOIN feeds f ON f.id = s.feed_id WHERE i.id = ? AND f.user_id = ?)`, itemID, s.user).Scan(&exists); err != nil {
		return false, err
	}
	if !exists {
		return false, fmt.Errorf("story %d: %w", itemID, ErrNotFound)
	}
	folderID, err := s.folderID(ctx, folder)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO saved (user_id, source_url, guid, source_name, timezone, title, link, summary, author, published_at, saved_at,
			folder_id, position)
		SELECT f.user_id, s.url, i.guid, COALESCE(NULLIF(s.title, ''), NULLIF(s.feed_title, ''), s.url), f.timezone,
		       i.title, i.link, i.summary, i.author, i.published_at, ?, ?, `+newSaved+`
		FROM items i JOIN sources s ON s.id = i.source_id JOIN feeds f ON f.id = s.feed_id
		WHERE i.id = ? AND f.user_id = ?
		ON CONFLICT (user_id, source_url, guid) DO NOTHING`,
		time.Now().Unix(), folderID, s.user, s.user, s.user, itemID, s.user)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// A SavedLink is a page to save that didn't come from a feed.
type SavedLink struct {
	Link    string
	Title   string
	Site    string // shown as its source
	Summary string
	Folder  string // its name, "" for none
}

// SaveLink saves a page, unless its link is saved already, returning the
// saved story's ID either way.
// A folder named that doesn't exist yet is made, even if the link is
// saved already.
func (s *Store) SaveLink(ctx context.Context, l SavedLink) (int64, error) {
	folder, err := s.folderID(ctx, l.Folder)
	if err != nil {
		return 0, err
	}
	now := time.Now().Unix()
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO saved (user_id, source_url, guid, source_name, timezone, title, link, summary, author, published_at, saved_at, folder_id, position)
		VALUES (?, '', ?, ?, COALESCE((SELECT timezone FROM feeds WHERE user_id = ? ORDER BY id LIMIT 1), 'UTC'),
		        ?, ?, ?, '', ?, ?, ?, `+newSaved+`)
		ON CONFLICT (user_id, source_url, guid) DO NOTHING`,
		s.user, l.Link, l.Site, s.user, l.Title, l.Link, l.Summary, now, now, folder, s.user, s.user, s.user); err != nil {
		return 0, err
	}
	var id int64
	err = s.db.QueryRowContext(ctx, `SELECT id FROM saved WHERE user_id = ? AND source_url = '' AND guid = ?`,
		s.user, l.Link).Scan(&id)
	return id, err
}

// UnsaveStory removes the saved copy of the stored story itemID, if there is one.
func (s *Store) UnsaveStory(ctx context.Context, itemID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM saved WHERE user_id = ? AND (source_url, guid) IN
		(SELECT s.url, i.guid FROM items i JOIN sources s ON s.id = i.source_id WHERE i.id = ?)`, s.user, itemID)
	return err
}

// FileStory puts the saved copy of the stored story itemID in the folder
// named ("" for the default), making the folder if there isn't one called that. It
// returns ErrNotFound if the story isn't saved.
func (s *Store) FileStory(ctx context.Context, itemID int64, folder string) error {
	id, err := s.folderID(ctx, folder)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE saved SET position = `+refiled+`, folder_id = ?
		WHERE user_id = ? AND (source_url, guid) IN
		(SELECT s.url, i.guid FROM items i JOIN sources s ON s.id = i.source_id WHERE i.id = ?)`,
		id, s.user, id, s.user, itemID)
	return affected(res, err, fmt.Sprintf("saved story %d", itemID))
}

// FileSaved puts a saved story, by its own ID, in the folder named ("" for
// the default), making the folder if there isn't one called that. It returns
// ErrNotFound if there's no such saved story.
func (s *Store) FileSaved(ctx context.Context, id int64, folder string) error {
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM saved WHERE id = ? AND user_id = ?)`,
		id, s.user).Scan(&exists); err != nil {
		return err
	} else if !exists {
		return fmt.Errorf("saved story %d: %w", id, ErrNotFound)
	}
	folderID, err := s.folderID(ctx, folder)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE saved SET position = `+refiled+`, folder_id = ? WHERE id = ? AND user_id = ?`,
		folderID, s.user, folderID, id, s.user)
	return err
}

// refiled is the SQL for a saved story's position as it's filed in a folder
// (bound as ?, then the account as ?): first there if it's moving to it,
// where it was if it's in it already.
const refiled = `CASE WHEN folder_id IS ? THEN position ELSE ` + topSaved + ` END`

// MoveSaved puts a saved story into a folder, just before the saved story
// beforeID, or after the folder's other stories if beforeID is zero.
// beforeID must already be in that folder. It returns ErrNotFound if
// there's no such story or folder.
func (s *Store) MoveSaved(ctx context.Context, id, folderID, beforeID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM saved WHERE id = ? AND user_id = ?)`,
		id, s.user).Scan(&exists); err != nil {
		return err
	} else if !exists {
		return fmt.Errorf("saved story %d: %w", id, ErrNotFound)
	}
	// The default folder's stories have no folder_id, here 0.
	var isDefault bool
	err = tx.QueryRowContext(ctx, `SELECT is_default FROM folders WHERE id = ? AND user_id = ?`,
		folderID, s.user).Scan(&isDefault)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("folder %d: %w", folderID, ErrNotFound)
	} else if err != nil {
		return err
	}
	if isDefault {
		folderID = 0
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(folder_id, 0) FROM saved
		WHERE user_id = ? ORDER BY position, id DESC`, s.user)
	if err != nil {
		return err
	}
	type placed struct{ id, folder int64 }
	var order []placed
	for rows.Next() {
		var p placed
		if err := rows.Scan(&p.id, &p.folder); err != nil {
			rows.Close()
			return err
		}
		if p.id != id {
			order = append(order, p)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	// Positions only matter within a folder, so going after the folder's
	// last story (or anywhere, if it has none) is the same as the end.
	at := len(order)
	for i, p := range order {
		if beforeID != 0 && p.id == beforeID {
			if p.folder != folderID {
				return fmt.Errorf("saved story %d isn't in folder %d: %w", beforeID, folderID, ErrNotFound)
			}
			at = i
			break
		}
	}
	if beforeID != 0 && at == len(order) {
		return fmt.Errorf("saved story %d: %w", beforeID, ErrNotFound)
	}
	order = slices.Insert(order, at, placed{id, folderID})

	if _, err := tx.ExecContext(ctx, `UPDATE saved SET folder_id = NULLIF(?, 0) WHERE id = ?`, folderID, id); err != nil {
		return err
	}
	for i, p := range order {
		if _, err := tx.ExecContext(ctx, `UPDATE saved SET position = ? WHERE id = ?`, i+1, p.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// affected turns an update that changed no rows into ErrNotFound for what.
func affected(res sql.Result, err error, what string) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fmt.Errorf("%s: %w", what, ErrNotFound)
	}
	return nil
}

// folderID returns the ID to file a story under for the folder named,
// ignoring case, making it if there isn't one: nil for "" or the default.
func (s *Store) folderID(ctx context.Context, name string) (any, error) {
	if name == "" {
		return nil, nil
	}
	f, err := s.MakeFolder(ctx, name)
	if err != nil || f.Default {
		return nil, err
	}
	return f.ID, nil
}

// MakeFolder makes a folder, last in order, or returns the one with that
// name already, ignoring case.
func (s *Store) MakeFolder(ctx context.Context, name string) (Folder, error) {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO folders (user_id, name, created_at, position)
		VALUES (?, ?, ?, 1 + (SELECT COALESCE(MAX(position), 0) FROM folders WHERE user_id = ?))
		ON CONFLICT DO NOTHING`, s.user, name, time.Now().Unix(), s.user); err != nil {
		return Folder{}, err
	}
	f := Folder{}
	err := s.db.QueryRowContext(ctx, `SELECT id, name, is_default FROM folders WHERE user_id = ? AND name = ? COLLATE NOCASE`,
		s.user, name).Scan(&f.ID, &f.Name, &f.Default)
	return f, err
}

// ListFolders returns the account's folders, in their order.
func (s *Store) ListFolders(ctx context.Context) ([]Folder, error) {
	return listFolders(ctx, s.db, s.user)
}

func listFolders(ctx context.Context, q querier, user int64) ([]Folder, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, name, is_default FROM folders WHERE user_id = ?
		ORDER BY position, id`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Folder
	for rows.Next() {
		var f Folder
		if err := rows.Scan(&f.ID, &f.Name, &f.Default); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// MoveFolder moves a folder one place up or down in the order. It returns
// ErrNotFound if there's no such folder.
func (s *Store) MoveFolder(ctx context.Context, id int64, up bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	folders, err := listFolders(ctx, tx, s.user)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(folders, func(f Folder) bool { return f.ID == id })
	if i < 0 {
		return fmt.Errorf("folder %d: %w", id, ErrNotFound)
	}
	j := i + 1
	if up {
		j = i - 1
	}
	if j < 0 || j >= len(folders) {
		return nil
	}
	folders[i], folders[j] = folders[j], folders[i]
	// Renumber them all, which also tidies up gaps left by deletions.
	for n, f := range folders {
		if _, err := tx.ExecContext(ctx, `UPDATE folders SET position = ? WHERE id = ?`, n, f.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// FolderNames returns the names of the account's folders, in their order.
func (s *Store) FolderNames(ctx context.Context) ([]string, error) {
	folders, err := s.ListFolders(ctx)
	names := make([]string, len(folders))
	for i, f := range folders {
		names[i] = f.Name
	}
	return names, err
}

// RenameFolder renames a folder. It returns ErrExists if another folder has
// the name, ignoring case, and ErrNotFound if there's no such folder.
func (s *Store) RenameFolder(ctx context.Context, id int64, name string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE folders SET name = ? WHERE id = ? AND user_id = ?`, name, id, s.user)
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return fmt.Errorf("folder %q: %w", name, ErrExists)
	}
	return affected(res, err, fmt.Sprintf("folder %d", id))
}

// DeleteFolder deletes a folder, putting its stories in the default one. It
// returns ErrNotFound if there's no such folder, or it's the default.
func (s *Store) DeleteFolder(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM folders WHERE id = ? AND user_id = ? AND NOT is_default`, id, s.user)
	return affected(res, err, fmt.Sprintf("folder %d", id))
}

// RemoveSaved removes a saved story by its own ID.
func (s *Store) RemoveSaved(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM saved WHERE id = ? AND user_id = ?`, id, s.user)
	return err
}

// ListSaved returns the account's saved stories, in their order.
func (s *Store) ListSaved(ctx context.Context) ([]SavedStory, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT v.id, v.source_name, v.timezone, v.title, v.link, v.summary, v.author, v.published_at, v.saved_at,
		       COALESCE(f.name, `+defaultName+`)
		FROM saved v LEFT JOIN folders f ON f.id = v.folder_id
		WHERE v.user_id = ? ORDER BY v.position, v.id DESC`, s.user, s.user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SavedStory
	for rows.Next() {
		var st SavedStory
		var pub, saved int64
		if err := rows.Scan(&st.ID, &st.SourceName, &st.Timezone, &st.Title,
			&st.Link, &st.Summary, &st.Author, &pub, &saved, &st.Folder); err != nil {
			return nil, err
		}
		st.PublishedAt, st.SavedAt = time.Unix(pub, 0), time.Unix(saved, 0)
		out = append(out, st)
	}
	return out, rows.Err()
}

// SavedItems returns which of the feed's stored stories are saved, by ID,
// with the name of the folder each is in.
func (s *Store) SavedItems(ctx context.Context, feedID int64) (map[int64]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT i.id, COALESCE(f.name, `+defaultName+`) FROM saved v
		JOIN sources s ON s.url = v.source_url AND s.feed_id = ?
		JOIN items i ON i.source_id = s.id AND i.guid = v.guid
		LEFT JOIN folders f ON f.id = v.folder_id
		WHERE v.user_id = ?`, s.user, feedID, s.user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var folder string
		if err := rows.Scan(&id, &folder); err != nil {
			return nil, err
		}
		out[id] = folder
	}
	return out, rows.Err()
}
