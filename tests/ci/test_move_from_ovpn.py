import importlib.util
import os
import pathlib
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

PATH = pathlib.Path(__file__).resolve().parents[2] / "scripts/move-from-ovpn.py"
spec = importlib.util.spec_from_file_location("move_from_ovpn", PATH)
move = importlib.util.module_from_spec(spec)
spec.loader.exec_module(move)

# A docker that keeps its containers and volumes in files. STOP_FAILS cuts `compose stop` halfway.
DOCKER = r"""#!/bin/sh
s=$STUB
echo "$*" >>"$s/calls"
case "$*" in
  "ps --format"*) cat "$s/running" ;;
  "ps -a --format"*) cat "$s/all" ;;
  "ps -aq"*) grep '^xraykeeper-' "$s/all" || true ;;
  "rm -f"*) grep -v '^xraykeeper-' "$s/all" >"$s/t"; cp "$s/t" "$s/all"; cp "$s/t" "$s/running" ;;
  "volume inspect"*) [ -d "$s/volumes/$3" ] || exit 1; echo "$s/volumes/$3" ;;
  "volume create"*) for v; do :; done; mkdir -p "$s/volumes/$v" ;;
  "volume rm"*) [ -z "$RM_FAILS" ] || exit 1; rm -r "$s/volumes/$3" ;;
  compose*stop) if [ -n "$STOP_FAILS" ]; then echo ovpn-agent >"$s/running"; exit 1; fi; : >"$s/running" ;;
  compose*up*) grep '^ovpn-' "$s/all" >"$s/running" ;;
esac
"""


def workspace(root):
    folder = root / "my home" / ".ovpn"
    folder.mkdir(parents=True)
    (folder / "secret.key").write_text("k")
    (folder / "secret.key").chmod(0o600)
    with sqlite3.connect(folder / "ovpn.db") as db:
        db.execute("create table servers (name text, host text, ssh_user text, ssh_port int, ssh_identity_file text,"
                   " ssh_known_hosts_file text, last_deploy_at text, enabled int)")
        db.execute("insert into servers values ('home', '192.0.2.10', 'root', 22, '~/.ssh/id', ?, '2026-01-01', 1)",
                   (f"{folder}/known_hosts",))
    return folder


class WorkspaceTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.old = workspace(pathlib.Path(tmp.name).resolve())
        self.new = self.old.with_name(".xraykeeper")
        for patch in (mock.patch.object(move, "running", return_value=[]), mock.patch("builtins.print")):
            patch.start()
            self.addCleanup(patch.stop)

    def test_sees_the_programs_that_use_a_workspace(self):
        mock.patch.stopall()
        ps = "S /Applications/XrayKeeper Desk.app/Contents/MacOS/xraykeeper-desk\nS xraykeeper-work\nZ ovpn\nS bash\n"
        with mock.patch.object(move.subprocess, "run", return_value=mock.Mock(stdout=ps)):
            self.assertEqual(move.running(), ["xraykeeper-desk", "xraykeeper-work"])

    def test_moves_and_returns_twice(self):
        for _ in range(2):
            move.move_workspace(self.old, self.new)
            self.assertEqual(self.old.read_text(), move.MARKER)
            self.assertFalse((self.new / "ovpn.db").exists())
            with sqlite3.connect(self.new / "xraykeeper.db") as db:
                self.assertEqual(db.execute("select ssh_known_hosts_file from servers").fetchone()[0], f"{self.new}/known_hosts")
            self.assertEqual((self.new / "secret.key").stat().st_mode & 0o777, 0o600)
            with self.assertRaises(SystemExit):
                move.move_workspace(self.old, self.new)
            move.move_workspace_back(self.old, self.new)
            self.assertTrue((self.old / "ovpn.db").is_file())

    def test_paths_from_the_home_folder(self):
        with sqlite3.connect(self.old / "ovpn.db") as db:
            db.execute("update servers set ssh_known_hosts_file = '~/.ovpn/known_hosts'")
        with mock.patch.object(move.Path, "home", return_value=self.old.parent):
            move.move_workspace(self.old, self.new)
        with sqlite3.connect(self.new / "xraykeeper.db") as db:
            self.assertEqual(db.execute("select ssh_known_hosts_file from servers").fetchone()[0], "~/.xraykeeper/known_hosts")


