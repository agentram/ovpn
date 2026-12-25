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
import time
from pathlib import Path

MARKER = "This workspace moved to XrayKeeper. Use xraykeeper or XrayKeeper Desk.\n"

SERVER_SCRIPT = r"""
set -eu
umask 077
old=/opt/ovpn
new=/opt/xraykeeper
kept=/opt/ovpn-backups/before-xraykeeper
textfile=/var/lib/ovpn-node-exporter-textfile
if [ "$1" != state ]; then
  # A dropped SSH session must not stop the work halfway: docker writes to the log, not to the session.
  trap '' HUP PIPE
  mkdir -p "$kept"
  exec 3>&1 9>"$kept/lock" >>"$kept/log" 2>&1
  flock -n 9 || { echo "server: another move works on this server" >&3; exit 1; }
fi
say() { echo "server: $*"; echo "server: $*" >&3 || true; }
stop_() { say "$*"; exit 1; }
problems=""
failed() { problems="$problems $*;"; }
# Only names of this program: a domain or an address of the operator may contain the old name.
rename() {
  sed -E -e '/^[[:space:]]*(domain|ignoreip|destemail|sender)[[:space:]]*=/b' \
    -e 's#(/opt/|/var/lib/|/var/log/|/var/lock/|/usr/local/sbin/|/usr/local/lib/|/tmp/)ovpn#\1xraykeeper#g' \
    -e 's/\bovpn-(conntrack-metrics|tor-exit|camouflage-cert)/xraykeeper-\1/g' \
    -e 's/\bovpn-(xray|web|agent|delivery|haproxy)([^.A-Za-z0-9-]|$)/xraykeeper-\1\2/g' \
    -e 's/\bovpn_(host|tor)/xraykeeper_\1/g'
}
compose() (
  cd "$1"
  shift
  files="-f docker-compose.yml"
  if [ -e "$kept/monitoring" ]; then files="$files -f docker-compose.monitoring.yml --profile monitoring"; fi
  docker compose --env-file .env $files "$@"
)
volume_dir() { docker volume inspect "$1" --format '{{.Mountpoint}}'; }
installed() { [ -f "$new/docker-compose.yml" ]; }
remove_new() {
  docker ps -aq --filter label=com.docker.compose.project=xraykeeper | xargs -r docker rm -f
}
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
# timers <on|off> <name>: the timers that OVPN had, under the given name.
timers() {
  command -v systemctl >/dev/null 2>&1 || return 0
  if [ "$1" = on ]; then systemctl daemon-reload; fi
  bad=0
  while read -r timer; do
    if [ "$1" = on ]; then systemctl enable --now "$2-$timer.timer" || bad=1; else systemctl disable --now "$2-$timer.timer" || true; fi
  done <"$kept/timers"
  if [ "$1" = on ] && systemctl is-active --quiet fail2ban; then systemctl restart fail2ban || true; fi
  return $bad
}

# state_ changes nothing and prints one word.
state_() {
  if [ -e "$kept/lock" ] && ! flock -n "$kept/lock" true; then echo busy
  elif [ -e "$kept/moving" ]; then echo interrupted
  elif installed; then echo moved
  elif [ ! -f "$old/docker-compose.yml" ]; then echo none
  elif [ "$(df -Pk /opt | awk 'NR==2 {print $4}')" -lt 524288 ]; then echo full
  else echo ready; fi
}

switch_() {
  # Record what runs before anything stops; "moving" makes `back` know that OVPN may be down.
  rm -f "$kept/monitoring" "$kept/timers" "$kept/host-files" "$kept/host-files.tgz" "$kept/aside" "$kept/counted"
  if docker ps --format '{{.Names}}' | grep -q '^ovpn-prometheus$'; then : >"$kept/monitoring"; fi
  : >"$kept/timers"
  if command -v systemctl >/dev/null 2>&1; then
    for timer in conntrack-metrics tor-exit-update; do
      if systemctl is-enabled --quiet "ovpn-$timer.timer"; then echo "$timer" >>"$kept/timers"; fi
    done
  fi
  : >"$kept/moving"
  : >"$kept/stopped"
  # Subscriptions can arrive here before the server itself is moved.
  if [ -e "$new" ]; then mv "$new" "$kept/early-$(date +%s)"; fi

  say "stopping OVPN"
  compose "$old" stop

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
  tar -czf "$kept/host-files.tgz.part" -C / -T "$kept/host-files" --transform 's,^/,,'
  mv "$kept/host-files.tgz.part" "$kept/host-files.tgz"
  timers off ovpn
  while read -r f; do
    g=$(printf '%s\n' "$f" | sed 's/ovpn/xraykeeper/g')
    cp -a "$f" "$g"
    rename <"$f" >"$g"
    rm -f "$f"
  done <"$kept/host-files"
  if [ -d "$textfile" ]; then install -d -m "$(stat -c %a "$textfile")" /var/lib/xraykeeper-node-exporter-textfile; fi
  timers on xraykeeper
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
  rm -f "$kept/moving"
}

back_() {
  [ -e "$kept/stopped" ] || stop_ "OVPN was not stopped by this script; nothing was changed"
  : >"$kept/moving"
  say "stopping XrayKeeper"
  keep_volume=""
  # An installation that lost its operator can still be creating containers: without its files it stops.
  if [ -e "$new" ]; then
    aside="$kept/unused-$(date +%s)"
    mv "$new" "$aside"
    echo "$aside" >"$kept/aside"
  fi
  new=$(cat "$kept/aside" 2>/dev/null || echo /nonexistent)
  remove_new
  if docker volume inspect xraykeeper_xraykeeper-agent-data >/dev/null 2>&1; then
    from=$(volume_dir xraykeeper_xraykeeper-agent-data)
    # Without a finished copy the old counters are the good ones.
    if [ -s "$from/stats.db" ] && [ -s "$kept/host-files.tgz" ] && [ ! -e "$kept/counted" ]; then
      say "copying the traffic counters back"
      to=$(volume_dir ovpn_ovpn-agent-data)
      rm -rf "$to/.back"
      # All files are on the disk before the old ones go. After a failed copy OVPN runs already.
      if mkdir "$to/.back" && cp -a "$from/." "$to/.back/" && compose "$old" stop ovpn-agent &&
        rm -f "$to/stats.db" "$to/stats.db-wal" "$to/stats.db-shm" && cp -alf "$to/.back/." "$to/"; then
        : >"$kept/counted"
      else
        failed "traffic counters"
        keep_volume=1
      fi
      rm -rf "$to/.back"
    fi
  fi
  # A certificate can be renewed after the move.
  if [ -d "$new/certs" ] && [ -d "$old/certs" ]; then cp -au "$new/certs/." "$old/certs/" || failed certificates; fi
  if [ -d "$new/delivery/invites" ] && [ -d "$old/delivery/invites" ]; then
    cp -au "$new/delivery/invites/." "$old/delivery/invites/" || failed "device activations"
  fi
  say "starting OVPN"
  scale=""
  if [ -e "$kept/monitoring" ] && [ ! -s "$old/monitoring/secrets/telegram_bot_token" ]; then scale="--scale ovpn-telegram-bot=0"; fi
  compose "$old" up -d $scale
  # The rest does not keep OVPN from running.
  remove_new || failed "old containers"
  docker network ls -q --filter label=com.docker.compose.project=xraykeeper | xargs -r docker network rm || failed networks
  if [ -s "$kept/host-files" ] && [ -s "$kept/host-files.tgz" ]; then
    say "restoring the host settings"
    timers off xraykeeper
    if tar -xzf "$kept/host-files.tgz" -C /; then host_files xraykeeper | xargs -r rm -f; else failed "host settings"; fi
  fi
  timers on ovpn || failed timers
  if [ -z "$keep_volume" ] && docker volume inspect xraykeeper_xraykeeper-agent-data >/dev/null 2>&1; then
    docker volume rm xraykeeper_xraykeeper-agent-data || failed "the new volume"
  fi
  if [ -n "$problems" ]; then stop_ "OVPN runs, but this was not finished:$problems. Fix the cause and run --back again"; fi
  rm -f "$kept/stopped" "$kept/moving" "$kept/aside" "$kept/counted"
}
"$1_"
"""


