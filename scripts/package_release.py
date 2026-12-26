#!/usr/bin/env python3
"""Build the files of a release: one archive per system, .deb and .rpm for Linux, and checksums.txt.

Usage: package_release.py --out DIR [--only macos-arm64 ...]

File names carry no version, so https://github.com/agentram/xraykeeper/releases/latest/download/<file>
always gives the newest release. The same tree and Go version give the same bytes.
"""
import argparse
import gzip
import hashlib
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import zipfile

ROOT = Path(__file__).resolve().parents[1]
ASSETS = ROOT / "internal/runtimeassets/assets"
TARGETS = {
    "macos-arm64": ("darwin", "arm64"),
    "macos-amd64": ("darwin", "amd64"),
    "linux-amd64": ("linux", "amd64"),
    "linux-arm64": ("linux", "arm64"),
    "windows-amd64": ("windows", "amd64"),
}


# Built from source by its pinned version; the Go checksum database verifies it.
NFPM = "github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.2"


def linux_packages(target):
    return [f"xraykeeper-{target}.{kind}" for kind in ("deb", "rpm")] if TARGETS[target][0] == "linux" else []


def archive_name(target):
    return f"xraykeeper-{target}{'.zip' if TARGETS[target][0] == 'windows' else '.tar.gz'}"


def go(*args, system="linux", arch="amd64"):
    env = {**os.environ, "GOOS": system, "GOARCH": arch, "CGO_ENABLED": "0"}
    subprocess.run(args, cwd=ROOT, env=env, check=True)


def build(package, out, version, system, arch, *tags):
    go("go", "build", *tags, "-trimpath", f"-ldflags=-s -w -X xraykeeper/internal/version.pinnedVersion={version}",
       "-o", str(out), package, system=system, arch=arch)


def pack(path, files):
    """Write files as (name, content, mode) with fixed times and owners."""
    if path.suffix == ".zip":
        with zipfile.ZipFile(path, "w", zipfile.ZIP_DEFLATED) as archive:
            for name, content, mode in files:
                info = zipfile.ZipInfo(name, (1980, 1, 1, 0, 0, 0))
                info.external_attr, info.compress_type = mode << 16, zipfile.ZIP_DEFLATED
                archive.writestr(info, content)
        return
    with open(path, "wb") as raw, gzip.GzipFile(filename="", fileobj=raw, mode="wb", mtime=0) as packed, \
            tarfile.open(fileobj=packed, mode="w", format=tarfile.USTAR_FORMAT) as archive:
        for name, content, mode in files:
            info = tarfile.TarInfo(name)
            info.size, info.mode = len(content), mode
            archive.addfile(info, io.BytesIO(content))


def package_config(work, version, arch):
    """The settings of nfpm: fixed times, owners and build host, so the same tree gives the same bytes."""
    def file(name, place, mode):
        return {"src": str(work / name), "dst": f"{place}/{name}",
                "file_info": {"mode": mode, "owner": "root", "group": "root", "mtime": "1980-01-01T00:00:00Z"}}
    documents = "/usr/share/doc/xraykeeper"
    return {
        "name": "xraykeeper", "version": version, "arch": arch, "platform": "linux", "mtime": "1980-01-01T00:00:00Z",
        "maintainer": "agentram <37303331+agentram@users.noreply.github.com>", "license": "Apache-2.0",
        "homepage": "https://github.com/agentram/xraykeeper", "section": "net", "priority": "optional",
        "description": "Manage your own Xray servers over SSH, without a web panel",
        "contents": [file("xraykeeper", "/usr/bin", 0o755),
                     *(file(name, documents, 0o644) for name in ("LICENSE", "NOTICE", "THIRD_PARTY_NOTICES.txt"))],
        "overrides": {"deb": {"depends": ["openssh-client"]}, "rpm": {"depends": ["openssh-clients"]}},
        "rpm": {"buildhost": "localhost"},
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--out", required=True, type=Path)
    parser.add_argument("--only", nargs="+", choices=TARGETS, default=list(TARGETS))
    args = parser.parse_args()
    version = (ROOT / "VERSION").read_text().strip()
    out = args.out.resolve()
    if out.exists() and any(out.iterdir()):
        sys.exit(f"{out} is not empty")
    work = out / "work"
    work.mkdir(parents=True)

    # The programs that run on a server are embedded into every command line tool.
    shutil.rmtree(ASSETS, ignore_errors=True)
    for arch in ("amd64", "arm64"):
        for name in ("xraykeeper-agent", "xraykeeper-telegram-bot"):
            build(f"./cmd/{name}", ASSETS / f"linux_{arch}" / name, version, "linux", arch)

    sums = []
    for target in args.only:
        system, arch = TARGETS[target]
        program = "xraykeeper.exe" if system == "windows" else "xraykeeper"
        build("./cmd/xraykeeper", work / program, version, system, arch, "-tags", "runtimeassets")
        go(sys.executable, "scripts/third_party_notices.py", "--out", str(work / "THIRD_PARTY_NOTICES.txt"),
           system=system, arch=arch)
        path = out / archive_name(target)
        pack(path, [
            (program, (work / program).read_bytes(), 0o755),
            ("LICENSE", (ROOT / "LICENSE").read_bytes(), 0o644),
            ("NOTICE", (ROOT / "NOTICE").read_bytes(), 0o644),
            ("THIRD_PARTY_NOTICES.txt", (work / "THIRD_PARTY_NOTICES.txt").read_bytes(), 0o644),
        ])
        made = [path]
        if linux_packages(target):
            for name in ("LICENSE", "NOTICE"):
                shutil.copy(ROOT / name, work / name)
            config = work / "nfpm.yaml"  # JSON is YAML too
            config.write_text(json.dumps(package_config(work, version, arch)))
            for name in linux_packages(target):
                subprocess.run(["go", "run", NFPM, "package", "--config", str(config), "--packager",
                                name.rsplit(".", 1)[1], "--target", str(out / name)], cwd=work, check=True)
                made.append(out / name)
        for path in made:
            sums.append(f"{hashlib.sha256(path.read_bytes()).hexdigest()}  {path.name}\n")
            print(f"{path.name}: {path.stat().st_size / 1e6:.0f} MB")
    (out / "checksums.txt").write_text("".join(sums))
    shutil.rmtree(work)


if __name__ == "__main__":
    main()
