// Package store keeps paperwait's data in one SQLite database. Each side owns
// its own tables, and its queries are in files named for it: builder_*.go
// for feeds, sources and the stories fetched into them; reader_*.go for how
// feeds are laid out and read (sections, filters, settings and
// themes). transfer.go copies and moves sources with both sides' settings,
// for management, manage_accounts.go keeps the accounts, their
// passwords, two-factor secrets and sessions, and manage_admins.go keeps the
// admins who manage them, apart from any account. Some tables still hold
// both sides' columns, such as a source's section beside its URL.
//
// Everything belongs to an account: its feeds (and with them their
// sources, sections and stories), filters, saved stories, settings and
// themes. Open gives the whole database, as the builder needs to fetch every
// feed; As gives one account's part of it, which is all the web UI and the
// CLI's feed commands ever use.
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
	return &Store{db: db, all: true}, nil
}

func (s *Store) Close() error { return s.db.Close() }
