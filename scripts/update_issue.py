#!/usr/bin/env python3
"""Keep one open Issue with the report of versions.py. Used by the Version Updates workflow.

Usage: update_issue.py REPORT OWNER/REPOSITORY   (needs gh and GH_TOKEN)

The Issue text is replaced on every run. A comment, which notifies people, is added
only when an update of a component that is open to the Internet fixes a known problem
that was not reported before.
"""

import json
import re
import subprocess
import sys
from pathlib import Path

TITLE = "Version updates"
LABEL = "version-updates"


def marker(text, name):
    match = re.search(rf"<!-- {name}: ?(.*?) ?-->", text)
    return match.group(1).split() if match else []


def plan(report, issue):
    """Return the actions for the report: create, edit, comment or close."""
    outdated = marker(report, "outdated") != ["0"]
    unread = set(marker(report, "unread"))
    if issue is None:
        return [("create", report)] if outdated else []
    # Keep what was reported about a component that could not be read this time, so that the
    # next complete run does not report it as new.
    kept = [e for e in marker(issue["body"], "security") if e.split(":")[0] in unread]
    if kept:
        merged = sorted(set(marker(report, "security")) | set(kept))
        report = re.sub(r"<!-- security: ?.*? ?-->", f"<!-- security: {' '.join(merged)} -->", report)
    if not outdated and not unread:
        return [("edit", report), ("close", "Every pinned version is current.")]
    actions = [("edit", report)]
    new = sorted(set(marker(report, "security")) - set(marker(issue["body"], "security")))
    if new:
        lines = [f"- {name.replace(':', ': ', 1)}" for name in new[:30]]
        if len(new) > 30:
            lines.append(f"- and {len(new) - 30} more")
        actions.append(("comment", "An update now fixes these known problems:\n\n" + "\n".join(lines)))
    return actions


def gh(*args, text=None):
    return subprocess.run(["gh", *args], input=text, check=True, capture_output=True, text=True).stdout


def main():
    report, repository = Path(sys.argv[1]).read_text(), sys.argv[2]
    gh("label", "create", LABEL, "-R", repository, "--force", "--color", "0366D6",
       "--description", "Weekly comparison of the pinned versions with upstream")
    issues = json.loads(gh("issue", "list", "-R", repository, "--label", LABEL, "--state", "open",
                           "--json", "number,body", "--limit", "1"))
    issue = issues[0] if issues else None
    for action, text in plan(report, issue):
        if action == "create":
            gh("issue", "create", "-R", repository, "--title", TITLE, "--label", LABEL, "--body-file", "-", text=text)
        elif action == "close":
            gh("issue", "close", str(issue["number"]), "-R", repository, "--comment", text)
        else:
            gh("issue", action, str(issue["number"]), "-R", repository, "--body-file", "-", text=text)
        print(action)


if __name__ == "__main__":
    main()
