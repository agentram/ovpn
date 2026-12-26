#!/usr/bin/env python3
"""Print the text of a GitHub release: the first sentence of every changelog point and the downloads.

Usage: release_notes.py VERSION [--no-files]
"""
import argparse
from pathlib import Path
import re
import sys

ROOT = Path(__file__).resolve().parents[1]
REPO = "https://github.com/agentram/xraykeeper"
FILES = [
    ("macOS, Apple silicon", "xraykeeper-macos-arm64.tar.gz"),
    ("macOS, Intel", "xraykeeper-macos-amd64.tar.gz"),
    ("Linux, x86-64", "xraykeeper-linux-amd64.tar.gz"),
    ("Linux, ARM64", "xraykeeper-linux-arm64.tar.gz"),
    ("Windows, x86-64", "xraykeeper-windows-amd64.zip"),
]
PACKAGES = [
    ("Debian, Ubuntu, x86-64", "xraykeeper-linux-amd64.deb"),
    ("Debian, Ubuntu, ARM64", "xraykeeper-linux-arm64.deb"),
    ("Fedora, RHEL, x86-64", "xraykeeper-linux-amd64.rpm"),
    ("Fedora, RHEL, ARM64", "xraykeeper-linux-arm64.rpm"),
]


def entry(changelog, version):
    match = re.search(rf"^## {re.escape(version)}\n(.*?)(?=^## |\Z)", changelog, re.M | re.S)
    if not match:
        sys.exit(f"CHANGELOG.md has no entry for {version}")
    return match.group(1).strip()


def first_sentence(text):
    """Cut after the first full stop that is outside `code` and starts a new sentence."""
    code = False
    for index, char in enumerate(text):
        if char == "`":
            code = not code
        elif char in ".!?" and not code and re.match(r"[)\"]?\s+[A-Z`\[]", text[index + 1:]) \
                and not re.search(r"\b(e\.g|i\.e|etc|vs)$", text[:index]):
            return text[:index + 1]
    return text


def absolute(text, version):
    """Links in the changelog are relative to the repository; a release page needs full ones."""
    return re.sub(r"\]\((?!https?:|#)([^)]+)\)", rf"]({REPO}/blob/{version}/\1)", text)


def notes(changelog, version, files=True):
    points = re.split(r"^- ", entry(changelog, version), flags=re.M)
    lines = [f"- {first_sentence(' '.join(point.split()))}" for point in points[1:]]
    if not lines:
        lines = [first_sentence(" ".join(points[0].split()))]
    text = "## What changed\n\n" + "\n".join(lines)
    text += f"\n\n[Full changelog]({REPO}/blob/{version}/CHANGELOG.md)"
    if files:
        text += "\n\n## Download\n\n| Your computer | File |\n| --- | --- |\n"
        text += "\n".join(f"| {system} | [{name}]({REPO}/releases/download/{version}/{name}) |" for system, name in FILES + PACKAGES)
        text += (f"\n\nUnpack the archive or install the package and run `xraykeeper version`. [Quick start]({REPO}#quick-start) · "
                 f"[Update your servers]({REPO}/blob/{version}/docs/upgrades.md). `checksums.txt` has the SHA-256 "
                 "of every file. The programs are not signed by Apple or Microsoft.")
    return absolute(text, version) + "\n"


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("version")
    parser.add_argument("--no-files", action="store_true", help="for releases that have source code only")
    args = parser.parse_args()
    print(notes((ROOT / "CHANGELOG.md").read_text(), args.version, not args.no_files), end="")


if __name__ == "__main__":
    main()
