// Package store keeps Paperwait's data in one SQLite database. Each side owns
// its own tables, and its queries are in files named for it: builder_*.go
// for feeds, sources and the stories fetched into them; reader_*.go for how
// feeds are laid out and read (sections, filters, settings, color
// themes and CSS themes). transfer.go copies and moves sources with both sides' settings,
// for management, manage_accounts.go keeps the accounts, their
// passwords, two-factor secrets, sessions and password links,
// manage_admins.go keeps the admins who manage them, apart from any account,
// and manage_api.go the tokens programs use the admin API with. Some tables still hold
// both sides' columns, such as a source's section beside its URL.
//
// Everything belongs to an account: its feeds (and with them their
// sources, sections and stories), filters, saved stories, settings,
// themes and designs. Open gives the whole database, as the builder needs to fetch every
// feed; As gives one account's part of it, which is all the web UI and the
// CLI's config commands ever use.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("already exists")
)

type Store struct {
	db   *sql.DB
	all  bool  // every account's data, as Open gives it
	user int64 // otherwise the account whose data this is; zero for none
}

// errNoAccount is a change that has to belong to an account, made without one.
var errNoAccount = errors.New("no account to keep this in")

// As is the part of the store that belongs to the account user: only its
// feeds are found, and what it adds is its own. User zero has nothing.
func (s *Store) As(user int64) *Store { return &Store{db: s.db, user: user} }

// Account is the account whose part of the store this is, or zero.
func (s *Store) Account() int64 { return s.user }

// owned is a condition true of feeds this store may see, for a query on
// feeds as f; ownedArgs are its parameters.
const owned = `(? OR f.user_id = ?)`

func (s *Store) ownedArgs() []any { return []any{s.all, s.user} }

// own returns errNoAccount unless this is one account's part of the store.
func (s *Store) own() error {
	if s.user == 0 {
		return errNoAccount
	}
	return nil
}

// Open opens (creating if needed) the database at path and applies migrations.
func Open(ctx context.Context, path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if err := ownerOnly(path); err != nil {
		return nil, err
	}
	// busy_timeout comes first, so it also covers switching to WAL.
	dsn := func(wait string) string {
		return "file:" + path + "?_pragma=busy_timeout(" + wait + ")&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)"
	}
	// Migrations run on a connection of their own, whose transactions take
	// the write lock as they begin, waiting up to a minute for it. So two
	// processes opening the database at once, such as Paperwait and the
	// admin site after a deploy, take turns, and the second finds the
	// first's migrations done.
	mdb, err := sql.Open("sqlite", dsn("60000")+"&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	mdb.SetMaxOpenConns(1)
	err = migrate(ctx, mdb)
	mdb.Close()
	if err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	db, err := sql.Open("sqlite", dsn("5000"))
	if err != nil {
		return nil, err
	}
	// One connection keeps SQLite writes serialized; never hold rows open
	// while issuing another query.
	db.SetMaxOpenConns(1)
	return &Store{db: db, all: true}, nil
}

// ownerOnly makes the database at path, creating it if needed, readable only
// by the user Paperwait runs as: it holds two-factor secrets, and source URLs
// with tokens in them. SQLite gives the files it adds beside it the same
// permissions; ones from before are changed too.
func ownerOnly(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err == nil {
		return f.Close()
	} else if !errors.Is(err, os.ErrExist) {
		return err
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if info.Mode().Perm()&0o077 == 0 {
			continue
		}
		if err := os.Chmod(p, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (s *Store) Close() error { return s.db.Close() }

// errPartBackup is a backup asked of one account's part of the store.
var errPartBackup = errors.New("only the whole database can be backed up")

// Backup writes a copy of the whole database to path, which mustn't exist
// yet, while Paperwait keeps using it: SQLite copies it as of one moment,
// so the copy is whole even mid-write. Like the database, the copy is
// readable only by its owner. If the copy fails, no file is left behind.
func (s *Store) Backup(ctx context.Context, path string) error {
	if !s.all {
		return errPartBackup
	}
	// VACUUM INTO takes an empty file, so making it first sets its
	// permissions and refuses one that's there.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	f.Close()
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		os.Remove(path)
		return fmt.Errorf("backup: %w", err)
	}
	return nil
}
