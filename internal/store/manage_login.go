package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Management's login: the password's hash, and the browsers signed in with
// it. Hashing the password and making tokens is left to management; the
// store only keeps what it's given.

// PasswordHash returns the password's hash, or nil if no password is set.
func (s *Store) PasswordHash(ctx context.Context) ([]byte, error) {
	var hash string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'password_hash'`).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) || hash == "" {
		return nil, nil
	}
	return []byte(hash), err
}

// SetPassword saves the password's hash and signs out every browser.
func (s *Store) SetPassword(ctx context.Context, hash []byte) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('password_hash', ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, string(hash)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions`); err != nil {
		return err
	}
	return tx.Commit()
}

// AddSession records a signed-in browser by its token's hash.
func (s *Store) AddSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (token_hash, created_at) VALUES (?, ?)`,
		tokenHash, time.Now().Unix())
	return err
}

// HasSession reports whether a browser with the token's hash is signed in.
func (s *Store) HasSession(ctx context.Context, tokenHash string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE token_hash = ?`, tokenHash).Scan(&n)
	return n > 0, err
}

// DeleteSession signs out the browser with the token's hash.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}
