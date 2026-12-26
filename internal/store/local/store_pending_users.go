package local

import (
	"context"
	"database/sql"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/util"
)

// PendingUserChange says that a server may still run an older state of one identity. The
// users table holds the wanted state; an identity without a row there is to be removed.
type PendingUserChange struct {
	ServerID              int64
	Username, UUID, Email string
	// Access is set when the identity must be added to or removed from the running Xray,
	// Quota when its traffic limit changed. The configuration and policies always follow.
	Access, Quota bool
	// CreatedAt tells this change from a later one of the same identity.
	CreatedAt string
}

// UserChanges is saved as a whole or not at all.
type UserChanges struct {
	Add, Update []*model.User
	Delete      []model.User
	Pending     []PendingUserChange
	// EnableServer is the ID of a server that is taken into use with this change.
	EnableServer int64
	// Accepted says that the operator accepted the differences of this adopted server. It counts as
	// deployed with unknown settings, so the next deploy asks it which users are over their limit.
	Accepted bool
}

// Empty reports whether there is nothing to save.
func (c UserChanges) Empty() bool {
	return len(c.Add)+len(c.Update)+len(c.Delete)+len(c.Pending) == 0 && c.EnableServer == 0
}

// SaveUserChanges writes the wanted state of users and what the servers still have to apply.
func (s *Store) SaveUserChanges(ctx context.Context, changes UserChanges) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		// Deletes go first: a new user may take over a name or an email.
		for _, u := range changes.Delete {
			if _, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id=?`, u.ID); err != nil {
				return err
			}
		}
		for _, u := range changes.Update {
			if err := updateUser(ctx, tx, u); err != nil {
				return err
			}
		}
		for _, u := range changes.Add {
			if err := addUserAsIs(ctx, tx, u); err != nil {
				return err
			}
		}
		now := util.NowUTC().Format(time.RFC3339Nano)
		for _, p := range changes.Pending {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO pending_user_changes (server_id, username, uuid, email, access, quota, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(server_id, username, uuid, email) DO UPDATE SET
					access=MAX(access, excluded.access), quota=MAX(quota, excluded.quota), created_at=excluded.created_at
			`, p.ServerID, p.Username, p.UUID, p.Email, boolToInt(p.Access), boolToInt(p.Quota), now); err != nil {
				return err
			}
		}
		if changes.EnableServer == 0 {
			return nil
		}
		stamp := util.NowUTC().Format(time.RFC3339)
		if _, err := tx.ExecContext(ctx, `UPDATE servers SET enabled=1, updated_at=? WHERE id=?`, stamp, changes.EnableServer); err != nil || !changes.Accepted {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM workspace_meta WHERE key=?`, adoptKey(changes.EnableServer)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE servers SET last_deploy_at=?, deployed_settings='' WHERE id=?`, stamp, changes.EnableServer)
		return err
	})
}

// ListPendingUserChanges returns what waits on a server, or on every server when serverID is 0.
// A read-only workspace of an older version has no such table: nothing waits there.
func (s *Store) ListPendingUserChanges(ctx context.Context, serverID int64) ([]PendingUserChange, error) {
	if exists, err := s.tableExists(ctx, "pending_user_changes"); err != nil || !exists {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT server_id, username, uuid, email, access, quota, created_at FROM pending_user_changes
		WHERE ?1=0 OR server_id=?1 ORDER BY server_id, username, created_at
	`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingUserChange
	for rows.Next() {
		var p PendingUserChange
		if err := rows.Scan(&p.ServerID, &p.Username, &p.UUID, &p.Email, &p.Access, &p.Quota, &p.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ClearPendingUserChanges forgets changes that a server has applied. A later change of the
// same identity stays.
func (s *Store) ClearPendingUserChanges(ctx context.Context, applied []PendingUserChange) error {
	if len(applied) == 0 {
		return nil
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		for _, p := range applied {
			if _, err := tx.ExecContext(ctx, `DELETE FROM pending_user_changes WHERE server_id=? AND username=? AND uuid=? AND email=? AND created_at=?`,
				p.ServerID, p.Username, p.UUID, p.Email, p.CreatedAt); err != nil {
				return err
			}
		}
		return nil
	})
}