class ServerDecisionTest(unittest.TestCase):
    """Only a move that this run began may go back to OVPN."""

    failing = None  # the CLI command that fails

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        old = workspace(pathlib.Path(tmp.name).resolve())
        (old / "ovpn.db").rename(old / "xraykeeper.db")
        self.server = move.Server(old, "home", "xraykeeper")
        self.actions = []
        self.results = {}

        def remote(action):
            self.actions.append(action)
            result = self.results.get(action, (0, ""))
            code, out = result.pop(0) if isinstance(result, list) else result
            return subprocess.CompletedProcess([], code, stdout=out)
        clean = {k: v for k, v in os.environ.items() if not k.startswith("OVPN_")}
        for patch in (mock.patch.object(self.server, "remote", remote), mock.patch.object(self.server, "cli", lambda *a: self.cli(*a)),
                      mock.patch.dict(os.environ, clean, clear=True), mock.patch.object(move.time, "sleep"), mock.patch("builtins.print")):
            patch.start()
            self.addCleanup(patch.stop)

    def cli(self, *args):
        return 1 if self.failing in args else 0

    def test_does_not_touch_a_server_that_is_not_ready(self):
        for state in ("moved", "interrupted", "none", "full", "busy", "surprise"):
            self.actions.clear()
            self.results["state"] = (0, state)
            with self.assertRaises(SystemExit):
                self.server.move()
            self.assertEqual(self.actions, ["state"], state)
        self.actions.clear()
        self.results["state"] = (255, "")
        with self.assertRaises(SystemExit):
            self.server.move()
        self.assertEqual(self.actions, ["state"])

    def test_checks_this_computer_first(self):
        with mock.patch.dict(os.environ, {"OVPN_SECRET_KEY": "x"}), self.assertRaises(SystemExit):
            self.server.move()
        self.failing = "deploy"
        with self.assertRaises(SystemExit):
            self.server.move()
        self.assertEqual(self.actions, [])

    def test_returns_after_a_failure(self):
        self.results["state"] = [(0, "ready\n"), (0, "interrupted\n")]
        self.failing = "init"
        with self.assertRaisesRegex(SystemExit, "runs OVPN as before"):
            self.server.move()
        self.assertEqual(self.actions, ["state", "switch", "state", "back"])
        with sqlite3.connect(self.server.path) as db:
            self.assertEqual(db.execute("select last_deploy_at from servers").fetchone()[0], "2026-01-01")
        self.results.update(state=[(0, "ready\n")] + [(255, "")] * 4, back=(255, ""))
        with self.assertRaisesRegex(SystemExit, "NOT running"):
            self.server.move()

    def test_a_switch_that_never_started_is_no_alarm(self):
        self.results.update(state=(0, "ready\n"), switch=(255, ""))
        with self.assertRaisesRegex(SystemExit, "nothing was changed"):
            self.server.move()
        self.assertEqual(self.actions, ["state", "switch", "state"])

    def test_moves(self):
        self.results["state"] = (0, "ready\n")
        self.server.move()
        self.assertEqual(self.actions, ["state", "switch", "finish"])


