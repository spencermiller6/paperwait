package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Management's accounts: who can log in, by email and a password's hash
// (and a TOTP secret, with two-factor login), and the browsers signed in to
// each. Hashing passwords and making tokens is
// left to management; the store only keeps what it's given. These work on
// the whole store, whichever account's part they're called on.

// An Account is someone who can log in, and whose feeds and settings are
// their own.
type Account struct {
	ID          int64
	Email       string
	HasPassword bool // false until one is set; it can't log in without one
	TwoFactor   bool // whether logging in also needs a code
	Suspended   bool // its feeds aren't fetched, and it can only get its backups
	CreatedAt   time.Time
}

const accountCols = `id, email, password_hash != '', totp_secret != '', suspended, created_at`

func scanAccount(sc interface{ Scan(...any) error }) (Account, error) {
	var a Account
	var created int64
	err := sc.Scan(&a.ID, &a.Email, &a.HasPassword, &a.TwoFactor, &a.Suspended, &created)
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
	err := row.Scan(&a.ID, &a.Email, &a.HasPassword, &a.TwoFactor, &a.Suspended, &created, &hash)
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
// browsers, all but the one whose token's hash is keep, if any, along with
// any logins waiting for a code.
func (s *Store) SetPassword(ctx context.Context, id int64, hash []byte, keep string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := setPassword(ctx, tx, id, hash, keep); err != nil {
		return err
	}
	return tx.Commit()
}

// setPassword is SetPassword in tx. It also drops the account's password
// link, if it has one, as the password it was for is set.
func setPassword(ctx context.Context, tx *sql.Tx, id int64, hash []byte, keep string) error {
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
	for _, table := range []string{"pending_logins", "password_links"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE user_id = ?`, id); err != nil {
			return err
		}
	}
	return nil
}

// AddPasswordLink records a password link for the account, by its token's
// hash, replacing any it had, unless it has one made after since: then it
// adds none and returns false.
func (s *Store) AddPasswordLink(ctx context.Context, account int64, tokenHash string, since time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO password_links (user_id, token_hash, created_at) VALUES (?, ?, ?)
		ON CONFLICT (user_id) DO UPDATE SET token_hash = excluded.token_hash, created_at = excluded.created_at
		WHERE password_links.created_at <= ?`, account, tokenHash, time.Now().Unix(), since.Unix())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// UsePasswordLink sets the password of the account whose link has the
// token's hash, if it was made after since, signing out all its browsers,
// and returns the account, or zero if there's no such link. The link is
// used up, and older ones are deleted.
func (s *Store) UsePasswordLink(ctx context.Context, tokenHash string, since time.Time, hash []byte) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM password_links WHERE created_at <= ?`, since.Unix()); err != nil {
		return 0, err
	}
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT user_id FROM password_links WHERE token_hash = ?`, tokenHash).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, tx.Commit()
	} else if err != nil {
		return 0, err
	}
	if err := setPassword(ctx, tx, id, hash, ""); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// PasswordLinkValid reports whether there's a password link with the
// token's hash made after since.
func (s *Store) PasswordLinkValid(ctx context.Context, tokenHash string, since time.Time) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM password_links WHERE token_hash = ? AND created_at > ?`,
		tokenHash, since.Unix()).Scan(&n)
	return n > 0, err
}

// SetEmail changes the email the account logs in with, dropping its password
// link, if it has one, as that went to the old email. Another account with
// the email, ignoring case, fails with ErrExists.
func (s *Store) SetEmail(ctx context.Context, id int64, email string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE users SET email = ? WHERE id = ?`, email, id)
	if err != nil {
		return accountErr(err, email)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("account %d: %w", id, ErrNotFound)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM password_links WHERE user_id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// SetSuspended suspends the account, or resumes it. Nobody is signed out.
func (s *Store) SetSuspended(ctx context.Context, id int64, suspended bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET suspended = ? WHERE id = ?`, suspended, id)
	if err != nil {
		return err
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
// signed in to, or zero if it isn't, and whether it's suspended.
func (s *Store) SessionAccount(ctx context.Context, tokenHash string) (id int64, suspended bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT s.user_id, u.suspended FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ?`, tokenHash).Scan(&id, &suspended)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return id, suspended, err
}

