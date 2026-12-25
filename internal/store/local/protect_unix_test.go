//go:build !windows

package local

import (
	"bytes"
	"context"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func modeOf(t *testing.T, path string) fs.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func writeMode(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte("fixture"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func mkdirMode(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestNewWorkspaceIsPrivate(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "parent")
	dir := filepath.Join(parent, "data")
	store, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	addTestServer(t, store, "main", "192.0.2.1") // Writes, so the -wal and -shm files exist.
	if got := modeOf(t, dir); got != 0o700 {
		t.Errorf("workspace mode %o", got)
	}
	for _, name := range []string{"xraykeeper.db", "xraykeeper.db-wal", "xraykeeper.db-shm"} {
		if got := modeOf(t, filepath.Join(dir, name)); got != 0o600 {
			t.Errorf("%s mode %o", name, got)
		}
	}
}

func TestExistingWorkspaceBecomesPrivate(t *testing.T) {
	ctx := context.Background()
	parent := t.TempDir()
	mkdirMode(t, parent, 0o755)
	dir := filepath.Join(parent, "data")
	store, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	// A second program, such as XrayKeeper Desk, keeps the database open meanwhile.
	defer store.Close()
	addTestServer(t, store, "main", "192.0.2.1")

	outside := filepath.Join(parent, "outside")
	mkdirMode(t, outside, 0o755)
	writeMode(t, filepath.Join(outside, "file"), 0o644)
	files := []string{"secret.key", "known_hosts", "backups/xraykeeper-local-20260101T000001.tgz", "operations/journal.db", "operations/journal.key", "observations/history.db", "delivery/labels.json", "secrets/token"}
	for _, name := range files {
		mkdirMode(t, filepath.Dir(filepath.Join(dir, name)), 0o755)
		writeMode(t, filepath.Join(dir, name), 0o644)
	}
	for _, name := range []string{"xraykeeper.db", "xraykeeper.db-wal", "xraykeeper.db-shm"} {
		files = append(files, name)
		if err := os.Chmod(filepath.Join(dir, name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeMode(t, filepath.Join(dir, "notes.txt"), 0o644)
	if err := os.Symlink(filepath.Join(outside, "file"), filepath.Join(dir, "backups", "xraykeeper-local-link.tgz")); err != nil {
		t.Fatal(err)
	}
	mkdirMode(t, dir, 0o755)

	second, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	for _, name := range files {
		if got := modeOf(t, filepath.Join(dir, name)); got != 0o600 {
			t.Errorf("%s mode %o", name, got)
		}
	}
	for _, name := range []string{".", "backups", "operations", "observations", "delivery", "secrets"} {
		if got := modeOf(t, filepath.Join(dir, name)); got != 0o700 {
			t.Errorf("folder %s mode %o", name, got)
		}
	}
	for path, want := range map[string]fs.FileMode{parent: 0o755, outside: 0o755, filepath.Join(outside, "file"): 0o644, filepath.Join(dir, "notes.txt"): 0o644} {
		if got := modeOf(t, path); got != want {
			t.Errorf("%s is not ours and changed to %o", path, got)
		}
	}
	if changed, err := tightenWorkspace(dir); changed || err != nil {
		t.Errorf("a private workspace was changed again: %v", err)
	}
}

func TestProtectionStaysInsideTheWorkspace(t *testing.T) {
	ctx := context.Background()
	outside := filepath.Join(t.TempDir(), "outside")
	mkdirMode(t, outside, 0o755)
	writeMode(t, filepath.Join(outside, "xraykeeper-local-1.tgz"), 0o644)

	linked := filepath.Join(t.TempDir(), "data")
	mkdirMode(t, linked, 0o755)
	if err := os.Symlink(outside, filepath.Join(linked, "backups")); err != nil {
		t.Fatal(err)
	}
	// A folder that everyone uses, like /tmp, keeps its mode; the database in it is private.
	shared := filepath.Join(t.TempDir(), "shared")
	mkdirMode(t, shared, 0o777|fs.ModeSticky)
	// So does the home folder.
	home := t.TempDir()
	mkdirMode(t, home, 0o755)
	t.Setenv("HOME", home)
	for _, dir := range []string{linked, shared, home} {
		store, err := Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		_ = store.Close()
		if got := modeOf(t, filepath.Join(dir, "xraykeeper.db")); got != 0o600 {
			t.Errorf("database mode %o in %s", got, dir)
		}
	}
	for path, want := range map[string]fs.FileMode{outside: 0o755, filepath.Join(outside, "xraykeeper-local-1.tgz"): 0o644, linked: 0o700, shared: 0o777, home: 0o755} {
		if got := modeOf(t, path); got != want {
			t.Errorf("%s has mode %o, want %o", path, got, want)
		}
	}
}

func TestReadOnlyOpenKeepsModes(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	store, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	mkdirMode(t, dir, 0o755)
	for _, open := range []func(context.Context, string) (*Store, error){OpenReadOnly, OpenForDryRun} {
		reader, err := open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		_ = reader.Close()
	}
	if got := modeOf(t, dir); got != 0o755 {
		t.Fatalf("a read changed the workspace mode to %o", got)
	}
}

func TestWorkspaceThatCannotBeProtectedStillOpens(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	for name, chmod := range map[string]func(*os.Root, string, fs.FileMode) error{
		"another owner":      func(*os.Root, string, fs.FileMode) error { return fs.ErrPermission },
		"modes are not kept": func(*os.Root, string, fs.FileMode) error { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			log.Reset()
			unprotectedWarning = sync.Once{}
			chmodInRoot = chmod
			t.Cleanup(func() { chmodInRoot = (*os.Root).Chmod })
			dir := filepath.Join(t.TempDir(), "data")
			mkdirMode(t, dir, 0o755)
			for range 2 {
				store, err := Open(context.Background(), dir)
				if err != nil {
					t.Fatal(err)
				}
				_ = store.Close()
			}
			if got := strings.Count(log.String(), "may be able to read the workspace"); got != 1 {
				t.Fatalf("%d warnings:\n%s", got, log.String())
			}
		})
	}
}
