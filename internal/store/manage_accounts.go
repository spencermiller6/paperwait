package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Management's accounts: who can log in, by email and a password's hash,
// and the browsers signed in to each. Hashing passwords and making tokens is
// left to management; the store only keeps what it's given. These work on
// the whole store, whichever account's part they're called on.

// An Account is someone who can log in, and whose feeds and settings are
// their own.
type Account struct {
	ID          int64
	Email       string
	HasPassword bool // false until one is set; it can't log in without one
	CreatedAt   time.Time
}

const accountCols = `id, email, password_hash != '', created_at`

func scanAccount(sc interface{ Scan(...any) error }) (Account, error) {
	var a Account
	var created int64
	err := sc.Scan(&a.ID, &a.Email, &a.HasPassword, &created)
	a.CreatedAt = time.Unix(created, 0)
	return a, err
}

// AddAccount adds an account with the email and password hash. Another
// account with the email, ignoring case, fails with ErrExists.
func (s *Store) AddAccount(ctx context.Context, email string, hash []byte) (Account, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Account{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO users (email, password_hash, created_at) VALUES (?, ?, ?)`,
		email, string(hash), time.Now().Unix())
	if err != nil {
		return Account{}, accountErr(err, email)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Account{}, err
	}
	if err := addDefaultFolder(ctx, tx, id); err != nil {
		return Account{}, err
	}
	if err := tx.Commit(); err != nil {
		return Account{}, err
	}
	return s.GetAccount(ctx, id)
}

// accountErr turns SQLite's unique-constraint failure into ErrExists.
func accountErr(err error, email string) error {
	if strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return fmt.Errorf("account %q: %w", email, ErrExists)
	}
	return err
}

// ListAccounts returns every account, by email.
func (s *Store) ListAccounts(ctx context.Context) ([]Account, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+accountCols+` FROM users ORDER BY email COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Account
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetAccount returns the account with the ID.
func (s *Store) GetAccount(ctx context.Context, id int64) (Account, error) {
	a, err := scanAccount(s.db.QueryRowContext(ctx, `SELECT `+accountCols+` FROM users WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, fmt.Errorf("account %d: %w", id, ErrNotFound)
	}
	return a, err
}

// FindAccount returns the account with the email, ignoring case, along with
// its password's hash (nil if it has none).
func (s *Store) FindAccount(ctx context.Context, email string) (Account, []byte, error) {
	var hash string
	row := s.db.QueryRowContext(ctx, `SELECT `+accountCols+`, password_hash FROM users WHERE email = ? COLLATE NOCASE`, email)
	var a Account
	var created int64
	err := row.Scan(&a.ID, &a.Email, &a.HasPassword, &created, &hash)
	a.CreatedAt = time.Unix(created, 0)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, nil, fmt.Errorf("account %q: %w", email, ErrNotFound)
	}
	if hash == "" {
		return a, nil, err
	}
	return a, []byte(hash), err
}

// PasswordHash returns the account's password's hash, or nil if it has none.
func (s *Store) PasswordHash(ctx context.Context, id int64) ([]byte, error) {
	var hash string
	err := s.db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id = ?`, id).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("account %d: %w", id, ErrNotFound)
	}
	if hash == "" {
		return nil, err
	}
	return []byte(hash), err
}

// SetPassword saves the account's password's hash and signs out its
// browsers, all but the one whose token's hash is keep, if any.
func (s *Store) SetPassword(ctx context.Context, id int64, hash []byte, keep string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, string(hash), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("account %d: %w", id, ErrNotFound)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND token_hash != ?`, id, keep); err != nil {
		return err
	}
	return tx.Commit()
}

// SetEmail changes the email the account logs in with. Another account with
// it, ignoring case, fails with ErrExists.
func (s *Store) SetEmail(ctx context.Context, id int64, email string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET email = ? WHERE id = ?`, email, id)
	if err != nil {
		return accountErr(err, email)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("account %d: %w", id, ErrNotFound)
	}
	return nil
}

// DeleteAccount deletes the account and everything that's its own.
func (s *Store) DeleteAccount(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("account %d: %w", id, ErrNotFound)
	}
	return nil
}

// AddSession records a browser signed in to the account, by its token's hash.
func (s *Store) AddSession(ctx context.Context, account int64, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (token_hash, user_id, created_at) VALUES (?, ?, ?)`,
		tokenHash, account, time.Now().Unix())
	return err
}

// SessionAccount returns the account the browser with the token's hash is
// signed in to, or zero if it isn't.
func (s *Store) SessionAccount(ctx context.Context, tokenHash string) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT user_id FROM sessions WHERE token_hash = ?`, tokenHash).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// DeleteSession signs out the browser with the token's hash.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}
