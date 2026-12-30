#!/usr/bin/env python3
"""Export retained review attempts for a replay recording (docs/review-replay.md).

Run on a private copy of the database and captures, away from the live host:

  python3 -I export.py --database COPY.sqlite --data-dir COPY_DATA \\
      --out PRIVATE_DIR review_attempt_... [...]

The output is private provider content. Record it with
TestRecordReviewReplay, which scrubs it, then delete it.
"""
import argparse
from collections import defaultdict
import json
from pathlib import Path
import re
import shutil
import sqlite3


def normal(line):
    return re.sub(r"[0-9]+", "0", re.sub(r"\b(?=[0-9a-f]*[0-9])(?=[0-9a-f]*[a-f])[0-9a-f]{7,}\b", "h", line.strip()))


def template_lines(captures, pulls):
    """Provider lines that recur word for word across many pull requests of at
    least two repositories: CodeRabbit's own template, not reviewed content."""
    seen = defaultdict(set)
    latest = {}
    for path in captures.glob("review_attempt_*-hosted-*.json"):
        attempt = path.name.split("-hosted-")[0]
        if attempt in pulls and (attempt not in latest or path.stat().st_mtime > latest[attempt].stat().st_mtime):
            latest[attempt] = path
    for attempt, path in latest.items():
        record = json.loads(path.read_text())["record"]
        for kind in ("IssueComments", "Reviews", "ReviewComments"):
            for item in record["snapshot"][kind] or []:
                if item["Author"]["Kind"] == "Bot":
                    for line in set(map(normal, item["Body"].splitlines())):
                        if len(line) < 1000:
                            seen[line].add(pulls[attempt])
    return sorted(line for line, where in seen.items() if len(where) >= 8 and len({repo for repo, _ in where}) >= 2)


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--database", type=Path, required=True)
    p.add_argument("--data-dir", type=Path, required=True)
    p.add_argument("--out", type=Path, required=True)
    p.add_argument("attempts", nargs="+")
    a = p.parse_args()
    db = sqlite3.connect(a.database.absolute().as_uri() + "?mode=ro", uri=True)
    captures = a.data_dir / "hosted-review-captures"
    a.out.mkdir(mode=0o700)
    pulls = {}
    for attempt, anchor in db.execute("SELECT id,anchor_json FROM review_execution_attempts"):
        anchor = json.loads(anchor)
        if anchor:
            pulls[attempt] = (anchor["repository_id"], anchor["pull_number"])
    (a.out / "template-lines.json").write_text(json.dumps(template_lines(captures, pulls)))
    for attempt in a.attempts:
        out = a.out / attempt
        out.mkdir()
        operation, anchor, state = db.execute("SELECT operation_id,anchor_json,state FROM review_execution_attempts WHERE id=?", (attempt,)).fetchone()
        row = db.execute("SELECT body_json FROM review_execution_evidence WHERE attempt_id=?", (attempt,)).fetchone()
        activity = db.execute("SELECT body_json FROM review_activity_evidence WHERE attempt_id=?", (attempt,)).fetchone()
        query = db.execute("SELECT body_json FROM review_hosted_allowance_queries WHERE attempt_id=?", (attempt,)).fetchone()
        reason = db.execute("SELECT reason FROM review_operations WHERE id=?", (operation,)).fetchone()[0]
        facts = {"operation": operation, "attempt": attempt, "anchor": json.loads(anchor) or json.loads(query[0])["anchor"], "state": state, "reason": reason,
                 "evidence": json.loads(row[0]) if row else None, "activity": json.loads(activity[0]) if activity else None,
                 "query": json.loads(query[0]) if query else None}
        (out / "facts.json").write_text(json.dumps(facts))
        for path in captures.glob(attempt + "-hosted-*.json"):
            shutil.copy(path, out / path.name)
        print(attempt, state, reason, len(list(out.iterdir())) - 1, "captures")


if __name__ == "__main__":
    main()
