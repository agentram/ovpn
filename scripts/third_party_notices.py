#!/usr/bin/env python3
"""Write the license notices of everything compiled into the command line tool.

Usage: third_party_notices.py --out FILE

Run it with the GOOS and GOARCH of the build. The programs for a server, which are embedded
into the tool, are always Linux programs. The module lists come from the builds themselves,
so they cannot go stale. A module without a license text
or under the GPL fails the build.
"""
import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import sys

NAMES = re.compile(r"^(licen[cs]e|copying|notice|patents)([.-].*)?$", re.I)
GPL = Path(__file__).with_name("GPL-3.0.txt")


def output(*command, **env):
    return subprocess.run(command, check=True, capture_output=True, text=True, env={**os.environ, **env}).stdout


def strong_copyleft(text):
    """The GPL and the AGPL would put the whole program under their terms. The MPL only names them,
    and the LGPL library in Xray allows static linking."""
    return bool(re.search(r"GNU (Affero )?General Public License", text, re.I)
                and "mozilla public license" not in text.lower() and "links statically or dynamically" not in text)


def license_files(folder):
    return sorted(path for path in Path(folder).iterdir() if path.is_file() and NAMES.match(path.name))


def texts(name, root, packages):
    """The license texts of a module and of the packages in it that carry their own."""
    root = Path(root)
    files = license_files(root)
    if not any(re.match(r"licen[cs]e|copying", path.name, re.I) for path in files):
        sys.exit(f"No license text in {name}")
    folders = {parent for package in packages for parent in [package, *package.parents]
               if parent != root and parent.is_relative_to(root)}
    parts = []
    for path in files + [path for folder in sorted(folders) for path in license_files(folder)]:
        text = path.read_text(encoding="utf-8", errors="replace").strip()
        if strong_copyleft(text):
            sys.exit(f"{name}: {path.relative_to(root)} is under the GPL or the AGPL; the archives cannot be published with it")
        if path.parent != root:
            text = f"{path.parent.relative_to(root)}:\n\n{text}"
        if text not in parts:
            parts.append(text)
    return "\n\n".join(parts)


def modules():
    raw = output("go", "list", "-deps", "-tags", "runtimeassets", "-json=Module,Dir", "./cmd/xraykeeper")
    raw += output("go", "list", "-deps", "-json=Module,Dir", "./cmd/xraykeeper-agent", "./cmd/xraykeeper-telegram-bot", GOOS="linux")
    decoder, position, found = json.JSONDecoder(), 0, {}
    while raw[position:].strip():
        while raw[position].isspace():
            position += 1
        package, position = decoder.raw_decode(raw, position)
        module = package.get("Module")
        if module and not module.get("Main"):
            source = module.get("Replace") or module
            _, packages = found.setdefault(f"{module['Path']} {module['Version']}", (source["Dir"], set()))
            packages.add(Path(package["Dir"]))
    if not found:
        sys.exit("The build has no third-party modules; check the package list")
    root = Path(output("go", "env", "GOROOT").strip())
    for folder in (root, root.parent):
        if (folder / "LICENSE").is_file():
            found[f"Go standard library {output('go', 'env', 'GOVERSION').strip()}"] = (folder, set())
            return found
    sys.exit("No license text for the Go standard library")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--out", required=True)
    args = parser.parse_args()
    parts, grouped = modules(), {}
    for name in sorted(parts, key=str.lower):
        text = texts(name, *parts[name])
        grouped.setdefault(text, []).append(name)
    if any("GNU" in text for text in grouped):
        # The modules carry only the Lesser GPL, which refers to the GPL; both must come with the program.
        grouped[GPL.read_text().strip()] = ["GNU General Public License, version 3"]
    lines = ["Third-party software in XrayKeeper", "",
             "Source code of every Go module: https://proxy.golang.org/<module>/@v/<version>.zip",
             "Source code of XrayKeeper itself: https://github.com/agentram/xraykeeper", ""]
    lines += [f"- {name}" for name in sorted(parts, key=str.lower)]
    for text, names in grouped.items():
        lines += ["", "=" * 78, *names, "=" * 78, "", text]
    Path(args.out).write_text("\n".join(lines) + "\n", encoding="utf-8")
    print(f"{Path(args.out).name}: {len(parts)} components, {len(grouped)} license texts")


if __name__ == "__main__":
    main()