// DeleteSession signs out the browser with the token's hash.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// TOTPSecret returns the account's TOTP secret, empty without two-factor
// login, and the time step of the last code it used.
func (s *Store) TOTPSecret(ctx context.Context, id int64) (secret string, step int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT totp_secret, totp_step FROM users WHERE id = ?`, id).Scan(&secret, &step)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, fmt.Errorf("account %d: %w", id, ErrNotFound)
	}
	return secret, step, err
}

// SetTOTPSecret turns on two-factor login with the secret, whose code at
// step has just been used, and the hashes of its backup codes, signing out
// the account's browsers but the one whose token's hash is keep. An empty
// secret turns it off, deleting the backup codes.
func (s *Store) SetTOTPSecret(ctx context.Context, id int64, secret string, step int64, backups []string, keep string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE users SET totp_secret = ?, totp_step = ? WHERE id = ?`, secret, step, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("account %d: %w", id, ErrNotFound)
	}
	if err := replaceCodes(ctx, tx, "backup_codes", "user_id", id, backups); err != nil {
		return err
	}
	if secret != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND token_hash != ?`, id, keep); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UseTOTPStep records that the account used its code at step, reporting
// false if it had used that one or a later one already.
func (s *Store) UseTOTPStep(ctx context.Context, id, step int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET totp_step = ? WHERE id = ? AND totp_step < ?`, step, id, step)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// AddPendingLogin records a browser that gave the account's password and
// still has to give a code, by its token's hash.
func (s *Store) AddPendingLogin(ctx context.Context, account int64, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO pending_logins (token_hash, user_id, created_at) VALUES (?, ?, ?)`,
		tokenHash, account, time.Now().Unix())
	return err
}

// PendingLogin returns the account the browser with the token's hash is
// logging in to, if it started after since, or zero. Older ones are deleted.
func (s *Store) PendingLogin(ctx context.Context, tokenHash string, since time.Time) (int64, error) {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM pending_logins WHERE created_at <= ?`, since.Unix()); err != nil {
		return 0, err
	}
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT user_id FROM pending_logins WHERE token_hash = ?`, tokenHash).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// TryPendingLogin counts a try at a code for the pending login, returning
// how many it has left of max, or false if it has had them all already.
func (s *Store) TryPendingLogin(ctx context.Context, tokenHash string, max int) (left int, ok bool, err error) {
	var attempts int
	err = s.db.QueryRowContext(ctx, `UPDATE pending_logins SET attempts = attempts + 1 WHERE token_hash = ? AND attempts < ?
		RETURNING attempts`, tokenHash, max).Scan(&attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return max - attempts, err == nil, err
}

// DeletePendingLogin forgets the pending login.
func (s *Store) DeletePendingLogin(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM pending_logins WHERE token_hash = ?`, tokenHash)
	return err
}

// replaceCodes replaces the backup codes of the account or admin id, in
// table by column, with hashes.
func replaceCodes(ctx context.Context, tx *sql.Tx, table, column string, id int64, hashes []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE `+column+` = ?`, id); err != nil {
		return err
	}
	for _, h := range hashes {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO `+table+` (`+column+`, code_hash) VALUES (?, ?)`, id, h); err != nil {
			return err
		}
	}
	return nil
}

// SetBackupCodes replaces the account's backup codes with the hashes.
func (s *Store) SetBackupCodes(ctx context.Context, id int64, hashes []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := replaceCodes(ctx, tx, "backup_codes", "user_id", id, hashes); err != nil {
		return err
	}
	return tx.Commit()
}

// UseBackupCode deletes the account's backup code with the hash, reporting
// whether it had one.
func (s *Store) UseBackupCode(ctx context.Context, id int64, hash string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM backup_codes WHERE user_id = ? AND code_hash = ?`, id, hash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// BackupCodesLeft counts the account's unused backup codes.
func (s *Store) BackupCodesLeft(ctx context.Context, id int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM backup_codes WHERE user_id = ?`, id).Scan(&n)
	return n, err
}
