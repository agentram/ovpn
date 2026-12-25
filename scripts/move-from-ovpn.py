#!/usr/bin/env python3
"""Move an installation of OVPN 1.24 to XrayKeeper 2.0: first the workspace, then each server.

    move-from-ovpn.py workspace              ~/.ovpn -> ~/.xraykeeper
    move-from-ovpn.py server <name>          /opt/ovpn -> /opt/xraykeeper, a break of about a minute
    move-from-ovpn.py server <name> --back   start OVPN on the server again
    move-from-ovpn.py workspace --back       use ~/.ovpn again

Links, users, keys, traffic counters and subscriptions stay the same. Nothing old is deleted: the old
workspace becomes ~/.ovpn-before-xraykeeper, the old server files stay in /opt/ovpn with stopped
containers. Going back drops the changes made after the move, except traffic and device activations.
See docs/upgrades.md.
"""
import argparse
import os
import shutil
import sqlite3
import subprocess
import sys
from pathlib import Path

MARKER = "This workspace moved to XrayKeeper. Use xraykeeper or XrayKeeper Desk.\n"

SERVER_SCRIPT = r"""
set -eu
umask 077
old=/opt/ovpn
new=/opt/xraykeeper
kept=/opt/ovpn-backups/before-xraykeeper
textfile=/var/lib/ovpn-node-exporter-textfile
say() { echo "server: $*"; }
# A domain or an address of the operator may contain the old name.
rename() { sed -e '/^\(domain=\|destemail\|sender\)/!s/ovpn/xraykeeper/g' -e 's/OVPN/XrayKeeper/g'; }
compose() (
  cd "$1"
  shift
  files="-f docker-compose.yml"
  if [ -e "$kept/monitoring" ]; then files="$files -f docker-compose.monitoring.yml --profile monitoring"; fi
  docker compose --env-file .env $files "$@"
)
volume_dir() { docker volume inspect "$1" --format '{{.Mountpoint}}'; }
host_files() {
  for f in /etc/ssh/sshd_config.d/50-$1-hardening.conf /etc/systemd/system/$1-conntrack-metrics.service \
    /etc/systemd/system/$1-conntrack-metrics.timer /etc/systemd/journald.conf.d/60-$1.conf \
    /etc/sysctl.d/99-$1-swap.conf /etc/sysctl.d/98-$1-conntrack.conf /etc/modules-load.d/98-$1-conntrack.conf \
    /etc/letsencrypt/renewal-hooks/deploy/$1-camouflage-cert.sh /etc/update-motd.d/99-$1 \
    /etc/apt/apt.conf.d/52$1-unattended-upgrades /etc/fail2ban/jail.d/$1.local \
    /etc/systemd/system/$1-tor-exit-update.service /etc/systemd/system/$1-tor-exit-update.timer \
    /usr/local/sbin/$1-conntrack-metrics.sh /usr/local/sbin/$1-tor-exit-update.sh; do
    if [ -f "$f" ]; then echo "$f"; fi
  done
}
# units <from> <to>: hands enabled timers over from one name to the other.
units() {
  command -v systemctl >/dev/null 2>&1 || return 0
  for unit in conntrack-metrics tor-exit-update; do
    if systemctl is-enabled "$1-$unit.timer" >/dev/null 2>&1; then
      systemctl disable --now "$1-$unit.timer" >/dev/null 2>&1 || true
      echo "$2-$unit.timer" >>"$kept/timers"
    fi
  done
}
timers() {
  command -v systemctl >/dev/null 2>&1 || return 0
  systemctl daemon-reload
  while read -r timer; do systemctl enable --now "$timer" >/dev/null 2>&1; done <"$kept/timers"
  if systemctl is-active fail2ban >/dev/null 2>&1; then systemctl restart fail2ban; fi
}

switch_() {
  [ -f "$old/docker-compose.yml" ] || { say "no OVPN in $old"; exit 1; }
  [ ! -e "$new" ] || [ -z "$(ls -A "$new")" ] || { say "$new exists already"; exit 1; }
  mkdir -p "$kept"
  rm -f "$kept/monitoring" "$kept/timers"
  : >"$kept/timers"
  if docker ps --format '{{.Names}}' | grep -q '^ovpn-prometheus$'; then : >"$kept/monitoring"; fi
  free=$(df -Pk /opt | awk 'NR==2 {print $4}')
  [ "$free" -gt 524288 ] || { say "less than 512 MB free"; exit 1; }

  say "stopping OVPN"
  compose "$old" stop
  touch "$kept/stopped"

  say "copying certificates and traffic counters"
  install -d -m "$(stat -c %a "$old")" -o "$(stat -c %u "$old")" -g "$(stat -c %g "$old")" "$new"
  for d in certs camouflage-site; do
    if [ -e "$old/$d" ]; then cp -a "$old/$d" "$new/$d"; fi
  done
  if docker volume inspect ovpn_ovpn-agent-data >/dev/null 2>&1; then
    target=xraykeeper_xraykeeper-agent-data
    docker volume create --label com.docker.compose.project=xraykeeper --label com.docker.compose.volume=xraykeeper-agent-data "$target" >/dev/null
    cp -a "$(volume_dir ovpn_ovpn-agent-data)/." "$(volume_dir "$target")/"
  fi

  say "renaming the host settings"
  host_files ovpn >"$kept/host-files"
  tar -czf "$kept/host-files.tgz" -C / -T "$kept/host-files" --transform 's,^/,,' 2>/dev/null
  units ovpn xraykeeper
  while read -r f; do
    g=$(printf '%s\n' "$f" | rename)
    cp -a "$f" "$g"
    rename <"$f" >"$g"
    rm -f "$f"
  done <"$kept/host-files"
  if [ -d "$textfile" ]; then
    # The writer of these files runs under the new name now and fills the folder again.
    install -d -m "$(stat -c %a "$textfile")" /var/lib/xraykeeper-node-exporter-textfile
  fi
  timers
  if [ -e "$kept/monitoring" ]; then say "monitoring was on"; fi
}

# finish_: what only the old server had, after the new version was installed.
finish_() {
  if [ -d "$old/delivery/invites" ] && [ -d "$new/delivery/invites" ]; then
    say "copying device activations"
    cp -a "$old/delivery/invites/." "$new/delivery/invites/"
  fi
  if [ -d "$old/monitoring/secrets" ] && [ -d "$new/monitoring" ]; then
    say "copying the secrets of monitoring"
    mkdir -p "$new/monitoring/secrets"
    cp -a "$old/monitoring/secrets/." "$new/monitoring/secrets/"
  fi
}

back_() {
  [ -e "$kept/stopped" ] || { say "OVPN was not stopped by this script; nothing to do"; exit 0; }
  say "stopping XrayKeeper"
  docker ps -aq --filter label=com.docker.compose.project=xraykeeper | xargs -r docker rm -f >/dev/null
  docker network ls -q --filter label=com.docker.compose.project=xraykeeper | xargs -r docker network rm >/dev/null
  if docker volume inspect xraykeeper_xraykeeper-agent-data >/dev/null 2>&1; then
    say "copying the traffic counters back"
    from=$(volume_dir xraykeeper_xraykeeper-agent-data)
    to=$(volume_dir ovpn_ovpn-agent-data)
    if [ -s "$from/stats.db" ]; then
      rm -f "$to/stats.db" "$to/stats.db-wal" "$to/stats.db-shm"
      cp -a "$from/." "$to/"
    fi
    docker volume ls -q --filter label=com.docker.compose.project=xraykeeper | xargs -r docker volume rm >/dev/null
  fi
  if [ -d "$new/delivery/invites" ] && [ -d "$old/delivery/invites" ]; then cp -a "$new/delivery/invites/." "$old/delivery/invites/"; fi
  if [ -s "$kept/host-files" ]; then
    say "restoring the host settings"
    : >"$kept/timers"
    units xraykeeper ovpn
    tar -xzf "$kept/host-files.tgz" -C /
    host_files xraykeeper | xargs -r rm -f
    timers
  fi
  if [ -e "$new" ]; then
    rm -rf "$kept/failed"
    mv "$new" "$kept/failed"
  fi
  say "starting OVPN"
  scale=""
  if [ -e "$kept/monitoring" ] && [ ! -s "$old/monitoring/secrets/telegram_bot_token" ]; then scale="--scale ovpn-telegram-bot=0"; fi
  compose "$old" up -d $scale
  rm -f "$kept/stopped"
}
"$1_"
"""


