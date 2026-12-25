package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// liveWorkspace returns a data dir held open by a writer, with a log and a table the
// test can write to.
func liveWorkspace(t *testing.T) (string, *Store) {
	t.Helper()
	dir := t.TempDir()
	writer, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	if _, err := writer.db.Exec("CREATE TABLE snapshot_probe(n INTEGER)"); err != nil {
		t.Fatal(err)
	}
	return dir, writer
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}

func TestSnapshotCopiesAgainWhenTheWorkspaceChangesDuringTheCopy(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir, writer := liveWorkspace(t)
	writes := 0
	afterCopy = func() {
		if writes < 2 {
			writes++
			if _, err := writer.db.Exec("INSERT INTO snapshot_probe VALUES (?)", writes); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(func() { afterCopy = func() {} })
	st, err := OpenForDryRun(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var rows int
	if err := st.db.QueryRow("SELECT COUNT(*) FROM snapshot_probe").Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("snapshot rows = %d, %v; want the two commits made during earlier copies", rows, err)
	}
}

func TestSnapshotOfAWorkspaceThatNeverSettlesIsRefused(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	dir, writer := liveWorkspace(t)
	afterCopy = func() {
		if _, err := writer.db.Exec("INSERT INTO snapshot_probe VALUES (1)"); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterCopy = func() {} })
	before := strings.Join(entries(t, dir), " ")
	if _, err := OpenForDryRun(context.Background(), dir); !errors.Is(err, ErrWorkspaceBusy) {
		t.Fatalf("expected a busy workspace, got %v", err)
	}
	// The source is never opened, so no SQLite file appears next to it.
	if after := strings.Join(entries(t, dir), " "); after != before {
		t.Fatalf("workspace files %q, want %q", after, before)
	}
	if left := entries(t, scratch); len(left) != 0 {
		t.Fatalf("snapshot left %v", left)
	}
}

func TestRemoveSnapshotsRemovesOpenSnapshots(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	dir, _ := liveWorkspace(t)
	st, err := OpenForDryRun(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if len(entries(t, scratch)) != 1 {
		t.Fatal("no snapshot directory")
	}
	RemoveSnapshots()
	if left := entries(t, scratch); len(left) != 0 {
		t.Fatalf("snapshot left %v", left)
	}
	if _, err := os.Stat(filepath.Join(dir, "xraykeeper.db")); err != nil {
		t.Fatalf("removed the workspace: %v", err)
	}
}

// A change that keeps the size, the mtime and the header of the log, as a commit into
// a reused log can within one clock tick, still makes the copy start again.
func TestSnapshotNoticesAChangeOfTheSameSizeAndTime(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir, writer := liveWorkspace(t)
	if _, err := writer.db.Exec("INSERT INTO snapshot_probe VALUES (7)"); err != nil {
		t.Fatal(err)
	}
	wal := filepath.Join(dir, "xraykeeper.db-wal")
	flip := func() {
		info, err := os.Stat(wal)
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(wal, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 1)
		at := info.Size() - 1
		if _, err := f.ReadAt(b, at); err != nil {
			t.Fatal(err)
		}
		b[0] ^= 0xff
		if _, err := f.WriteAt(b, at); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		if err := os.Chtimes(wal, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	afterCopy = func() {
		calls++
		if calls <= 2 {
			flip() // changed after the first copy, restored after the second
		}
	}
	t.Cleanup(func() { afterCopy = func() {} })
	st, err := OpenForDryRun(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if calls != 3 {
		t.Fatalf("copies made: %d, want 3", calls)
	}
	var n int
	if err := st.db.QueryRow("SELECT n FROM snapshot_probe").Scan(&n); err != nil || n != 7 {
		t.Fatalf("snapshot row = %d, %v", n, err)
	}
}
