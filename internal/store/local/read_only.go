package local

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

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
		return nil, fmt.Errorf("no local state database at %s; --dry-run does not create it", source)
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
	st.cleanup = func() { _ = os.RemoveAll(tmp) }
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

// snapshotDatabase writes a consistent copy of source to target with VACUUM INTO.
// Without a write-ahead log, no writer holds changes outside the main file: it is read
// as immutable, which creates no -wal or -shm file next to it, and the copy is kept
// only if the file did not change meanwhile. Otherwise it is read with normal locking
// next to the writer that already keeps those files.
func snapshotDatabase(ctx context.Context, source, target string) error {
	wal := source + "-wal"
	if _, err := os.Stat(wal); errors.Is(err, os.ErrNotExist) {
		before, err := os.Stat(source)
		if err != nil {
			return err
		}
		err = vacuumInto(ctx, source, target, true)
		after, statErr := os.Stat(source)
		_, walErr := os.Stat(wal)
		if err == nil && statErr == nil && errors.Is(walErr, os.ErrNotExist) && after.Size() == before.Size() && after.ModTime().Equal(before.ModTime()) {
			return nil
		}
		_ = os.Remove(target)
	}
	return vacuumInto(ctx, source, target, false)
}

func vacuumInto(ctx context.Context, source, target string, immutable bool) error {
	u, err := url.Parse(sqliteDSN(source))
	if err != nil {
		return err
	}
	q := u.Query()
	q.Set("mode", "ro")
	if immutable {
		q.Set("immutable", "1")
	}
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
