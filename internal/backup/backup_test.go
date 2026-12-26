package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
)

func TestLocalBackupRestore(t *testing.T) {
	tmp, err := os.MkdirTemp("", "xraykeeper-backup-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmp)
	data := filepath.Join(tmp, "data")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "file.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	archive, sha, err := LocalBackup(data, filepath.Join(tmp, "backups"), ReasonManual)
	if err != nil {
		t.Fatal(err)
	}
	if archive == "" || sha == "" {
		t.Fatalf("empty backup outputs")
	}
	if err := os.WriteFile(filepath.Join(data, "file.txt"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := LocalRestore(data, archive); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(data, "file.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "hello" {
		t.Fatalf("unexpected restore content: %s", string(b))
	}
}

func TestBuildManifest(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 4, 5, 12, 0, 0, 0, time.UTC)
	m := BuildManifest("main", "server", "/tmp/a.tgz", "deadbeef", "/opt/xraykeeper-backups/a.tgz", "alice", now)
	if m.Version != 1 || m.ServerName != "main" || m.Type != "server" {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	raw, err := m.JSON()
	if err != nil {
		t.Fatalf("manifest json: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("manifest json invalid: %v", err)
	}
}

func TestLocalBackupExcludesNestedBackupDir(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	data := filepath.Join(tmp, "data")
	if err := os.MkdirAll(filepath.Join(data, "backups"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "file.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "backups", "old.tgz"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	archive, _, err := LocalBackup(data, filepath.Join(data, "backups"), ReasonManual)
	if err != nil {
		t.Fatal(err)
	}

	out, err := exec.Command("tar", "-tzf", archive).CombinedOutput()
	if err != nil {
		t.Fatalf("list archive contents: %v: %s", err, string(out))
	}
	listing := string(out)
	if strings.Contains(listing, "backups/") {
		t.Fatalf("backup archive should exclude nested backups dir, got listing: %s", listing)
	}
	if !strings.Contains(listing, "file.txt") {
		t.Fatalf("backup archive should contain user data file, got listing: %s", listing)
	}
}

func TestBuildRemoteScripts(t *testing.T) {
	t.Parallel()

	backup := buildRemoteBackupScript("/opt/xraykeeper-backups/main-20260405T120000.tgz")
	restore := buildRemoteRestoreScript("/opt/xraykeeper-backups/main-20260405T120000.tgz", "/opt/xraykeeper-backups/example-before-restore.tgz")

	for _, want := range []string{"xraykeeper-agent-data", "sudo cp -a", "sudo rm -rf \"$TMP/stack/logs\"", "tar -czf", "umask 077", "mv -T", "find /opt/xraykeeper-backups -maxdepth 1 -type f -name '*.tgz'"} {
		if !strings.Contains(backup, want) {
			t.Fatalf("backup script missing %q: %q", want, backup)
		}
	}
	for _, want := range []string{"sudo tar -xzf", "sudo rm -rf /opt/xraykeeper", "xraykeeper-agent-data", "sudo install -d -m 0770 -o 65532 -g 65532 /opt/xraykeeper/logs"} {
		if !strings.Contains(restore, want) {
			t.Fatalf("restore script missing %q: %q", want, restore)
		}
	}
}

func TestRemoteBackupRestoreUseRunnerAndWrapErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	cfg := ssh.Config{Host: "vpn.example.com"}
	server := model.Server{Name: "main"}
	runner := &ssh.Runner{DryRun: true}
	remotePath, err := RemoteBackup(ctx, runner, cfg, server, ReasonManual)
	if err != nil {
		t.Fatalf("remote backup: %v", err)
	}
	if !strings.HasPrefix(remotePath, "/opt/xraykeeper-backups/manual.main-") {
		t.Fatalf("unexpected remote backup path=%q", remotePath)
	}
	if err := RemoteRestore(ctx, runner, cfg, server, remotePath); err != nil {
		t.Fatalf("remote restore: %v", err)
	}
}

func TestLocalBackupCapturesCommittedWALAndNeverFollowsSymlinks(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(data, "xraykeeper.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.ExecContext(ctx, "PRAGMA journal_mode=WAL; CREATE TABLE users (name TEXT); INSERT INTO users VALUES ('alice')"); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err = os.WriteFile(outside, []byte("private-external"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(outside, filepath.Join(data, "external")); err != nil {
		t.Fatal(err)
	}
	archive, _, err := LocalBackup(data, filepath.Join(data, "backups"), ReasonManual)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(archive)
	if info.Mode().Perm() != 0o600 {
		t.Fatal("archive is not private")
	}
	restored := t.TempDir()
	if err = LocalRestore(restored, archive); err != nil {
		t.Fatal(err)
	}
	copy, err := sql.Open("sqlite", filepath.Join(restored, "xraykeeper.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer copy.Close()
	var user string
	if err = copy.QueryRow("SELECT name FROM users").Scan(&user); err != nil || user != "alice" {
		t.Fatal("backup lost committed WAL data", err)
	}
	if _, err = os.Stat(filepath.Join(restored, "external")); !os.IsNotExist(err) {
		t.Fatal("external symlink was included")
	}
}
func TestRemoteRestoreRejectsShellInput(t *testing.T) {
	if err := RemoteRestore(context.Background(), &ssh.Runner{DryRun: true}, ssh.Config{}, model.Server{}, "/opt/xraykeeper-backups/x.tgz;touch injected"); err == nil {
		t.Fatal("accepted shell input")
	}
}

func TestBackupNamesAndRestoreOrderingProtectExistingRuntime(t *testing.T) {
	for _, name := range []string{"Friendly server", "server; echo unsafe", "../../backup", "用户服务器"} {
		path := "/opt/xraykeeper-backups/" + archiveName(name, 1) + "-sample.tgz"
		if !safeArchivePath(path) {
			t.Fatal("server label escaped its archive name")
		}
	}
	script := buildRemoteRestoreScript("/opt/xraykeeper-backups/main.tgz", "/opt/xraykeeper-backups/example-before-restore.tgz")
	verified := strings.Index(script, "sha256sum -c")
	stopped := strings.Index(script, "docker-compose.yml down")
	replaced := strings.Index(script, "sudo rm -rf /opt/xraykeeper")
	staged := strings.Index(script, "sudo tar -xzf")
	snapshot := strings.Index(script, "if sudo test -d /opt/xraykeeper; then snapshot ")
	started := strings.Index(script, "up -d --force-recreate")
	listed := strings.Index(script, "ARCHIVE")
	if verified < 0 || staged <= verified || snapshot <= staged || stopped <= snapshot ||
		replaced <= stopped || started <= replaced || listed <= started {
		t.Fatal("restore did not verify, stop, replace and restart in that order")
	}
	if !strings.Contains(script, "*.db-wal") {
		t.Fatal("stale WAL files can override the restored snapshot")
	}
}

func TestRemoteBackupAndRestoreScriptsParseBeforeExecution(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("requires a POSIX shell")
	}
	for _, script := range []string{buildRemoteBackupScript("/opt/xraykeeper-backups/example.tgz"), buildRemoteRestoreScript("/opt/xraykeeper-backups/example.tgz", "/opt/xraykeeper-backups/example-before-restore.tgz")} {
		command := exec.Command("sh", "-n")
		command.Stdin = strings.NewReader(script)
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("invalid backup script: %s", out)
		}
	}
}

// Run the rendered script with real tar and filesystem changes in an isolated
// directory. Only privileged operations and platform-specific tools are stubbed.
func TestRemoteRestoreHandlesMissingRuntime(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX tools")
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("requires sha256sum")
	}
	for _, live := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing-runtime-%t", live), func(t *testing.T) {
			dir := t.TempDir()
			runtime := filepath.Join(dir, "runtime")
			backups := filepath.Join(dir, "backups")
			bin := filepath.Join(dir, "bin")
			source := filepath.Join(dir, "source")
			for _, path := range []string{backups, bin, filepath.Join(source, "stack")} {
				if err := os.MkdirAll(path, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			write := func(path, data string, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(path, []byte(data), mode); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(bin, "sudo"), `#!/bin/sh
if [ "$1" = "-n" ]; then shift; fi
case "$1 $2" in
  "install -d") exec install -d -m 0700 "$9" ;;
  "docker volume") exit 0 ;;
  "docker compose") exit 0 ;;
  *) exec "$@" ;;
esac
`, 0o700)
			write(filepath.Join(bin, "find"), `#!/bin/sh
for archive in "$1"/*.tgz; do printf 'ARCHIVE 1.5 10 %s\n' "$archive"; done
exit 1
`, 0o700)
			write(filepath.Join(bin, "mv"), `#!/bin/sh
if [ -n "$DISK_FULL" ]; then echo 'No space left on device' >&2; exit 1; fi
if [ "$1" = "-T" ]; then shift; fi
exec /bin/mv "$@"
`, 0o700)
			write(filepath.Join(source, "stack", "docker-compose.yml"), "fixture restored version", 0o600)
			if live {
				if err := os.Mkdir(runtime, 0o700); err != nil {
					t.Fatal(err)
				}
				write(filepath.Join(runtime, "docker-compose.yml"), "fixture live version", 0o600)
			}

			selected := filepath.Join(backups, "fixture-1.tgz")
			if out, err := exec.Command("tar", "-czf", selected, "-C", source, ".").CombinedOutput(); err != nil {
				t.Fatalf("fixture tar: %v: %s", err, out)
			}
			rollback := filepath.Join(backups, "fixture-8.tgz")
			run := func(snapshot string, env ...string) (string, error) {
				script := buildRemoteRestoreScript(selected, snapshot)
				script = strings.NewReplacer(deploy.RemoteBackupDir, backups, deploy.RemoteDir, runtime).Replace(script)
				command := exec.Command("sh", "-c", script)
				command.Env = append(append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH")), env...)
				out, err := command.CombinedOutput()
				return string(out), err
			}
			present := func() string {
				raw, _ := os.ReadFile(filepath.Join(runtime, "docker-compose.yml"))
				return string(raw)
			}
			if live {
				// No room to save the present state: a restore changes nothing and says why.
				out, err := run(rollback, "DISK_FULL=1")
				if err == nil || !strings.Contains(out, "nothing was restored; check the free disk space") || present() != "fixture live version" {
					t.Fatalf("%v: %s", err, out)
				}
				// The return after a failed operation goes on without that copy.
				if out, err = run("", "DISK_FULL=1"); err != nil || present() != "fixture restored version" {
					t.Fatalf("%v: %s", err, out)
				}
				write(filepath.Join(runtime, "docker-compose.yml"), "fixture live version", 0o600)
			}
			out, err := run(rollback)
			if err != nil {
				t.Fatalf("restore failed: %v: %s", err, out)
			}
			if !strings.Contains(out, "ARCHIVE 1.5 10 "+selected+"\n") || strings.Contains(out, rollback) != live {
				t.Fatalf("the archives are not listed after the restore: %s", out)
			}
			if present() != "fixture restored version" {
				t.Fatal("oldest source archive was not applied")
			}
			for _, path := range []string{rollback, rollback + ".sha256"} {
				info, err := os.Stat(path)
				if live && (err != nil || info.Mode().Perm() != 0o600) {
					t.Fatal("rollback file was not created privately", err)
				}
				if !live && !os.IsNotExist(err) {
					t.Fatal("missing runtime unexpectedly produced a rollback archive", err)
				}
			}
		})
	}
}
