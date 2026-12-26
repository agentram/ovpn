package local

import (
	"context"

	"xraykeeper/internal/util"
)

// knownChangesKept bounds the table. A server is compared only with its last change.
const knownChangesKept = 5000

// AddKnownChange remembers a change of a server that this workspace made or accepted.
func (s *Store) AddKnownChange(ctx context.Context, id string) error {
	return addKnownChange(ctx, s.db, id)
}

func addKnownChange(ctx context.Context, db execer, id string) error {
	if _, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO known_changes(change_id, created_at) VALUES(?,?)`, id, util.NowUTC()); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, `DELETE FROM known_changes WHERE id <= (SELECT MAX(id) FROM known_changes) - ?`, knownChangesKept)
	return err
}

// KnowsChange reports whether this workspace made or accepted the change.
func (s *Store) KnowsChange(ctx context.Context, id string) (bool, error) {
	// A preview opens an older workspace without changing it.
	exists, err := s.tableExists(ctx, "known_changes")
	if err != nil || !exists {
		return false, err
	}
	var n int
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM known_changes WHERE change_id=?`, id).Scan(&n)
	return n > 0, err
}