def fail(text):
    raise SystemExit(f"error: {text}")


def running():
    lines = subprocess.run(["ps", "-axo", "stat=,comm="], capture_output=True, text=True, check=True).stdout.splitlines()
    # A process that has ended can wait in the list for its parent (state Z).
    names = {Path(name).name for state, name in (line.split(None, 1) for line in lines if len(line.split(None, 1)) == 2) if state[0] != "Z"}
    # Linux keeps the first 15 characters of a name.
    known = {"ovpn", "OVPN Desk", "ovpn-desk", "ovpn-worker", "xraykeeper", "XrayKeeper Desk", "xraykeeper-desk", "xraykeeper-worker"}
    return sorted(names & (known | {name[:15] for name in known}))


def counts(db):
    tables = [r[0] for r in db.execute("select name from sqlite_master where type='table' order by 1")]
    return {t: db.execute(f'select count(*) from "{t}"').fetchone()[0] for t in tables}


def rewrite_paths(db, old, new):
    home = f"{Path.home()}/"
    # The CLI also takes paths that start with ~.
    pairs = [(f"{old}/", f"{new}/")]
    if f"{old}/".startswith(home) and f"{new}/".startswith(home):
        pairs.append((f"~/{str(old)[len(home):]}/", f"~/{str(new)[len(home):]}/"))
    changed = 0
    for table in counts(db):
        for _, column, kind, *_ in db.execute(f'pragma table_info("{table}")').fetchall():
            if "BLOB" in kind.upper():
                continue
            for before, after in pairs:
                changed += db.execute(
                    f'update "{table}" set "{column}" = replace("{column}", ?, ?) '
                    f"where typeof(\"{column}\") = 'text' and instr(\"{column}\", ?) > 0",
                    (before, after, before)).rowcount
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
    marker = old.is_file() and old.read_text() == MARKER
    if old.exists() and not marker:
        fail(f"{old} exists already")
    if new.exists():
        aside = new.with_name(f"{new.name}-not-used-{time.time_ns()}")
        new.rename(aside)
        print(f"the XrayKeeper workspace is now {aside}")
    if marker:
        old.unlink()
    kept.rename(old)
    print(f"{old} is in use again")