@unittest.skipUnless(sys.platform == "linux", "the server script uses GNU tools")
class ServerScriptTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = root = pathlib.Path(tmp.name).resolve()
        self.script = move.SERVER_SCRIPT
        for folder in ("/opt/", "/etc/", "/usr/local/", "/var/"):
            self.script = self.script.replace(folder, f"{root}{folder}")
        for path, text in {
            "opt/ovpn/docker-compose.yml": "services:\n", "opt/ovpn/certs/fullchain.pem": "old",
            "opt/ovpn/delivery/invites/a": "claimed", "stub/running": "ovpn-xray\novpn-agent\novpn-prometheus\n",
            "stub/all": "ovpn-xray\novpn-agent\novpn-prometheus\n", "stub/volumes/ovpn_ovpn-agent-data/stats.db": "counters",
            "stub/volumes/ovpn_ovpn-agent-data/agent.token": "token", "stub/volumes/ovpn_ovpn-agent-data/stats.db-wal": "old",
            "etc/letsencrypt/renewal-hooks/deploy/ovpn-camouflage-cert.sh":
                f'domain="ovpn-web.example.test"\ncert_dir="{root}/opt/ovpn/certs"\ndocker ps | grep -qx ovpn-xray\n',
            "bin/docker": DOCKER,
        }.items():
            (root / path).parent.mkdir(parents=True, exist_ok=True)
            (root / path).write_text(text)
        (root / "bin/docker").chmod(0o755)
        for name in ("etc/ssh/sshd_config.d", "etc/systemd/system", "usr/local/sbin", "var/lib"):
            (root / name).mkdir(parents=True, exist_ok=True)
        # Timers are not part of the test.
        (root / "bin/systemctl").write_text("#!/bin/sh\ncase $1 in is-*) exit 1 ;; esac\n")
        (root / "bin/systemctl").chmod(0o755)

    def run_script(self, action, **env):
        result = subprocess.run(["sh", "-s", action], input=self.script, text=True, capture_output=True,
                                env={"PATH": f"{self.root}/bin:{os.environ['PATH']}", "STUB": f"{self.root}/stub", **env})
        return result.returncode, result.stdout.strip()

    def read(self, path):
        return (self.root / path).read_text()

    def install(self):
        """What `server init` leaves behind."""
        (self.root / "opt/xraykeeper/docker-compose.yml").write_text("services:\n")
        (self.root / "opt/xraykeeper/delivery/invites").mkdir(parents=True)
        for name in ("all", "running"):
            with (self.root / "stub" / name).open("a") as f:
                f.write("xraykeeper-xray\n")

    def test_there_and_back(self):
        root = self.root
        early = root / "opt/xraykeeper/delivery/bundles"  # subscriptions that arrived before the move
        early.mkdir(parents=True)
        self.assertEqual(self.run_script("state"), (0, "ready"))
        code, out = self.run_script("switch")
        self.assertEqual(code, 0, self.read("opt/ovpn-backups/before-xraykeeper/log"))
        self.assertIn("monitoring was on", out)
        self.assertEqual(self.run_script("state"), (0, "interrupted"))
        self.assertEqual(self.read("stub/volumes/xraykeeper_xraykeeper-agent-data/stats.db"), "counters")
        hook = self.read("etc/letsencrypt/renewal-hooks/deploy/xraykeeper-camouflage-cert.sh")
        self.assertIn('domain="ovpn-web.example.test"', hook)
        self.assertIn("/opt/xraykeeper/certs", hook)
        self.assertIn("grep -qx xraykeeper-xray", hook)
        self.install()
        self.assertEqual(self.run_script("finish")[0], 0)
        self.assertEqual(self.run_script("state"), (0, "moved"))
        self.assertEqual(self.read("opt/xraykeeper/delivery/invites/a"), "claimed")

        (root / "stub/volumes/xraykeeper_xraykeeper-agent-data/stats.db").write_text("more")
        (root / "stub/volumes/xraykeeper_xraykeeper-agent-data/stats.db-wal").unlink()
        cert = root / "opt/xraykeeper/certs/fullchain.pem"
        cert.write_text("renewed")
        later = cert.stat().st_mtime + 60
        os.utime(cert, (later, later))
        self.assertEqual(self.run_script("back")[0], 0, self.read("opt/ovpn-backups/before-xraykeeper/log"))
        self.assertEqual(self.read("stub/volumes/ovpn_ovpn-agent-data/stats.db"), "more")
        self.assertEqual(sorted(p.name for p in (root / "stub/volumes/ovpn_ovpn-agent-data").iterdir()), ["agent.token", "stats.db"])
        self.assertEqual(self.read("opt/ovpn/certs/fullchain.pem"), "renewed")
        self.assertIn("ovpn-xray", self.read("stub/running"))
        self.assertTrue((root / "etc/letsencrypt/renewal-hooks/deploy/ovpn-camouflage-cert.sh").is_file())
        self.assertFalse((root / "etc/letsencrypt/renewal-hooks/deploy/xraykeeper-camouflage-cert.sh").exists())
        self.assertEqual(self.run_script("state"), (0, "ready"))
        self.assertNotEqual(self.run_script("back")[0], 0)
        self.assertEqual(self.run_script("switch")[0], 0)

    def test_counters_that_could_not_be_copied_are_kept(self):
        self.assertEqual(self.run_script("switch")[0], 0)
        self.install()
        self.run_script("finish")
        data = self.root / "stub/volumes/xraykeeper_xraykeeper-agent-data/stats.db"
        data.write_text("more")
        real = self.script
        self.script = real.replace('if mkdir "$to/.back" && cp', 'if false && cp')
        self.assertNotEqual(self.script, real)
        code, out = self.run_script("back")
        self.assertNotEqual(code, 0)
        self.assertIn("traffic counters", out)
        self.assertIn("ovpn-xray", self.read("stub/running"))
        self.assertEqual(data.read_text(), "more")
        self.script = real
        before = len(self.read("stub/calls"))
        self.assertEqual(self.run_script("back")[0], 0)
        self.assertEqual(self.read("stub/volumes/ovpn_ovpn-agent-data/stats.db"), "more")
        self.assertIn("stop ovpn-agent", self.read("stub/calls")[before:])
        self.assertIn("ovpn-agent", self.read("stub/running"))

    def test_interrupted_stop_can_be_repaired(self):
        self.assertNotEqual(self.run_script("switch", STOP_FAILS="1")[0], 0)
        self.assertEqual(self.run_script("state"), (0, "interrupted"))
        self.assertEqual(self.run_script("back")[0], 0)
        self.assertEqual(self.read("stub/running").split(), ["ovpn-xray", "ovpn-agent", "ovpn-prometheus"])
        self.assertEqual(self.read("stub/volumes/ovpn_ovpn-agent-data/stats.db"), "counters")
        self.assertIn("--profile monitoring up", self.read("stub/calls"))

    def test_a_detail_does_not_keep_ovpn_from_starting(self):
        self.assertEqual(self.run_script("switch")[0], 0)
        self.install()
        self.run_script("finish")
        data = self.root / "stub/volumes/xraykeeper_xraykeeper-agent-data/stats.db"
        data.write_text("more")
        code, out = self.run_script("back", RM_FAILS="1")
        self.assertNotEqual(code, 0)
        self.assertIn("the new volume", out)
        self.assertIn("ovpn-xray", self.read("stub/running"))
        self.assertEqual(self.run_script("state"), (0, "interrupted"))
        self.assertTrue(data.is_file())
        # OVPN counts again since then: a second run must not replace its counters.
        (self.root / "stub/volumes/ovpn_ovpn-agent-data/stats.db").write_text("even more")
        self.assertEqual(self.run_script("back")[0], 0)
        self.assertEqual(self.read("stub/volumes/ovpn_ovpn-agent-data/stats.db"), "even more")
        self.assertEqual(self.run_script("state"), (0, "ready"))


if __name__ == "__main__":
    unittest.main()
