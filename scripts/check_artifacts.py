#!/usr/bin/env python3
"""Fail when files meant for upload carry data about the build environment.

Checked in every file, including binaries and files inside .tar.gz, .zip, .deb and .rpm:
the runner's home, workspace, temp and tool-cache paths, its host name, and
macOS or Linux home-directory paths of a workstation. Text files are also
checked for IPv4 addresses outside loopback and the documentation ranges.

Usage: check_artifacts.py PATH...   (directories are scanned recursively)
"""

import gzip
import io
import ipaddress
import os
import re
import socket
import struct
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


def deb_parts(data):
    """Give the files of an ar archive, which a .deb is."""
    if not data.startswith(b"!<arch>\n"):
        raise ValueError("not an ar archive")
    at = 8
    while at < len(data):
        name, size = data[at:at + 16].decode().strip().rstrip("/"), int(data[at + 48:at + 58])
        yield name, data[at + 60:at + 60 + size]
        at += 60 + size + size % 2


def rpm_payload(data):
    """Give the cpio archive of an .rpm: it follows a lead of 96 bytes, the signature and the header."""
    at = 96
    for padded in (True, False):
        if data[at:at + 3] != b"\x8e\xad\xe8":
            raise ValueError("no rpm header")
        entries, size = struct.unpack(">II", data[at + 8:at + 16])
        at += 16 + entries * 16 + size
        if padded:
            at += -at % 8
    return gzip.decompress(data[at:])


def scan_tar(name, data, markers):
    found = []
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as archive:
        for member in archive.getmembers():
            if member.isfile():
                found += findings(f"{name}!{member.name}", archive.extractfile(member).read(), markers)
    return found


def scan_package(path, data, markers):
    """Scan a Linux package. One that cannot be opened fails, so another compression is never missed."""
    found = findings(path, data, markers)
    try:
        if path.endswith(".rpm"):
            return found + findings(f"{path}!payload", rpm_payload(data), markers)
        for name, part in deb_parts(data):
            found += scan_tar(f"{path}!{name}", part, markers) if ".tar" in name else findings(f"{path}!{name}", part, markers)
    except (ValueError, OSError, EOFError, struct.error, tarfile.TarError) as error:
        found.append(f"{path}: cannot look inside: {error}")
    return found


def scan_file(path, markers):
    if path.endswith(".zip"):
        with zipfile.ZipFile(path) as archive:
            return [line for name in archive.namelist() for line in findings(f"{path}!{name}", archive.read(name), markers)]
    with open(path, "rb") as handle:
        data = handle.read()
    if path.endswith((".tar.gz", ".tgz")):
        return scan_tar(path, data, markers)
    if path.endswith((".deb", ".rpm")):
        return scan_package(path, data, markers)
    return findings(path, data, markers)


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
