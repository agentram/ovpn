package local

import (
	"context"
	"database/sql"
	"path/filepath"
	"strconv"

	_ "modernc.org/sqlite"

	"ovpn/internal/util"
)

const sqliteDriver = "sqlite"
const sqliteBusyTimeoutMS = 5000

type Store struct {
	db *sql.DB
}

// Open opens (creating and migrating as needed) the local SQLite state database under dataDir.
func Open(ctx context.Context, dataDir string) (*Store, error) {
	if err := util.EnsureDir(dataDir); err != nil {
		return nil, err
	}
	dbPath, err := filepath.Abs(filepath.Join(dataDir, "ovpn.db"))
	if err != nil {
		return nil, err
	}
	db, err := sql.Open(sqliteDriver, sqliteDSN(dbPath))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying database.
func (s *Store) Close() error { return s.db.Close() }

func sqliteDSN(path string) string {
	u := util.FileURL(path)
	q := u.Query()
	q.Add("_pragma", "busy_timeout("+strconv.Itoa(sqliteBusyTimeoutMS)+")")
	// Every new connection needs this; a pragma run once during migration is lost on reconnect.
	q.Add("_pragma", "foreign_keys(1)")
	u.RawQuery = q.Encode()
	return u.String()
}
