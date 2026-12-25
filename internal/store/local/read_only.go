package local

import (
	"context"
	"crypto/sha256"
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

	"xraykeeper/internal/model"
)

// OpenReadOnly opens existing state without creation or schema migration.
func OpenReadOnly(ctx context.Context, dataDir string) (*Store, error) {
	path, err := filepath.Abs(filepath.Join(dataDir, "xraykeeper.db"))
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
	s := &Store{db: db}
	if err := s.checkSchema(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	// The migration adds this column last.
	hasCountry, err := s.hasColumn(ctx, "servers", "country_manual")
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	s.noCountry = !hasCountry
	return s, nil
}

// InventorySummary does not select credentials or user identities.
func (s *Store) InventorySummary(ctx context.Context) (servers, enabled, users int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(enabled=1),0),
		(SELECT COUNT(DISTINCT username) FROM users) FROM servers`).Scan(&servers, &enabled, &users)
	return
}

// ListServerInventory projects only non-credential columns and supports keyset paging.
func (s *Store) ListServerInventory(ctx context.Context, after int64, limit int) ([]model.Server, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,role,enabled,primary_profile,enabled_profiles,xray_version,proxy_preset,`+s.countryColumns()+`
		FROM servers WHERE id>? ORDER BY id LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]model.Server, 0)
	for rows.Next() {
		var srv model.Server
		var enabled int
		if err := rows.Scan(&srv.ID, &srv.Name, &srv.Role, &enabled, &srv.PrimaryProfile, &srv.EnabledProfiles, &srv.XrayVersion, &srv.ProxyPreset, &srv.Country, &srv.CountryManual); err != nil {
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
		reality_server_name,primary_profile,enabled_profiles,vless_client_encryption,`+s.countryColumns()+` FROM servers WHERE id=?`, id).Scan(
		&srv.ID, &srv.Name, &srv.Role, &srv.Host, &srv.Domain, &enabled, &srv.RealityPublicKey, &srv.RealityShortIDs,
		&srv.RealityServerName, &srv.PrimaryProfile, &srv.EnabledProfiles, &srv.VLESSClientEncryption, &srv.Country, &srv.CountryManual)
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
	source, err := filepath.Abs(filepath.Join(dataDir, "xraykeeper.db"))
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(source); err != nil {
		return nil, fmt.Errorf("no local state database at %s; --dry-run does not create it: %w", source, err)
	}
	tmp, cleanup, err := newSnapshotDir()
	if err != nil {
		return nil, err
	}
	st, err := openSnapshot(ctx, source, tmp)
	if err != nil {
		cleanup()
		return nil, err
	}
	st.cleanup = cleanup
	return st, nil
}

// snapshots lists the snapshot directories of this process, so RemoveSnapshots can
// remove them when the process is interrupted, also while a snapshot is being made.
var snapshots = struct {
	sync.Mutex
	dirs map[string]bool
}{dirs: map[string]bool{}}

// newSnapshotDir creates and registers a snapshot directory under one lock, so a signal
// never finds one that exists but is not registered, or one half removed.
func newSnapshotDir() (string, func(), error) {
	snapshots.Lock()
	defer snapshots.Unlock()
	dir, err := os.MkdirTemp("", "xraykeeper-dry-run-")
	if err != nil {
		return "", nil, err
	}
	snapshots.dirs[dir] = true
	return dir, sync.OnceFunc(func() {
		snapshots.Lock()
		defer snapshots.Unlock()
		removeAll(dir)
		delete(snapshots.dirs, dir)
	}), nil
}

// RemoveSnapshots removes every snapshot directory this process still has. It is meant
// for a signal handler right before the process exits.
func RemoveSnapshots() {
	snapshots.Lock()
	defer snapshots.Unlock()
	for dir := range snapshots.dirs {
		removeAll(dir)
		delete(snapshots.dirs, dir)
	}
}

// removeAll retries once: SQLite may add a file while the directory is removed.
func removeAll(dir string) {
	if os.RemoveAll(dir) != nil {
		_ = os.RemoveAll(dir)
	}
}

func openSnapshot(ctx context.Context, source, tmp string) (*Store, error) {
	if err := snapshotDatabase(ctx, source, filepath.Join(tmp, "xraykeeper.db")); err != nil {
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

// ErrWorkspaceBusy reports that the workspace changed during every snapshot attempt.
var ErrWorkspaceBusy = errors.New("the workspace kept changing while it was copied; retry the dry run")

// snapshotFiles are the files that hold the database: the main file, the write-ahead
// log and a rollback journal left by a crash. The -shm index is rebuilt from the log.
var snapshotFiles = []string{"", "-wal", "-journal"}

// snapshotAttempts bounds the copies made while a writer keeps committing.
const snapshotAttempts = 10

// afterCopy runs between the copy and the second look at the source; tests only.
var afterCopy = func() {}

// snapshotDatabase copies the database files of source to target without opening the
// source, so nothing appears or changes next to it: SQLite would create or update the
// -shm and -wal files even for a read-only connection. A writer may commit during the
// copy, so the copy is kept only when every file has the same content before the copy,
// in the copy and after it; the copy then recovers its log when it is opened. A
// workspace that changes during every attempt is reported busy rather than opened.
func snapshotDatabase(ctx context.Context, source, target string) error {
	for attempt := 0; attempt < snapshotAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		before, err := fileStates(source)
		if err != nil {
			return err
		}
		copied, err := copyFiles(source, target, before)
		if err != nil {
			removeFiles(target)
			return err
		}
		afterCopy()
		after, err := fileStates(source)
		if err != nil {
			removeFiles(target)
			return err
		}
		if sameStates(before, after) && sameStates(before, copied) {
			return nil
		}
		removeFiles(target)
		if attempt == snapshotAttempts-1 {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 50 * time.Millisecond):
		}
	}
	return ErrWorkspaceBusy
}

type fileState struct {
	exists bool
	size   int64
	sum    [sha256.Size]byte
}

// fileStates records the size and content hash of each database file.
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
		h := sha256.New()
		n, err := io.Copy(h, f)
		_ = f.Close()
		if err != nil {
			return nil, err
		}
		states[i] = fileState{exists: true, size: n}
		copy(states[i].sum[:], h.Sum(nil))
	}
	return states, nil
}

func sameStates(a, b []fileState) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// copyFiles copies the files that existed before and returns the state of what it copied.
func copyFiles(source, target string, states []fileState) ([]fileState, error) {
	copied := make([]fileState, len(snapshotFiles))
	for i, suffix := range snapshotFiles {
		if !states[i].exists {
			continue
		}
		state, err := copyFile(source+suffix, target+suffix)
		if errors.Is(err, os.ErrNotExist) {
			// The writer removed its log meanwhile; the comparison retries.
			continue
		}
		if err != nil {
			return nil, err
		}
		copied[i] = state
	}
	return copied, nil
}

func copyFile(from, to string) (fileState, error) {
	in, err := os.Open(from)
	if err != nil {
		return fileState{}, err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fileState{}, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), in)
	if e := out.Close(); err == nil {
		err = e
	}
	state := fileState{exists: true, size: n}
	copy(state.sum[:], h.Sum(nil))
	return state, err
}

func removeFiles(target string) {
	for _, suffix := range append(snapshotFiles, "-shm") {
		_ = os.Remove(target + suffix)
	}
}

// IsReadOnlyError reports whether err comes from a write to a store opened read-only.
func IsReadOnlyError(err error) bool {
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) && sqliteErr.Code()&0xff == sqlite3.SQLITE_READONLY {
		return true
	}
	return err != nil && strings.Contains(err.Error(), "readonly database")
}