class Server:
    def __init__(self, workspace, name, binary):
        self.path = workspace / "xraykeeper.db"
        if not self.path.is_file():
            fail(f"no XrayKeeper workspace in {workspace}; run `workspace` first")
        self.name, self.binary, self.workspace = name, binary, workspace
        with sqlite3.connect(self.path) as db:
            row = db.execute("select host, ssh_user, ssh_port, ssh_identity_file, ssh_known_hosts_file, last_deploy_at, enabled "
                             "from servers where name = ?", (name,)).fetchone()
        if row is None:
            fail(f"no server {name}")
        self.host, self.user, self.port, self.identity, self.known_hosts, self.deployed, self.enabled = row

    def remote(self, action):
        argv = ["ssh", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "ConnectTimeout=15",
                "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=8", "-p", str(self.port or 22)]
        if self.identity:
            argv += ["-i", os.path.expanduser(self.identity)]
        if self.known_hosts:
            argv += ["-o", 'UserKnownHostsFile="{}"'.format(os.path.expanduser(self.known_hosts))]
        shell = "sh -s" if self.user == "root" else "sudo -n sh -s"
        argv += [f"{self.user}@{self.host}", f"{shell} {action}"]
        result = subprocess.run(argv, input=SERVER_SCRIPT, text=True, stdout=subprocess.PIPE)
        if action != "state":
            print(result.stdout, end="", flush=True)
        return result

    def state(self):
        result = self.remote("state")
        if result.returncode != 0:
            fail(f"could not check {self.name}; nothing was changed")
        return result.stdout.strip()

    def set_deployed(self, value):
        with sqlite3.connect(self.path) as db:
            db.execute("update servers set last_deploy_at = ? where name = ?", (value, self.name))

    def cli(self, *args):
        sys.stdout.flush()
        return subprocess.run([self.binary, "--data-dir", str(self.workspace), *args]).returncode

    def back(self):
        return self.remote("back").returncode

    def return_to_ovpn(self):
        print("the move did not finish; going back to OVPN", flush=True)
        self.set_deployed(self.deployed)
        for attempt in range(4):
            if attempt:
                time.sleep(15)
            state = self.remote("state")
            if state.returncode == 0 and state.stdout.strip() == "ready":
                fail(f"nothing was changed on {self.name}: it runs OVPN")
            if self.back() == 0:
                fail(f"{self.name} runs OVPN as before")
        fail(f"OVPN may be NOT running on {self.name}: run `server {self.name} --back` as soon as the server answers. "
             "Its log is /opt/ovpn-backups/before-xraykeeper/log")

    def move(self):
        # Everything that can be wrong on this computer is checked while OVPN still runs.
        if forgotten := sorted(name for name in os.environ if name.startswith("OVPN_")):
            fail(f"rename these settings to XRAYKEEPER_* first: {', '.join(forgotten)}")
        if not self.enabled:
            fail(f"{self.name} is out of use; put it back into use with OVPN first, or remove it")
        if self.cli("version") != 0 or self.cli("--dry-run", "deploy", self.name) != 0:
            fail("XrayKeeper cannot prepare this server; nothing was changed")
        state = self.state()
        if state == "interrupted":
            fail(f"an earlier move of {self.name} was interrupted: run `server {self.name} --back`, then move it again")
        if state != "ready":
            fail({"moved": f"{self.name} runs XrayKeeper already", "none": f"no OVPN on {self.name}",
                  "busy": f"another move works on {self.name}",
                  "full": f"less than 512 MB free on {self.name}"}.get(state, f"unexpected answer of {self.name}: {state}"))
        try:
            result = self.remote("switch")
            # The first deploy of this version: the agent that is asked for traffic limits is not there yet.
            self.set_deployed(None)
            # `server init` checks the server, copies the subscriptions and starts the new version.
            done = result.returncode == 0 and self.cli("server", "init", self.name) == 0 and self.remote("finish").returncode == 0
        except KeyboardInterrupt:
            done = False
        if not done:
            self.return_to_ovpn()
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
    os.umask(0o077)
    old, new = args.old.expanduser().absolute(), args.new.expanduser().absolute()
    if args.command == "workspace":
        (move_workspace_back if args.back else move_workspace)(old, new)
        return 0
    target = Server(new, args.name, args.xraykeeper)
    return target.back() if args.back else target.move()


if __name__ == "__main__":
    sys.exit(main())
