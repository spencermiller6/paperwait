package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Management's API tokens: the programs that may manage accounts through
// the admin API, each by a name and a hash of its token. Like admins, they
// aren't accounts. These work on the whole store, whichever account's part
// they're called on.

// An APIToken lets a program use the admin API.
type APIToken struct {
	ID        int64
	Name      string
	CreatedAt time.Time
}

// AddAPIToken adds a token with the name, by its hash. Another with the
// name, ignoring case, fails with ErrExists.
func (s *Store) AddAPIToken(ctx context.Context, name, tokenHash string) (APIToken, error) {
	now := time.Now().Unix()
	res, err := s.db.ExecContext(ctx, `INSERT INTO api_tokens (name, token_hash, created_at) VALUES (?, ?, ?)`,
		name, tokenHash, now)
	if err != nil {
		if errors.Is(accountErr(err, name), ErrExists) {
			return APIToken{}, fmt.Errorf("API token %q: %w", name, ErrExists)
		}
		return APIToken{}, err
	}
	id, err := res.LastInsertId()
	return APIToken{ID: id, Name: name, CreatedAt: time.Unix(now, 0)}, err
}

// ListAPITokens returns every API token, by name.
func (s *Store) ListAPITokens(ctx context.Context) ([]APIToken, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, created_at FROM api_tokens ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIToken
	for rows.Next() {
		var t APIToken
		var created int64
		if err := rows.Scan(&t.ID, &t.Name, &created); err != nil {
			return nil, err
		}
		t.CreatedAt = time.Unix(created, 0)
		out = append(out, t)
	}
	return out, rows.Err()
}

// FindAPIToken returns the token with the hash.
func (s *Store) FindAPIToken(ctx context.Context, tokenHash string) (APIToken, error) {
	var t APIToken
	var created int64
	err := s.db.QueryRowContext(ctx, `SELECT id, name, created_at FROM api_tokens WHERE token_hash = ?`, tokenHash).
		Scan(&t.ID, &t.Name, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return APIToken{}, fmt.Errorf("API token: %w", ErrNotFound)
	}
	t.CreatedAt = time.Unix(created, 0)
	return t, err
}

// DeleteAPIToken deletes the token with the name, ignoring case.
func (s *Store) DeleteAPIToken(ctx context.Context, name string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE name = ? COLLATE NOCASE`, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("API token %q: %w", name, ErrNotFound)
	}
	return nil
}
