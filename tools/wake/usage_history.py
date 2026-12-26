"""One-time private import and overlap check for the retired PC logger."""

import argparse
import csv
import json
import os
import tempfile
from bisect import bisect_left
from datetime import datetime
from decimal import Decimal
from pathlib import Path


def unix(value):
    return int(datetime.fromisoformat(value).timestamp())


def samples(source):
    with source.open(newline="", encoding="utf-8") as stream:
        for row in csv.DictReader(stream):
            if row["status"] != "ok" or row["limit_id"] != "codex":
                continue
            windows = []
            for label, minutes in (("weekly", 10080), ("five_hour", 300)):
                if row[label + "_left_pct"]:
                    window = dict(minutes=minutes, left=int(Decimal(row[label + "_left_pct"])))
                    reset = row[label + "_reset_utc"]
                    if reset:
                        window["reset"] = unix(reset)
                    windows.append(window)
            yield dict(sampled=unix(row["timestamp_utc"]), windows=windows,
                       balance=row["credit_balance"], has_credits=row["has_credits"] == "true",
                       unlimited=row["unlimited_credits"] == "true",
                       reached=bool(row["limit_reached_type"]) or any(w["left"] == 0 for w in windows))


def import_once(source, directory):
    # The old logger didn't identify the login. Never fill in the current one.
    directory.mkdir(mode=0o700, parents=True, exist_ok=True)
    target = directory / "usage-unassigned.json"
    if target.exists():
        print("Already imported")
        return
    rows = list(samples(source))
    if not rows:
        raise ValueError("No Codex readings")
    with tempfile.NamedTemporaryFile(mode="w", dir=directory) as temp:
        json.dump(rows, temp, separators=(",", ":"))
        temp.flush()
        os.fsync(temp.fileno())
        os.link(temp.name, target)
    print(f"Imported {len(rows)} readings without account identity")


def compare(source, directory):
    old = sorted(samples(source), key=lambda r: r["sampled"])
    times = [r["sampled"] for r in old]
    current = json.loads((directory / "usage.json").read_text())
    matched, different, missing = [], 0, 0
    for item in current:
        stamp = item["sampled"]
        i = bisect_left(times, stamp)
        near = min(old[max(i-1, 0):i+1], key=lambda r: abs(stamp-r["sampled"]), default=None)
        if near is None or abs(stamp-near["sampled"]) > 480:
            missing += 1
            continue
        matched.append(stamp)
        def facts(r):
            return (sorted((w["minutes"], w["left"]) for w in r["windows"]),
                    Decimal(r.get("balance") or "0"), r["has_credits"], r["unlimited"], r["reached"])
        resets = {w["minutes"]: w.get("reset", 0) for w in near["windows"]}
        if facts(near) != facts(item) or any(abs(w.get("reset", 0)-resets.get(w["minutes"], 0)) > 5 for w in item["windows"]):
            different += 1
    hours = (max(matched)-min(matched))/3600 if matched else 0
    print(f"{len(matched)} pairs over {hours:.1f} hours, {different} differ, {missing} without a nearby CSV reading")
    print("Readings up to eight minutes apart may differ. Review differences before retiring the timer.")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("import", "compare"))
    args = parser.parse_args()
    (import_once if args.action == "import" else compare)(
        Path.home() / ".local/share/codex-usage/usage.csv",
        Path.home() / ".local/state/fc-wake")
