#!/usr/bin/env python3
"""Fail when files meant for upload carry data about the build environment.

Checked in every file, including binaries and files inside .tar.gz and .zip archives:
the runner's home, workspace, temp and tool-cache paths, its host name, and
macOS or Linux home-directory paths of a workstation. Text files are also
checked for IPv4 addresses outside loopback and the documentation ranges.

Usage: check_artifacts.py PATH...   (directories are scanned recursively)
"""

import ipaddress
import os
import re
import socket
import sys
import tarfile
import zipfile

ALLOWED_NETWORKS = [ipaddress.ip_network(n) for n in (
    "127.0.0.0/8", "0.0.0.0/32", "192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24",
)]
IPV4 = re.compile(rb"(?<![\d.])(\d{1,3}(?:\.\d{1,3}){3})(?![\d.])")
GENERIC_MARKERS = [b"/home/runner", b"/Users/", b"/var/folders/", b"D:\\a\\", b"C:\\Users\\"]
ENV_PATHS = ("GITHUB_WORKSPACE", "RUNNER_TEMP", "RUNNER_TOOL_CACHE", "RUNNER_WORKSPACE", "HOME")


def environment_markers():
    markers = list(GENERIC_MARKERS)
    for key in ENV_PATHS:
        value = os.environ.get(key, "").strip()
        # A bare "/" or a very short value would match everything.
        if len(value) >= 6 and value.startswith("/"):
            markers.append(value.encode())
    for value in (os.environ.get("RUNNER_NAME", ""), socket.gethostname()):
        value = value.strip()
        if len(value) >= 6 and value.lower() not in ("localhost", "localhost.localdomain"):
            markers.append(value.encode())
    return sorted(set(markers))


def is_text(data):
    if b"\0" in data[:8192]:
        return False
    try:
        data.decode("utf-8")
    except UnicodeDecodeError:
        return False
    return True


def findings(name, data, markers):
    found = []
    for marker in markers:
        if marker in data:
            found.append(f"{name}: environment value {marker.decode(errors='replace')!r}")
    if is_text(data):
        for match in IPV4.finditer(data):
            raw = match.group(1).decode()
            try:
                address = ipaddress.ip_address(raw)
            except ValueError:
                continue
            if not any(address in network for network in ALLOWED_NETWORKS):
                found.append(f"{name}: address {raw}")
    return found


def scan_file(path, markers):
    if path.endswith((".tar.gz", ".tgz")):
        found = []
        with tarfile.open(path, "r:gz") as archive:
            for member in archive.getmembers():
                if member.isfile():
                    found += findings(f"{path}!{member.name}", archive.extractfile(member).read(), markers)
        return found
    if path.endswith(".zip"):
        with zipfile.ZipFile(path) as archive:
            return [line for name in archive.namelist() for line in findings(f"{path}!{name}", archive.read(name), markers)]
    with open(path, "rb") as handle:
        return findings(path, handle.read(), markers)


def main(paths):
    if not paths:
        print(__doc__.strip(), file=sys.stderr)
        return 2
    markers = environment_markers()
    found, scanned = [], 0
    for root in paths:
        files = [root] if os.path.isfile(root) else [
            os.path.join(directory, name) for directory, _, names in os.walk(root) for name in names
        ]
        if not files:
            print(f"artifact check: nothing to scan in {root}", file=sys.stderr)
            return 1
        for path in sorted(files):
            scanned += 1
            found += scan_file(path, markers)
    if found:
        print("artifact check failed: environment data found", file=sys.stderr)
        for line in found:
            print(f"- {line}", file=sys.stderr)
        return 1
    print(f"artifact check passed: {scanned} files")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
