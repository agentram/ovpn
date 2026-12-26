package local

import (
	"context"
	"fmt"

	"xraykeeper/internal/model"
	"xraykeeper/internal/version"
)

// schemaVersion says which programs may write the database. SQLite keeps it as user_version;
// a program that finds a higher number than its own refuses to open the database.
//
// Do not raise it for a change that an older program can live with, such as a new table or a
// new column with a default: that would lock out an older XrayKeeper Desk for nothing. Raise it when
// an older program would damage the data or misread it. Then set schemaRelease to the release
// that brings the change, and call stampSchema before the change is made.
//
// Releases before 1.24.0 do not look at the number.
const (
	schemaVersion = 1
	schemaRelease = "1.24.0"

	// A workspace that came from a copy or from a server can be older than its servers. Releases
	// before 2.2.0 do not check that and would replace newer users and subscriptions there. Only
	// such a workspace gets this number; the others stay open to an older program.
	movedSchemaVersion = 2
	movedSchemaRelease = "2.2.0"

	// An older release drops the names of the profiles that it does not know, and its next deploy
	// would turn them off on the server. Only a workspace where such a profile is on gets this number.
	profilesSchemaVersion = 3
	profilesSchemaRelease = model.NewProfilesRelease

	// schemaSupported is the highest number that this program can use.
	schemaSupported = profilesSchemaVersion
)

// CodeWorkspaceNewer is the stable code of NewerWorkspaceError for XrayKeeper Desk.
const CodeWorkspaceNewer = "WORKSPACE_NEWER"

// NewerWorkspaceError reports a database that only a newer program may use.
type NewerWorkspaceError struct {
	// Release is the first release that can use the database, or empty when it is not known.
	Release string
}

func (e *NewerWorkspaceError) Error() string {
	needed := "a newer xraykeeper"
	if e.Release != "" {
		needed = "xraykeeper " + e.Release + " or later"
	}
	return fmt.Sprintf("a newer version of XrayKeeper changed this workspace: it needs %s, and this is %s. Update xraykeeper, or XrayKeeper Desk if you use it", needed, version.Current())
}

// Code returns the stable code of the error.
func (e *NewerWorkspaceError) Code() string { return CodeWorkspaceNewer }

// MarkMoved keeps releases before 2.2.0 away from a workspace that was restored or rebuilt.
func (s *Store) MarkMoved(ctx context.Context) error {
	return s.stampSchema(ctx, movedSchemaVersion, movedSchemaRelease)
}

// markProfiles comes before the server is saved: a mark without the profile does no harm.
func (s *Store) markProfiles(ctx context.Context, srv *model.Server) error {
	if !srv.UsesNewProfiles() {
		return nil
	}
	return s.stampSchema(ctx, profilesSchemaVersion, profilesSchemaRelease)
}

// ClosesToOlder reports whether saving this server keeps programs before model.NewProfilesRelease away
// from a workspace that they can open now.
func (s *Store) ClosesToOlder(ctx context.Context, srv model.Server) (bool, error) {
	if !srv.UsesNewProfiles() {
		return false, nil
	}
	var found int
	err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&found)
	return found < profilesSchemaVersion, err
}

// checkSchema refuses a database that only a newer program may use.
func (s *Store) checkSchema(ctx context.Context) error {
	var found int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&found); err != nil {
		return err
	}
	if found <= schemaSupported {
		return nil
	}
	refusal := &NewerWorkspaceError{}
	var release string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM workspace_meta WHERE key='min_release'`).Scan(&release); err == nil && version.Validate(release) == nil {
		refusal.Release = release
	}
	return refusal
}

// stampSchema records which programs may write the database. It never lowers the number that
// another process has set meanwhile.
func (s *Store) stampSchema(ctx context.Context, number int, release string) error {
	var found int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&found); err != nil || found >= number {
		return err
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	// The write lock comes first, so the second look is final.
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`)
		}
	}()
	if err := conn.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&found); err != nil || found >= number {
		return err
	}
	if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS workspace_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO workspace_meta (key, value) VALUES ('min_release', ?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, release); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, number)); err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, `COMMIT`)
	done = err == nil
	return err
}
