#!/usr/bin/env python3
"""Run the pre-deploy batch gate and remember which commits passed it on this machine.

`make batch-gate` runs this from a checkout with clean tracked files. deploy.py
only deploys a commit recorded here.
"""
import json
import os
from pathlib import Path
import subprocess
import sys

TARGETS = ("check-predeploy", "build", "browser-smoke")
KEEP = 40  # deploy.py looks no further back than this


def receipt():
    return Path.home() / ".local/state/firecontroller/batch-gate.json"


def passed():
    """Commits whose gate passed here, newest first; none when nothing readable is recorded."""
    try:
        commits = json.loads(receipt().read_text())
    except (OSError, ValueError):
        return []
    return [c for c in commits if isinstance(c, str)] if isinstance(commits, list) else []


def record(commit):
    path = receipt()
    path.parent.mkdir(parents=True, exist_ok=True)
    temporary = path.with_name(path.name + ".%d.tmp" % os.getpid())
    temporary.write_text(json.dumps([commit, *(c for c in passed() if c != commit)][:KEEP]))
    os.replace(temporary, path)


def clean_head():
    def git(*args):
        return subprocess.run(["git", *args], check=True, capture_output=True, text=True).stdout.strip()

    if git("status", "--porcelain", "--untracked-files=no"):
        raise SystemExit("batch gate: tracked files have changes; commit them first, so the gate covers one exact commit")
    return git("rev-parse", "HEAD")


def main():
    commit = clean_head()
    for target in TARGETS:
        code = subprocess.run([os.environ.get("MAKE", "make"), target]).returncode
        if code:
            print("batch gate failed at", target, "for", commit, file=sys.stderr)
            return code
    if clean_head() != commit:
        raise SystemExit("batch gate: the checkout moved to another commit during the run; nothing recorded")
    record(commit)
    print("batch gate passed for", commit)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
