package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"xraykeeper/internal/certificate"
	"xraykeeper/internal/deploy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/util"
)

type Manifest struct {
	Version    int       `json:"version"`
	ServerName string    `json:"server_name"`
	Type       string    `json:"type"`
	Archive    string    `json:"archive"`
	SHA256     string    `json:"sha256,omitempty"`
	RemotePath string    `json:"remote_path,omitempty"`
	CreatedBy  string    `json:"created_by,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// BuildManifest assembles a backup Manifest describing an archive and its provenance.
func BuildManifest(serverName, backupType, archivePath, sha256, remotePath, createdBy string, now time.Time) Manifest {
	return Manifest{
		Version:    1,
		ServerName: serverName,
		Type:       backupType,
		Archive:    archivePath,
		SHA256:     sha256,
		RemotePath: remotePath,
		CreatedBy:  createdBy,
		CreatedAt:  now.UTC(),
	}
}

// JSON marshals the manifest as indented JSON.
func (m Manifest) JSON() ([]byte, error) {
	return json.MarshalIndent(m, "", "  ")
}

// LocalBackup archives the workspace into outDir and removes old archives there; see expired.
func LocalBackup(dataDir, outDir string, reason Reason) (string, string, error) {
	if outDir == "" {
		outDir = filepath.Join(dataDir, "backups")
	}
	var err error
	dataDir, err = filepath.Abs(dataDir)
	if err != nil {
		return "", "", err
	}
	outDir, err = filepath.Abs(outDir)
	if err != nil {
		return "", "", err
	}
	if dataDir == outDir {
		return "", "", fmt.Errorf("backup output must be separate from the workspace root")
	}
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return "", "", err
	}
	if err := os.Chmod(outDir, 0o700); err != nil {
		return "", "", err
	}
	now := time.Now()
	archive := filepath.Join(outDir, localArchiveName(reason, now))
	if err := writeSnapshot(dataDir, outDir, archive); err != nil {
		_ = os.Remove(archive)
		return "", "", err
	}

	h, err := util.SHA256File(archive)
	if err != nil {
		return "", "", err
	}
	if err := pruneLocal(outDir, now, archive); err != nil {
		slog.Warn("old workspace backups were not removed", "path", outDir, "error", err)
	}
	return archive, h, nil
}

// LocalRestore prepares local restore files and filesystem state.
func LocalRestore(dataDir, archive string) error {
	if err := util.EnsurePrivateDir(dataDir); err != nil {
		return err
	}
	cmd := exec.Command("tar", "-xzf", archive, "-C", dataDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("restore local backup: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// RemoteBackup archives the remote runtime directory, removes old archives of the server there and
// returns the remote path; see expired.
func RemoteBackup(ctx context.Context, runner *ssh.Runner, cfg ssh.Config, server model.Server, reason Reason) (remotePath string, err error) {
	remotePath = newRemoteArchive(server, reason)
	res, err := runner.Exec(ctx, cfg, buildRemoteBackupScript(remotePath))
	if err != nil {
		return "", fmt.Errorf("remote backup on %s for server %s: %w", cfg.Host, server.Name, err)
	}
	pruneRemote(ctx, runner, cfg, server, res.Stdout, remotePath)
	return remotePath, nil
}

func newRemoteArchive(server model.Server, reason Reason) string {
	return deploy.RemoteBackupDir + "/" + remoteArchiveName(archiveName(server.Name, server.ID), reason, time.Now())
}

func buildRemoteBackupScript(remotePath string) string {
	return "set -e\n" + remoteSnapshotFunction() + "snapshot " + remotePath + "\n" + remoteListScript()
}

// A subshell gives staging and container recovery their own cleanup traps.
func remoteSnapshotFunction() string {
	return fmt.Sprintf(`snapshot() (
set -e
archive=$1
sudo install -d -m 0700 -o root -g root %[1]s
VOLUME=$(sudo docker volume ls -q --filter label=com.docker.compose.project=xraykeeper --filter label=com.docker.compose.volume=xraykeeper-agent-data)
TMP=$(mktemp -d)
PAUSED=""
WATCHDOG=""
trap 'if [ -n "$PAUSED" ]; then sudo docker unpause "$PAUSED" >/dev/null 2>&1 || true; fi; if [ -n "$WATCHDOG" ]; then kill "$WATCHDOG" 2>/dev/null || true; fi; sudo rm -rf "$TMP"' EXIT
trap 'exit 1' HUP INT TERM
sudo cp -a %[2]s "$TMP/stack"
sudo rm -rf "$TMP/stack/logs"
if [ -n "$VOLUME" ]; then
  MP=$(sudo docker volume inspect "$VOLUME" --format '{{.Mountpoint}}')
  mkdir -p "$TMP/stats"
  if command -v python3 >/dev/null 2>&1; then
  sudo python3 - "$MP" "$TMP/stats" <<'PYTHON'
import pathlib, shutil, sqlite3, sys
source, destination = map(pathlib.Path, sys.argv[1:])
for path in source.iterdir():
    if path.is_symlink() or not path.is_file() or path.name.endswith(("-wal", "-shm")):
        continue
    target = destination / path.name
    if path.suffix == ".db":
        with sqlite3.connect(path.as_uri() + "?mode=ro", uri=True) as live:
            with sqlite3.connect(target) as snapshot:
                live.backup(snapshot)
    else:
        shutil.copy2(path, target)
PYTHON
  else
    AGENT=$(cd %[2]s && sudo docker compose --env-file .env -f docker-compose.yml ps -aq xraykeeper-agent)
    if [ -n "$AGENT" ] && [ "$(sudo docker inspect "$AGENT" --format '{{.State.Running}}')" = true ] && [ "$(sudo docker inspect "$AGENT" --format '{{.State.Paused}}')" = false ]; then
      PAUSED="$AGENT"
      sudo docker pause "$PAUSED" >/dev/null
      nohup sh -c 'sleep 15; sudo docker unpause "$1" >/dev/null 2>&1' sh "$PAUSED" >/dev/null 2>&1 &
      WATCHDOG=$!
    fi
    sudo timeout 10 cp -a "$MP/." "$TMP/stats/"
    if [ -n "$PAUSED" ]; then sudo docker unpause "$PAUSED" >/dev/null; PAUSED=""; fi
    if [ -n "$WATCHDOG" ]; then kill "$WATCHDOG" 2>/dev/null || true; WATCHDOG=""; fi
  fi
fi
sudo sh -eu -c '
  umask 077
  archive=$1
  source=$2
  staging=$(mktemp -d "${archive}.stage.XXXXXXXX")
  trap "rm -rf -- \"$staging\"" EXIT
  trap "exit 1" HUP INT TERM
  tar -czf "$staging/archive" -C "$source" .
  tar -tzf "$staging/archive" >/dev/null
  sum=$(sha256sum "$staging/archive")
  printf "%%s  %%s\n" "${sum%%%% *}" "$archive" > "$staging/checksum"
  mv -T "$staging/checksum" "$archive.sha256"
  mv -T "$staging/archive" "$archive"
' sh "$archive" "$TMP"
)
`, deploy.RemoteBackupDir, deploy.RemoteDir)
}

// remoteListScript prints the archives and the time of the server for parseRemoteList. A failure
// here never fails the backup or restore that it follows.
func remoteListScript() string {
	return fmt.Sprintf(`if sudo test -d %[1]s; then
  date '+NOW %%s' || true
  sudo find %[1]s -maxdepth 1 -type f -name '*.tgz' -printf 'ARCHIVE %%T@ %%s %%p\n' || true
fi
`, deploy.RemoteBackupDir)
}

// ListRemote returns the backups of a server that are on it, newest first.
func ListRemote(ctx context.Context, runner *ssh.Runner, cfg ssh.Config, server model.Server) ([]Archive, error) {
	res, err := runner.Exec(ctx, cfg, "set -e\n"+remoteListScript())
	if err != nil {
		return nil, fmt.Errorf("list backups on %s: %w", cfg.Host, err)
	}
	archives, _ := parseRemoteList(res.Stdout, archiveName(server.Name, server.ID))
	return archives, nil
}

// pruneRemote removes old archives, given the list that the server printed after the last change.
// The change is done by then, so a failure is only logged; the next backup tries again.
func pruneRemote(ctx context.Context, runner *ssh.Runner, cfg ssh.Config, server model.Server, listing string, keep ...string) {
	archives, now := parseRemoteList(listing, archiveName(server.Name, server.ID))
	if now.IsZero() {
		return
	}
	old := expired(archives, now, keep...)
	if len(old) == 0 {
		return
	}
	var remove strings.Builder
	remove.WriteString("sudo rm -f --")
	for _, archive := range old {
		// parseRemoteList accepts only names that need no quoting.
		fmt.Fprintf(&remove, " %[1]s %[1]s.sha256", archive.Path)
	}
	if _, err := runner.Exec(ctx, cfg, remove.String()); err != nil {
		slog.Warn("old backups were not removed from the server", "server", server.Name, "error", err)
	}
}

// RemoteRestore unpacks a previously created backup archive over the remote runtime directory. The
// present state is saved first; without room for it nothing is restored.
func RemoteRestore(ctx context.Context, runner *ssh.Runner, cfg ssh.Config, server model.Server, archiveRemotePath string) error {
	notes, err := RemoteRestoreNotes(ctx, runner, cfg, server, archiveRemotePath)
	logNotes(notes, server)
	return err
}

func logNotes(notes []string, server model.Server) {
	for _, note := range notes {
		slog.Warn(note, "server", server.Name)
	}
}

// RemoteRestoreNotes is RemoteRestore for a caller that shows people what is different from the
// backup, or needs another step.
func RemoteRestoreNotes(ctx context.Context, runner *ssh.Runner, cfg ssh.Config, server model.Server, archiveRemotePath string) ([]string, error) {
	return remoteRestore(ctx, runner, cfg, server, archiveRemotePath, newRemoteArchive(server, ReasonRestore))
}

// RemoteReturn restores the backup that a failed operation made itself. It does not save the broken
// state, so a full disk, which may be what broke the operation, does not stop it.
func RemoteReturn(ctx context.Context, runner *ssh.Runner, cfg ssh.Config, server model.Server, archiveRemotePath string) error {
	notes, err := remoteRestore(ctx, runner, cfg, server, archiveRemotePath, "")
	logNotes(notes, server)
	return err
}

func remoteRestore(ctx context.Context, runner *ssh.Runner, cfg ssh.Config, server model.Server, archiveRemotePath, before string) ([]string, error) {
	if !safeArchivePath(archiveRemotePath) {
		return nil, fmt.Errorf("invalid remote archive path")
	}
	res, err := runner.Exec(ctx, cfg, buildRemoteRestoreScript(archiveRemotePath, before))
	if err != nil {
		return nil, fmt.Errorf("remote restore on %s from %s: %w", cfg.Host, archiveRemotePath, err)
	}
	pruneRemote(ctx, runner, cfg, server, res.Stdout, before, archiveRemotePath)
	return certificateNotes(res.Stdout, server.Name), nil
}

// buildRemoteRestoreScript renders the shell script that restores a backup archive into the runtime directory.
// Archives do not hold logs, and Xray does not start when it cannot write its access log.
// An empty snapshotPath leaves out the backup of the present state.
func buildRemoteRestoreScript(archiveRemotePath, snapshotPath string) string {
	prepare, snapshot := "set -e\n", ""
	if snapshotPath != "" {
		prepare += remoteSnapshotFunction()
		// "snapshot || ..." would switch set -e off inside the function, so the trap gives the reason.
		snapshot = fmt.Sprintf(`FAILED='the present state could not be saved, so nothing was restored; check the free disk space'
if sudo test -d %s; then snapshot %s; fi
FAILED=''
`, deploy.RemoteDir, snapshotPath)
	}
	return prepare + fmt.Sprintf(`
if sudo test -f %[1]s.sha256; then sudo sha256sum -c %[1]s.sha256 >/dev/null; fi
sudo tar -tzf %[1]s >/dev/null
TMP=$(mktemp -d)
FAILED=''
trap 'if [ -n "$FAILED" ]; then echo "$FAILED" >&2; fi; sudo rm -rf -- "$TMP"' EXIT
trap 'exit 1' HUP INT TERM
sudo tar -xzf %[1]s -C "$TMP"
sudo test -f "$TMP/stack/docker-compose.yml"
sudo -n true
%[3]s`+certificateEndFunction+`KEEP=""
if [ "$(certificate_end %[2]s/certs)" -gt "$(certificate_end "$TMP/stack/certs")" ]; then KEEP=1; fi
if sudo test -f %[2]s/docker-compose.yml; then (cd %[2]s && sudo docker compose --env-file .env -f docker-compose.yml down); fi
if [ -n "$KEEP" ]; then
  sudo rm -rf "$TMP/stack/certs"
  sudo cp -a %[2]s/certs "$TMP/stack/certs"
  echo CERTIFICATE_KEPT
fi
sudo rm -rf %[2]s
sudo mkdir -p %[2]s
sudo cp -a "$TMP/stack/." %[2]s/
if sudo test -f %[2]s/certs/%[5]s && sudo grep -q /etc/xray/certs/ %[2]s/xray/config.json 2>/dev/null && ! sudo grep -q %[6]s %[2]s/docker-compose.yml; then echo CERTIFICATE_NOT_RENEWED; fi
sudo install -d -m 0770 -o %[4]d -g %[4]d %[2]s/logs
(cd %[2]s && sudo docker compose --env-file .env -f docker-compose.yml create)
VOLUME=$(sudo docker volume ls -q --filter label=com.docker.compose.project=xraykeeper --filter label=com.docker.compose.volume=xraykeeper-agent-data)
if [ -d "$TMP/stats" ] && [ -z "$VOLUME" ]; then echo 'Backup volume unavailable' >&2; exit 1; fi
if [ -n "$VOLUME" ] && [ -d "$TMP/stats" ]; then
  MP=$(sudo docker volume inspect "$VOLUME" --format '{{.Mountpoint}}')
  sudo find "$MP" -maxdepth 1 -type f \( -name '*.db' -o -name '*.db-wal' -o -name '*.db-shm' \) -delete
  sudo cp -a "$TMP/stats/." "$MP/"
fi
cd %[2]s
sudo docker compose --env-file .env -f docker-compose.yml up -d --force-recreate
`, archiveRemotePath, deploy.RemoteDir, snapshot, deploy.XrayRuntimeGID, certificate.SettingsFile, deploy.CertificateContainer) + remoteListScript()
}

func safeArchivePath(archive string) bool {
	if !strings.HasPrefix(archive, deploy.RemoteBackupDir+"/") || !strings.HasSuffix(archive, ".tgz") {
		return false
	}
	for _, r := range archive {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("/._-", r) {
			return false
		}
	}
	return path.Clean(archive) == archive
}

func archiveName(name string, id int64) string {
	var out strings.Builder
	for _, r := range name {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			out.WriteRune(r)
		} else {
			out.WriteByte('-')
		}
	}
	safe := strings.Trim(out.String(), "-")
	if safe == "" {
		safe = fmt.Sprintf("server-%d", id)
	}
	return safe
}