def fail(text):
    raise SystemExit(f"error: {text}")


def running():
    names = subprocess.run(["ps", "-axo", "comm="], capture_output=True, text=True, check=True).stdout.splitlines()
    return sorted({Path(n).name for n in names} & {"ovpn", "OVPN Desk", "ovpn-desk", "xraykeeper", "XrayKeeper Desk"})


def counts(db):
    tables = [r[0] for r in db.execute("select name from sqlite_master where type='table' order by 1")]
    return {t: db.execute(f'select count(*) from "{t}"').fetchone()[0] for t in tables}


def rewrite_paths(db, old, new):
    changed = 0
    for table in counts(db):
        for _, column, kind, *_ in db.execute(f'pragma table_info("{table}")').fetchall():
            if "BLOB" in kind.upper():
                continue
            changed += db.execute(
                f'update "{table}" set "{column}" = replace("{column}", ?, ?) '
                f"where typeof(\"{column}\") = 'text' and instr(\"{column}\", ?) > 0",
                (f"{old}/", f"{new}/", f"{old}/")).rowcount
    return changed


def move_workspace(old, new):
    kept = old.with_name(old.name + "-before-xraykeeper")
    if not (old / "ovpn.db").is_file():
        fail(f"no OVPN workspace in {old}")
    for path in (new, kept):
        if path.exists():
            fail(f"{path} exists already")
    if names := running():
        fail(f"quit {', '.join(names)} first")
    stage = new.with_name(new.name + ".moving")
    shutil.rmtree(stage, ignore_errors=True)
    # Loose copies of the database next to it are leftovers of old repairs and stay behind.
    shutil.copytree(old, stage, symlinks=True, ignore=shutil.ignore_patterns("ovpn.db.*", "*.sock"))
    try:
        for source in sorted(stage.rglob("*.db")):
            if "backups" in source.relative_to(stage).parts:
                continue
            original = sqlite3.connect(f"{(old / source.relative_to(stage)).as_uri()}?mode=rw", uri=True)
            before = counts(original)
            original.close()
            db = sqlite3.connect(source)
            with db:
                changed = rewrite_paths(db, old, new)
            db.execute("pragma wal_checkpoint(truncate)")
            state = db.execute("pragma integrity_check").fetchone()[0]
            after = counts(db)
            db.close()
            if state != "ok" or before != after:
                fail(f"the copy of {source.name} differs from the original; nothing was moved")
            print(f"{source.name}: {sum(after.values())} rows, {changed} saved paths changed")
            if source.name == "ovpn.db":
                source.rename(source.with_name("xraykeeper.db"))
                for suffix in ("-wal", "-shm"):
                    Path(f"{source}{suffix}").unlink(missing_ok=True)
        old.rename(kept)
        # A file in its place stops an old OVPN or OVPN Desk, which would start an empty workspace.
        old.write_text(MARKER)
        old.chmod(0o444)
        stage.rename(new)
    finally:
        shutil.rmtree(stage, ignore_errors=True)
    print(f"moved to {new}; the old workspace is {kept}")


