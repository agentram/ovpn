"""Tests for scripts/check_artifacts.py: python3 -B -m unittest discover -s tests/ci"""

import gzip
import io
import os
import subprocess
import sys
import tarfile
import tempfile
import unittest
import zipfile

SCRIPT = os.path.join(os.path.dirname(__file__), "..", "..", "scripts", "check_artifacts.py")


def run(paths, env=None):
    merged = dict(os.environ, HOME="/home/builder-account", RUNNER_NAME="", GITHUB_WORKSPACE="/srv/work/project/project")
    merged.update(env or {})
    return subprocess.run([sys.executable, "-I", SCRIPT, *paths], capture_output=True, text=True, env=merged)


class ArtifactCheckTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)

    def write(self, name, data):
        path = os.path.join(self.dir.name, name)
        with open(path, "wb") as handle:
            handle.write(data)
        return path

    def test_clean_files_pass(self):
        self.write("coverage.out", b"mode: atomic\nxraykeeper/internal/cli/stats_cmd.go:20.1,22.2 1 1\n")
        self.write("summary.txt", b"server 192.0.2.10 via 127.0.0.1 and 203.0.113.5; version 1.19.0\n")
        result = run([self.dir.name])
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_environment_paths_and_addresses_fail(self):
        for name, data in {
            "workspace.txt": b"open /srv/work/project/project/internal/cli/x.go\n",
            "home.txt": b"config in /home/builder-account/.xraykeeper\n",
            "mac.txt": b"panic in /Users/someone/git/xraykeeper\n",
            "address.txt": b"connected to 10.20.30.40:22\n",
        }.items():
            with self.subTest(name=name):
                path = self.write(name, data)
                result = run([path])
                self.assertEqual(result.returncode, 1, result.stdout)
                self.assertIn(name, result.stderr)

    def test_files_inside_zip_are_checked(self):
        path = os.path.join(self.dir.name, "release.zip")
        with zipfile.ZipFile(path, "w") as archive:
            archive.writestr("xraykeeper.exe", b"\0built in /Users/someone/git/xraykeeper\0")
        result = run([path])
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("release.zip!xraykeeper.exe", result.stderr)

    def test_binaries_are_checked_for_paths_but_not_addresses(self):
        clean = self.write("clean.bin", b"\0\x01ELF dns 1.1.1.1 /opt/xraykeeper /tmp/xraykeeper-delivery-\0")
        self.assertEqual(run([clean]).returncode, 0)
        dirty = self.write("dirty.bin", b"\0\x01ELF /srv/work/project/project/cmd/xraykeeper\0")
        self.assertEqual(run([dirty]).returncode, 1)

    def test_archive_members_are_checked(self):
        path = os.path.join(self.dir.name, "release.tar.gz")
        with tarfile.open(path, "w:gz") as archive:
            data = b"\0built in /home/builder-account/go\0"
            info = tarfile.TarInfo("xraykeeper")
            info.size = len(data)
            archive.addfile(info, io.BytesIO(data))
        result = run([path])
        self.assertEqual(result.returncode, 1)
        self.assertIn("release.tar.gz!xraykeeper", result.stderr)

    def test_linux_packages_are_checked(self):
        def deb(content):
            packed = io.BytesIO()
            with tarfile.open(fileobj=packed, mode="w:gz") as archive:
                info = tarfile.TarInfo("./usr/bin/xraykeeper")
                info.size = len(content)
                archive.addfile(info, io.BytesIO(content))
            out = b"!<arch>\n"
            for name, part in ((b"debian-binary", b"2.0\n"), (b"control.tar.gz", packed.getvalue()), (b"data.tar.gz", packed.getvalue())):
                out += b"%-16s%-12d%-6d%-6d%-8s%-10d`\n" % (name, 0, 0, 0, b"100644", len(part)) + part + b"\n" * (len(part) % 2)
            return out

        def rpm(content):
            header = b"\x8e\xad\xe8\x01" + bytes(4) + (1).to_bytes(4, "big") + (5).to_bytes(4, "big") + bytes(16 + 5)
            return bytes(96) + header + bytes(-(96 + len(header)) % 8) + header + gzip.compress(content)

        for kind, make in {"deb": deb, "rpm": rpm}.items():
            with self.subTest(kind=kind):
                path = self.write(f"xraykeeper.{kind}", make(b"\0clean program\0"))
                self.assertEqual(run([path]).returncode, 0, run([path]).stderr)
                self.write(f"xraykeeper.{kind}", make(b"\0built in /home/builder-account/go\0"))
                result = run([path])
                self.assertEqual(result.returncode, 1, result.stdout)
                self.assertIn(f"xraykeeper.{kind}!", result.stderr)
                self.write(f"xraykeeper.{kind}", b"\0something else\0")
                self.assertIn("cannot look inside", run([path]).stderr)

    def test_empty_directory_fails(self):
        empty = os.path.join(self.dir.name, "empty")
        os.mkdir(empty)
        self.assertEqual(run([empty]).returncode, 1)


if __name__ == "__main__":
    unittest.main()
