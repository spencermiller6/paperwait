package store

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"time"
)

// The reader's codes confirming the address an account's editions are
// emailed to. Confirming one makes it the account's EmailTo setting.

// EmailCodeLimits bound the codes sent to confirm an address: how long after
// one the account can be sent another, and how many it's sent in a day.
type EmailCodeLimits struct {
	Gap    time.Duration
	PerDay int
}

// AddEmailCode records a code about to be sent to address, in place of any
// before it. If that would pass the limits it records nothing, returning
// false and when another may be sent.
func (s *Store) AddEmailCode(ctx context.Context, address, code string, now time.Time, limits EmailCodeLimits) (next time.Time, ok bool, err error) {
	if err := s.own(); err != nil {
		return time.Time{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return time.Time{}, false, err
	}
	defer tx.Rollback()
	const day = 24 * time.Hour
	if _, err := tx.ExecContext(ctx, `DELETE FROM email_codes WHERE sent_at <= ?`, now.Add(-day).Unix()); err != nil {
		return time.Time{}, false, err
	}
	var n int
	var first, last int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MIN(sent_at), 0), COALESCE(MAX(sent_at), 0)
		FROM email_codes WHERE user_id = ?`, s.user).Scan(&n, &first, &last); err != nil {
		return time.Time{}, false, err
	}
	if n >= limits.PerDay {
		return time.Unix(first, 0).Add(day), false, nil
	}
	if next := time.Unix(last, 0).Add(limits.Gap); n > 0 && next.After(now) {
		return next, false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE email_codes SET open = 0 WHERE user_id = ?`, s.user); err != nil {
		return time.Time{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO email_codes (user_id, address, code, sent_at) VALUES (?, ?, ?, ?)`,
		s.user, address, code, now.Unix()); err != nil {
		return time.Time{}, false, err
	}
	return time.Time{}, true, tx.Commit()
}

// EmailToConfirm returns the address waiting for its code, sent after since
// and tried fewer than maxTries times, or "" if there's none.
func (s *Store) EmailToConfirm(ctx context.Context, since time.Time, maxTries int) (string, error) {
	var address string
	err := s.db.QueryRowContext(ctx, `SELECT address FROM email_codes WHERE user_id = ? AND open AND sent_at > ? AND tries < ?`,
		s.user, since.Unix(), maxTries).Scan(&address)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return address, err
}

// ConfirmEmail makes the address EmailToConfirm returns the one editions are
// emailed to, if code is the one sent to it, and otherwise counts a try. It
// returns the address, "" if none is waiting, and whether the code was right.
func (s *Store) ConfirmEmail(ctx context.Context, code string, since time.Time, maxTries int) (address string, ok bool, err error) {
	if err := s.own(); err != nil {
		return "", false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	var want string
	err = tx.QueryRowContext(ctx, `UPDATE email_codes SET tries = tries + 1
		WHERE user_id = ? AND open AND sent_at > ? AND tries < ? RETURNING address, code`,
		s.user, since.Unix(), maxTries).Scan(&address, &want)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	} else if err != nil {
		return "", false, err
	}
	if subtle.ConstantTimeCompare([]byte(code), []byte(want)) != 1 {
		return address, false, tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `UPDATE email_codes SET open = 0 WHERE user_id = ?`, s.user); err != nil {
		return "", false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO settings (user_id, key, value) VALUES (?, 'email_to', ?)
		ON CONFLICT (user_id, key) DO UPDATE SET value = excluded.value`, s.user, address); err != nil {
		return "", false, err
	}
	return address, true, tx.Commit()
}