def move_workspace_back(old, new):
    kept = old.with_name(old.name + "-before-xraykeeper")
    if not kept.is_dir():
        fail(f"{kept} does not exist")
    if names := running():
        fail(f"quit {', '.join(names)} first")
    if old.is_file() and old.read_text() == MARKER:
        old.unlink()
    if old.exists():
        fail(f"{old} exists already")
    if new.exists():
        aside = new.with_name(new.name + "-not-used")
        if aside.exists():
            fail(f"{aside} exists already")
        new.rename(aside)
        print(f"the XrayKeeper workspace is now {aside}")
    kept.rename(old)
    print(f"{old} is in use again")


class Server:
    def __init__(self, workspace, name, binary):
        self.path = workspace / "xraykeeper.db"
        if not self.path.is_file():
            fail(f"no XrayKeeper workspace in {workspace}; run `workspace` first")
        self.name, self.binary, self.workspace = name, binary, workspace
        with sqlite3.connect(self.path) as db:
            row = db.execute("select host, ssh_user, ssh_port, ssh_identity_file, ssh_known_hosts_file, last_deploy_at "
                             "from servers where name = ?", (name,)).fetchone()
        if row is None:
            fail(f"no server {name}")
        self.host, self.user, self.port, self.identity, self.known_hosts, self.deployed = row

    def remote(self, action):
        argv = ["ssh", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "ConnectTimeout=15",
                "-p", str(self.port or 22)]
        if self.identity:
            argv += ["-i", os.path.expanduser(self.identity)]
        if self.known_hosts:
            argv += ["-o", f"UserKnownHostsFile={os.path.expanduser(self.known_hosts)}"]
        shell = "sh -s" if self.user == "root" else "sudo -n sh -s"
        argv += [f"{self.user}@{self.host}", f"{shell} {action}"]
        return subprocess.run(argv, input=SERVER_SCRIPT, text=True, stdout=subprocess.PIPE)

    def set_deployed(self, value):
        with sqlite3.connect(self.path) as db:
            db.execute("update servers set last_deploy_at = ? where name = ?", (value, self.name))

    def cli(self, *args):
        sys.stdout.flush()
        return subprocess.run([self.binary, "--data-dir", str(self.workspace), *args]).returncode

    def finish(self):
        result = self.remote("finish")
        print(result.stdout, end="")
        return result.returncode == 0

    def back(self):
        result = self.remote("back")
        print(result.stdout, end="")
        return result.returncode

    def move(self):
        if self.cli("version") != 0:
            fail(f"{self.binary} does not run")
        result = self.remote("switch")
        print(result.stdout, end="")
        # The first deploy of this version: the agent that is asked for traffic limits is not there yet.
        self.set_deployed(None)
        # `server init` checks the server, copies the subscriptions and starts the new version.
        if result.returncode != 0 or self.cli("server", "init", self.name) != 0 or not self.finish():
            print("the move failed; going back to OVPN")
            self.set_deployed(self.deployed)
            if self.back() != 0:
                fail(f"OVPN did not start again on {self.name}: run `server {self.name} --back`")
            fail(f"{self.name} runs OVPN as before")
        if "monitoring was on" in result.stdout and self.cli("server", "monitor", "up", self.name) != 0:
            print(f"warning: monitoring did not start; run `xraykeeper server monitor up {self.name}`")
        if self.cli("doctor", self.name) != 0:
            print(f"warning: check the report above; `server {self.name} --back` returns to OVPN")


def main():
    home = Path.home()
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--from", dest="old", type=Path, default=home / ".ovpn")
    parser.add_argument("--to", dest="new", type=Path, default=home / ".xraykeeper")
    commands = parser.add_subparsers(dest="command", required=True)
    workspace = commands.add_parser("workspace", help="move the workspace on this computer")
    workspace.add_argument("--back", action="store_true")
    server = commands.add_parser("server", help="move one server")
    server.add_argument("name")
    server.add_argument("--back", action="store_true")
    server.add_argument("--xraykeeper", default="xraykeeper", metavar="PATH", help="the xraykeeper program")
    args = parser.parse_args()
    old, new = args.old.expanduser().absolute(), args.new.expanduser().absolute()
    if args.command == "workspace":
        (move_workspace_back if args.back else move_workspace)(old, new)
        return 0
    target = Server(new, args.name, args.xraykeeper)
    return target.back() if args.back else target.move()


if __name__ == "__main__":
    sys.exit(main())
