package local

import (
	"context"
	"database/sql"
	"path/filepath"
	"strconv"

	_ "modernc.org/sqlite"

	"xraykeeper/internal/util"
)

const sqliteDriver = "sqlite"
const sqliteBusyTimeoutMS = 5000

type Store struct {
	db *sql.DB
	// cleanup removes a temporary copy the store was opened from.
	cleanup func()
	// noCountry marks a read-only workspace without the country columns of servers.
	noCountry bool
}

// Open opens (creating and migrating as needed) the local SQLite state database under dataDir.
// It closes the workspace to other accounts and refuses one that only a newer program may write.
func Open(ctx context.Context, dataDir string) (*Store, error) {
	if err := util.EnsurePrivateDir(dataDir); err != nil {
		return nil, err
	}
	protectWorkspace(dataDir)
	dbPath, err := filepath.Abs(filepath.Join(dataDir, "xraykeeper.db"))
	if err != nil {
		return nil, err
	}
	createPrivate(dbPath)
	db, err := sql.Open(sqliteDriver, sqliteDSN(dbPath))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.checkSchema(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying database and removes a temporary copy it was opened from.
func (s *Store) Close() error {
	err := s.db.Close()
	s.RemoveSnapshot()
	return err
}

// RemoveSnapshot removes the temporary copy a dry-run store reads, if any. It is safe to
// call from another goroutine, for example on a signal before the process exits.
func (s *Store) RemoveSnapshot() {
	if s != nil && s.cleanup != nil {
		s.cleanup()
	}
}

func sqliteDSN(path string) string {
	u := util.FileURL(path)
	q := u.Query()
	q.Add("_pragma", "busy_timeout("+strconv.Itoa(sqliteBusyTimeoutMS)+")")
	// Every new connection needs this; a pragma run once during migration is lost on reconnect.
	q.Add("_pragma", "foreign_keys(1)")
	u.RawQuery = q.Encode()
	return u.String()
}
