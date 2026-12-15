package local

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"ovpn/internal/model"
)

// OpenReadOnly opens existing state without creation or schema migration.
func OpenReadOnly(ctx context.Context, dataDir string) (*Store, error) {
	path, err := filepath.Abs(filepath.Join(dataDir, "ovpn.db"))
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	u, err := url.Parse(sqliteDSN(path))
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("mode", "ro")
	q.Add("_pragma", "query_only(1)")
	u.RawQuery = q.Encode()
	db, err := sql.Open(sqliteDriver, u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// InventorySummary does not select credentials or user identities.
func (s *Store) InventorySummary(ctx context.Context) (servers, enabled, users int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(enabled=1),0),
		(SELECT COUNT(DISTINCT username) FROM users) FROM servers`).Scan(&servers, &enabled, &users)
	return
}

// ListServerInventory projects only non-credential columns and supports keyset paging.
func (s *Store) ListServerInventory(ctx context.Context, after int64, limit int) ([]model.Server, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,role,enabled,primary_profile,enabled_profiles,xray_version,proxy_preset
		FROM servers WHERE id>? ORDER BY id LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]model.Server, 0)
	for rows.Next() {
		var srv model.Server
		var enabled int
		if err := rows.Scan(&srv.ID, &srv.Name, &srv.Role, &enabled, &srv.PrimaryProfile, &srv.EnabledProfiles, &srv.XrayVersion, &srv.ProxyPreset); err != nil {
			return nil, err
		}
		srv.Enabled = enabled == 1
		items = append(items, srv)
	}
	return items, rows.Err()
}

// GetClientServer selects client-side settings without reading server private keys or SSH material.
func (s *Store) GetClientServer(ctx context.Context, id int64) (*model.Server, error) {
	var srv model.Server
	var enabled int
	err := s.db.QueryRowContext(ctx, `SELECT id,name,role,host,domain,enabled,reality_public_key,reality_short_ids,
		reality_server_name,primary_profile,enabled_profiles,vless_client_encryption FROM servers WHERE id=?`, id).Scan(
		&srv.ID, &srv.Name, &srv.Role, &srv.Host, &srv.Domain, &enabled, &srv.RealityPublicKey, &srv.RealityShortIDs,
		&srv.RealityServerName, &srv.PrimaryProfile, &srv.EnabledProfiles, &srv.VLESSClientEncryption)
	if err != nil {
		return nil, err
	}
	srv.Enabled = enabled == 1
	srv.VLESSClientEncryption, err = decryptSensitiveField(srv.VLESSClientEncryption)
	if err != nil {
		return nil, err
	}
	return &srv, nil
}

// OpenForDryRun opens local state for a preview without changing it. It snapshots the
// database into a private temporary directory, brings the copy's schema up to date and
// opens the copy read-only; Close removes the copy. An older workspace is previewed as
// the new version would see it, and stays as it was.
func OpenForDryRun(ctx context.Context, dataDir string) (*Store, error) {
	source, err := filepath.Abs(filepath.Join(dataDir, "ovpn.db"))
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(source); err != nil {
		return nil, fmt.Errorf("no local state database at %s; --dry-run does not create it: %w", source, err)
	}
	tmp, err := os.MkdirTemp("", "ovpn-dry-run-")
	if err != nil {
		return nil, err
	}
	st, err := openSnapshot(ctx, source, tmp)
	if err != nil {
		_ = os.RemoveAll(tmp)
		return nil, err
	}
	st.cleanup = sync.OnceFunc(func() { _ = os.RemoveAll(tmp) })
	return st, nil
}

func openSnapshot(ctx context.Context, source, tmp string) (*Store, error) {
	if err := snapshotDatabase(ctx, source, filepath.Join(tmp, "ovpn.db")); err != nil {
		return nil, fmt.Errorf("snapshot local state: %w", err)
	}
	migrated, err := Open(ctx, tmp)
	if err != nil {
		return nil, err
	}
	if err := migrated.Close(); err != nil {
		return nil, err
	}
	return OpenReadOnly(ctx, tmp)
}

// snapshotFiles are the files that hold the database: the main file, the write-ahead
// log and a rollback journal left by a crash. The -shm index is rebuilt from the log.
var snapshotFiles = []string{"", "-wal", "-journal"}

// snapshotDatabase copies the database files of source to target without opening the
// source, so nothing appears or changes next to it: SQLite would create or update the
// -shm and -wal files even for a read-only connection. A writer may commit during the
// copy, so the copy is kept only when the size, mtime and SQLite header of every file
// are the same before and after it; the copy then recovers its log when it is opened.
// If the files keep changing, the database is read through SQLite with normal locking,
// next to the writer that already keeps those files.
func snapshotDatabase(ctx context.Context, source, target string) error {
	for attempt := 0; attempt < 5; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		before, err := fileStates(source)
		if err != nil {
			return err
		}
		copyErr := copyFiles(source, target, before)
		after, err := fileStates(source)
		if err != nil {
			return err
		}
		if copyErr == nil && sameStates(before, after) {
			return nil
		}
		removeFiles(target)
		if copyErr != nil && sameStates(before, after) {
			return copyErr
		}
		time.Sleep(time.Duration(attempt+1) * 50 * time.Millisecond)
	}
	return vacuumInto(ctx, source, target)
}

type fileState struct {
	exists bool
	size   int64
	mtime  time.Time
	header string
}

// fileStates records each database file. The SQLite header changes on every commit in
// rollback mode (file change counter) and the log header on every restart of the log.
func fileStates(source string) ([]fileState, error) {
	states := make([]fileState, len(snapshotFiles))
	for i, suffix := range snapshotFiles {
		f, err := os.Open(source + suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		info, err := f.Stat()
		if err == nil {
			header := make([]byte, 100)
			n, _ := io.ReadFull(f, header)
			states[i] = fileState{exists: true, size: info.Size(), mtime: info.ModTime(), header: string(header[:n])}
		}
		_ = f.Close()
		if err != nil {
			return nil, err
		}
	}
	return states, nil
}

func sameStates(a, b []fileState) bool {
	for i := range a {
		if a[i].exists != b[i].exists || a[i].size != b[i].size || !a[i].mtime.Equal(b[i].mtime) || a[i].header != b[i].header {
			return false
		}
	}
	return true
}

func copyFiles(source, target string, states []fileState) error {
	for i, suffix := range snapshotFiles {
		if !states[i].exists {
			continue
		}
		if err := copyFile(source+suffix, target+suffix); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if e := out.Close(); err == nil {
		err = e
	}
	return err
}

func removeFiles(target string) {
	for _, suffix := range append(snapshotFiles, "-shm") {
		_ = os.Remove(target + suffix)
	}
}

func vacuumInto(ctx context.Context, source, target string) error {
	u, err := url.Parse(sqliteDSN(source))
	if err != nil {
		return err
	}
	q := u.Query()
	q.Set("mode", "ro")
	u.RawQuery = q.Encode()
	db, err := sql.Open(sqliteDriver, u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, "VACUUM INTO ?", target)
	return err
}

// IsReadOnlyError reports whether err comes from a write to a store opened read-only.
func IsReadOnlyError(err error) bool {
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) && sqliteErr.Code()&0xff == sqlite3.SQLITE_READONLY {
		return true
	}
	return err != nil && strings.Contains(err.Error(), "readonly database")
}
