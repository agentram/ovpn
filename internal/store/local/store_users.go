package local

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/util"
)

// execer runs statements on the database or inside a transaction.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// inTx runs fn in one transaction.
func (s *Store) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// AddUser inserts a new user record (encrypting sensitive fields) and assigns its ID.
func (s *Store) AddUser(ctx context.Context, u *model.User) error {
	return s.inTx(ctx, func(tx *sql.Tx) error { return addUser(ctx, tx, u) })
}

func addUser(ctx context.Context, db execer, u *model.User) error {
	if !u.QuotaEnabled {
		u.QuotaEnabled = true
	}
	if err := u.Validate(); err != nil {
		return err
	}
	now := util.NowUTC().Format(time.RFC3339)
	res, err := db.ExecContext(ctx, `
		INSERT INTO users (
			server_id, username, uuid, email, enabled, expiry_date, traffic_limit_byte, quota_enabled, quota_blocked, quota_blocked_at, notes, tags_csv, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, u.ServerID, u.Username, u.UUID, u.Email, boolToInt(u.Enabled), nullableTime(u.ExpiryDate), nullableInt64(u.TrafficLimitByte), boolToInt(u.QuotaEnabled), boolToInt(u.QuotaBlocked), nullableTime(u.QuotaBlockedAt), u.Notes, u.TagsCSV, now, now)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	u.ID = id
	return syncTags(ctx, db, u)
}

// addUserAsIs also adds a user without a traffic limit. addUser gives everybody one.
func addUserAsIs(ctx context.Context, db execer, u *model.User) error {
	limited := u.QuotaEnabled
	if err := addUser(ctx, db, u); err != nil || limited {
		return err
	}
	u.QuotaEnabled = false
	return updateUser(ctx, db, u)
}

// UpdateUser persists changes to an existing user record.
func (s *Store) UpdateUser(ctx context.Context, u *model.User) error {
	return s.inTx(ctx, func(tx *sql.Tx) error { return updateUser(ctx, tx, u) })
}

func updateUser(ctx context.Context, db execer, u *model.User) error {
	if err := u.Validate(); err != nil {
		return err
	}
	now := util.NowUTC().Format(time.RFC3339)
	_, err := db.ExecContext(ctx, `
		UPDATE users SET username=?, uuid=?, email=?, enabled=?, expiry_date=?, traffic_limit_byte=?, quota_enabled=?, quota_blocked=?, quota_blocked_at=?, notes=?, tags_csv=?, updated_at=?
		WHERE id=?
	`, u.Username, u.UUID, u.Email, boolToInt(u.Enabled), nullableTime(u.ExpiryDate), nullableInt64(u.TrafficLimitByte), boolToInt(u.QuotaEnabled), boolToInt(u.QuotaBlocked), nullableTime(u.QuotaBlockedAt), u.Notes, u.TagsCSV, now, u.ID)
	if err != nil {
		return err
	}
	return syncTags(ctx, db, u)
}

// DeleteUser removes a user from a server by username.
func (s *Store) DeleteUser(ctx context.Context, serverID int64, username string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE server_id=? AND username=?`, serverID, username)
	return err
}

// GetUser returns a server's user by username.
func (s *Store) GetUser(ctx context.Context, serverID int64, username string) (*model.User, error) {
	user, err := scanUser(s.db.QueryRowContext(ctx, `
		SELECT id, server_id, username, uuid, email, enabled, expiry_date, traffic_limit_byte, quota_enabled, quota_blocked, quota_blocked_at, notes, tags_csv, created_at, updated_at
		FROM users WHERE server_id=? AND username=?
	`, serverID, username))
	return user, named("user", username, err)
}

// ListUsers returns all users for a server.
func (s *Store) ListUsers(ctx context.Context, serverID int64) ([]model.User, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, server_id, username, uuid, email, enabled, expiry_date, traffic_limit_byte, quota_enabled, quota_blocked, quota_blocked_at, notes, tags_csv, created_at, updated_at
		FROM users WHERE server_id=? ORDER BY username
	`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.User
	for rows.Next() {
		u, err := scanUserRows(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// ListEnabledUsers returns the enabled users for a server.
func (s *Store) ListEnabledUsers(ctx context.Context, serverID int64) ([]model.User, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, server_id, username, uuid, email, enabled, expiry_date, traffic_limit_byte, quota_enabled, quota_blocked, quota_blocked_at, notes, tags_csv, created_at, updated_at
		FROM users WHERE server_id=? AND enabled=1 ORDER BY username
	`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.User
	for rows.Next() {
		u, err := scanUserRows(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// syncTags reconciles a user's tag rows to match the user's current tag set.
func syncTags(ctx context.Context, db execer, u *model.User) error {
	if u.ID == 0 {
		return errors.New("user ID is required")
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM user_tags WHERE user_id=?`, u.ID); err != nil {
		return err
	}
	for _, tag := range util.ParseCSV(u.TagsCSV) {
		if _, err := db.ExecContext(ctx, `INSERT INTO user_tags (user_id, tag) VALUES (?, ?)`, u.ID, tag); err != nil {
			return err
		}
	}
	return nil
}
