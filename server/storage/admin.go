package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// Admin is a dashboard user. PasswordHash is a bcrypt digest (see
// pkg (server/auth).HashPassword); the plaintext password is never stored.
type Admin struct {
	Username     string
	PasswordHash string
	CreatedAt    int64
}

// UpsertAdmin inserts or replaces an admin row. Bootstrap uses it to create the
// initial admin; a later password reset overwrites the same row.
func (s *Store) UpsertAdmin(ctx context.Context, a Admin) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO admins (username, password_hash, created_at) VALUES (?, ?, ?)`,
		a.Username, a.PasswordHash, a.CreatedAt)
	if err != nil {
		return fmt.Errorf("upsert admin: %w", err)
	}
	return nil
}

// CreateInitialAdmin inserts the first admin only if the admins table is empty.
// It reports whether the row was created. The INSERT ... SELECT form is a single
// atomic statement, so two concurrent first-setup requests cannot both succeed.
func (s *Store) CreateInitialAdmin(ctx context.Context, a Admin) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO admins (username, password_hash, created_at)
		 SELECT ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM admins)`,
		a.Username, a.PasswordHash, a.CreatedAt)
	if err != nil {
		return false, fmt.Errorf("create initial admin: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("create initial admin rows: %w", err)
	}
	return n > 0, nil
}

// GetAdmin returns the admin named username, or ok=false if absent.
func (s *Store) GetAdmin(ctx context.Context, username string) (Admin, bool, error) {
	var a Admin
	err := s.db.QueryRowContext(ctx,
		`SELECT username, password_hash, created_at FROM admins WHERE username = ?`, username).
		Scan(&a.Username, &a.PasswordHash, &a.CreatedAt)
	if err == sql.ErrNoRows {
		return Admin{}, false, nil
	}
	if err != nil {
		return Admin{}, false, fmt.Errorf("get admin: %w", err)
	}
	return a, true, nil
}

// UpdateAdminPassword replaces an admin's password hash and reports whether the
// admin exists. It touches nothing else, so the account's creation time is kept.
func (s *Store) UpdateAdminPassword(ctx context.Context, username, passwordHash string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE admins SET password_hash = ? WHERE username = ?`, passwordHash, username)
	if err != nil {
		return false, fmt.Errorf("update admin password: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("update admin password rows: %w", err)
	}
	return n > 0, nil
}

// CountAdmins returns the number of admin rows.
func (s *Store) CountAdmins(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM admins`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count admins: %w", err)
	}
	return n, nil
}
