package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Codes counts the wrong two-factor codes an account or admin was given in
// a row, and keeps when it may next be given one. A new password or TOTP
// secret starts the count again.
type Codes struct {
	db    *sql.DB
	table string
	id    int64
}

// AccountCodes counts the account's wrong codes.
func (s *Store) AccountCodes(id int64) Codes { return Codes{s.db, "users", id} }

// AdminCodes counts the admin's wrong codes.
func (s *Store) AdminCodes(id int64) Codes { return Codes{s.db, "admins", id} }

// Try counts a code as wrong before it's checked, so codes given all at once
// can't get past the limit; Clear undoes that if it's right. wait is how long
// to wait for the next code after so many wrong ones in a row. Try returns
// when that is, or false, without counting it, if this one came too early.
func (c Codes) Try(ctx context.Context, now time.Time, wait func(wrong int) time.Duration) (next time.Time, ok bool, err error) {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return time.Time{}, false, err
	}
	defer tx.Rollback()
	var wrong int
	err = tx.QueryRowContext(ctx, `UPDATE `+c.table+` SET wrong_codes = wrong_codes + 1 WHERE id = ? AND code_after <= ?
		RETURNING wrong_codes`, c.id, now.Unix()).Scan(&wrong)
	if errors.Is(err, sql.ErrNoRows) {
		var after int64
		err = tx.QueryRowContext(ctx, `SELECT code_after FROM `+c.table+` WHERE id = ?`, c.id).Scan(&after)
		return time.Unix(after, 0), false, err
	} else if err != nil {
		return time.Time{}, false, err
	}
	next = now.Add(wait(wrong))
	if _, err := tx.ExecContext(ctx, `UPDATE `+c.table+` SET code_after = ? WHERE id = ?`, next.Unix(), c.id); err != nil {
		return time.Time{}, false, err
	}
	return next, true, tx.Commit()
}

// Clear starts the count again, after a right code.
func (c Codes) Clear(ctx context.Context) error {
	_, err := c.db.ExecContext(ctx, `UPDATE `+c.table+` SET wrong_codes = 0, code_after = 0 WHERE id = ?`, c.id)
	return err
}
