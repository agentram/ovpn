package local

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xraykeeper/internal/version"
)

func userVersion(t *testing.T, s *Store) int {
	t.Helper()
	var got int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestSchemaReleaseIsAVersion(t *testing.T) {
	for _, release := range []string{schemaRelease, movedSchemaRelease} {
		if err := version.Validate(release); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDatabaseOfAnEarlierReleaseGetsAVersion(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	addTestServer(t, s, "main", "192.0.2.1")
	// Earlier releases leave the number at 0 and have no meta table.
	if _, err := s.db.Exec(`DROP TABLE workspace_meta; PRAGMA user_version = 0`); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReadOnly(ctx, dir)
	if err != nil {
		t.Fatalf("an old database cannot be read: %v", err)
	}
	_ = reader.Close()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err = Open(ctx, dir); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := userVersion(t, s); got != schemaVersion {
		t.Fatalf("user_version %d", got)
	}
	if _, err := s.GetServerByName(ctx, "main"); err != nil {
		t.Fatal(err)
	}
}

func TestStampNeverLowersTheVersion(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.stampSchema(ctx, 7, "9.9.9"); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := userVersion(t, s); got != 7 {
		t.Fatalf("user_version %d", got)
	}
}

func TestNewerDatabaseIsRefused(t *testing.T) {
	ctx := context.Background()
	for name, test := range map[string]struct {
		spoil, want string
	}{
		"names the release":      {"", "needs xraykeeper 9.8.7 or later"},
		"release is not known":   {`DROP TABLE workspace_meta`, "needs a newer xraykeeper"},
		"release is not a value": {`UPDATE workspace_meta SET value='x; rm'`, "needs a newer xraykeeper"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "data")
			s, err := Open(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.stampSchema(ctx, schemaSupported+1, "9.8.7"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`DROP TABLE proxy_routes;` + test.spoil); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			for kind, open := range map[string]func(context.Context, string) (*Store, error){"write": Open, "read": OpenReadOnly, "dry run": OpenForDryRun} {
				_, err := open(ctx, dir)
				var newer *NewerWorkspaceError
				if !errors.As(err, &newer) || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "rm") {
					t.Errorf("%s: %v", kind, err)
				}
			}
			// No migration ran before the refusal.
			db, err := sql.Open(sqliteDriver, sqliteDSN(filepath.Join(dir, "xraykeeper.db")))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var tables int
			if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='proxy_routes'`).Scan(&tables); err != nil || tables != 0 {
				t.Fatalf("the refused database was changed: %d %v", tables, err)
			}
		})
	}
}

func TestConcurrentFirstOpen(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`PRAGMA user_version = 0`); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	results := make(chan error, 6)
	for range cap(results) {
		go func() {
			s, err := Open(ctx, dir)
			if err == nil {
				err = s.Close()
			}
			results <- err
		}()
	}
	for range cap(results) {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "xraykeeper.db")); err != nil {
		t.Fatal(err)
	}
}
