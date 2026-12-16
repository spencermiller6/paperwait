package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Management's admins: who can log in to the admin site, by a name, a
// password's hash and a TOTP secret, and the browsers signed in there. They
// aren't accounts, and have no feeds or settings. These work on the whole
// store, whichever account's part they're called on.

// An Admin can log in to the admin site.
type Admin struct {
	ID        int64
	Name      string
	CreatedAt time.Time
}

// AddAdmin adds an admin with the name, password hash, TOTP secret, whose
// code at step has just been used, and the hashes of its backup codes.
// Another admin with the name, ignoring case, fails with ErrExists.
func (s *Store) AddAdmin(ctx context.Context, name string, hash []byte, secret string, step int64, backups []string) (Admin, error) {
	now := time.Now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Admin{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO admins (name, password_hash, totp_secret, totp_step, created_at)
		VALUES (?, ?, ?, ?, ?)`, name, string(hash), secret, step, now.Unix())
	if err != nil {
		return Admin{}, adminErr(err, name)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Admin{}, err
	}
	if err := replaceCodes(ctx, tx, "admin_backup_codes", "admin_id", id, backups); err != nil {
		return Admin{}, err
	}
	return Admin{ID: id, Name: name, CreatedAt: time.Unix(now.Unix(), 0)}, tx.Commit()
}

func adminErr(err error, name string) error {
	if err != nil && errors.Is(accountErr(err, name), ErrExists) {
		return fmt.Errorf("admin %q: %w", name, ErrExists)
	}
	return err
}

// ListAdmins returns every admin, by name.
func (s *Store) ListAdmins(ctx context.Context) ([]Admin, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, created_at FROM admins ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Admin
	for rows.Next() {
		var a Admin
		var created int64
		if err := rows.Scan(&a.ID, &a.Name, &created); err != nil {
			return nil, err
		}
		a.CreatedAt = time.Unix(created, 0)
		out = append(out, a)
	}
	return out, rows.Err()
}

// FindAdmin returns the admin with the name, ignoring case, with its
// password's hash, its TOTP secret and the time step of the last code it used.
func (s *Store) FindAdmin(ctx context.Context, name string) (a Admin, hash []byte, secret string, step int64, err error) {
	var h string
	var created int64
	err = s.db.QueryRowContext(ctx, `SELECT id, name, created_at, password_hash, totp_secret, totp_step FROM admins
		WHERE name = ? COLLATE NOCASE`, name).Scan(&a.ID, &a.Name, &created, &h, &secret, &step)
	if errors.Is(err, sql.ErrNoRows) {
		return Admin{}, nil, "", 0, fmt.Errorf("admin %q: %w", name, ErrNotFound)
	}
	a.CreatedAt = time.Unix(created, 0)
	return a, []byte(h), secret, step, err
}

// GetAdmin returns the admin with the ID.
func (s *Store) GetAdmin(ctx context.Context, id int64) (Admin, error) {
	var a Admin
	var created int64
	err := s.db.QueryRowContext(ctx, `SELECT id, name, created_at FROM admins WHERE id = ?`, id).Scan(&a.ID, &a.Name, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Admin{}, fmt.Errorf("admin %d: %w", id, ErrNotFound)
	}
	a.CreatedAt = time.Unix(created, 0)
	return a, err
}

// SetAdminPassword saves the admin's password's hash and signs it out everywhere.
func (s *Store) SetAdminPassword(ctx context.Context, id int64, hash []byte) error {
	return s.changeAdmin(ctx, id, nil, `UPDATE admins SET password_hash = ?, wrong_codes = 0, code_after = 0 WHERE id = ?`, string(hash), id)
}

// SetAdminTOTPSecret gives the admin a new TOTP secret, whose code at step
// has just been used, and new backup codes, by their hashes, and signs it
// out everywhere.
func (s *Store) SetAdminTOTPSecret(ctx context.Context, id int64, secret string, step int64, backups []string) error {
	return s.changeAdmin(ctx, id, func(tx *sql.Tx) error {
		return replaceCodes(ctx, tx, "admin_backup_codes", "admin_id", id, backups)
	}, `UPDATE admins SET totp_secret = ?, totp_step = ?, wrong_codes = 0, code_after = 0 WHERE id = ?`, secret, step, id)
}

// SetAdminBackupCodes replaces the admin's backup codes with the hashes.
func (s *Store) SetAdminBackupCodes(ctx context.Context, id int64, hashes []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := replaceCodes(ctx, tx, "admin_backup_codes", "admin_id", id, hashes); err != nil {
		return err
	}
	return tx.Commit()
}

// UseAdminBackupCode deletes the admin's backup code with the hash,
// reporting whether it had one.
func (s *Store) UseAdminBackupCode(ctx context.Context, id int64, hash string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM admin_backup_codes WHERE admin_id = ? AND code_hash = ?`, id, hash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// AdminBackupCodesLeft counts the admin's unused backup codes.
func (s *Store) AdminBackupCodesLeft(ctx context.Context, id int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM admin_backup_codes WHERE admin_id = ?`, id).Scan(&n)
	return n, err
}

// changeAdmin runs query, with also, if any, and signs the admin out everywhere.
func (s *Store) changeAdmin(ctx context.Context, id int64, also func(*sql.Tx) error, query string, args ...any) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("admin %d: %w", id, ErrNotFound)
	}
	if also != nil {
		if err := also(tx); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM admin_sessions WHERE admin_id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// UseAdminTOTPStep records that the admin used its code at step, reporting
// false if it had used that one or a later one already.
func (s *Store) UseAdminTOTPStep(ctx context.Context, id, step int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE admins SET totp_step = ? WHERE id = ? AND totp_step < ?`, step, id, step)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// DeleteAdmin deletes the admin, signing it out.
func (s *Store) DeleteAdmin(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM admins WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("admin %d: %w", id, ErrNotFound)
	}
	return nil
}

// AddAdminSession records a browser signed in as the admin until expires,
// by its token's hash. Sessions that have ended are deleted.
func (s *Store) AddAdminSession(ctx context.Context, admin int64, tokenHash string, expires time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM admin_sessions WHERE expires_at <= ?`, time.Now().Unix()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO admin_sessions (token_hash, admin_id, expires_at) VALUES (?, ?, ?)`,
		tokenHash, admin, expires.Unix())
	return err
}

// AdminSession returns the admin the browser with the token's hash is
// signed in as, and when that ends, or zero if it isn't signed in or its
// session has ended by now.
func (s *Store) AdminSession(ctx context.Context, tokenHash string, now time.Time) (int64, time.Time, error) {
	var id, expires int64
	err := s.db.QueryRowContext(ctx, `SELECT admin_id, expires_at FROM admin_sessions WHERE token_hash = ? AND expires_at > ?`,
		tokenHash, now.Unix()).Scan(&id, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, time.Time{}, nil
	}
	return id, time.Unix(expires, 0), err
}

// DeleteAdminSession signs out the browser with the token's hash.
func (s *Store) DeleteAdminSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM admin_sessions WHERE token_hash = ?`, tokenHash)
	return err
}
