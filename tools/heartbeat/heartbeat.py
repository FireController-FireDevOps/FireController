#!/usr/bin/env python3
"""Dead-man heartbeats for an external monitor such as healthchecks.io.

Every run sends two pings, each to its own check:

- reachability: the configured public /readyz answered 200 directly, so the host, its network,
  TLS, the proxy and the controller are up. Otherwise, after retrying for
  --ready-retry-seconds (a deploy's pod swap takes a few seconds), /fail.
- backup: every offsite destination mirror is fresh and its newest uploaded
  snapshot is within that destination's own maximum age. Otherwise /fail.

When the host or its network is down no ping arrives, and the monitor alerts
after its grace time. The configuration file holds the two ping URLs and is
owner-private; without it the run does nothing. Ping URLs must be direct
HTTPS endpoints and are never printed. Redirects are not followed.
No model or provider calls.
"""
import argparse
import datetime
import glob
import http.client
import json
import os
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

MIRROR_STALE_SECONDS = 15 * 60  # the backup-health publisher refreshes every minute
SKIP_MIRRORS = {"restore-proof.json"}  # instance health owns the weekly proof


class NoRedirect(urllib.request.HTTPRedirectHandler):
    """Use only the direct result from the configured endpoint."""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


READY_OPENER = urllib.request.build_opener(NoRedirect())
PING_OPENER = urllib.request.build_opener(NoRedirect())


def parse_time(value):
    head, _, frac = str(value).rstrip("Z").partition(".")
    parsed = datetime.datetime.strptime(head, "%Y-%m-%dT%H:%M:%S").replace(tzinfo=datetime.timezone.utc)
    return parsed + datetime.timedelta(microseconds=int((frac + "000000")[:6]) if frac else 0)


def backup_problems(health_dir, now):
    """Short labels for stale or missing offsite destinations; empty when healthy."""
    problems = []
    paths = sorted(p for p in glob.glob(os.path.join(health_dir, "*.json")) if os.path.basename(p) not in SKIP_MIRRORS)
    if not paths:
        return ["no offsite mirrors"]
    for path in paths:
        name = os.path.basename(path)[:-5]
        try:
            with open(path, encoding="utf-8") as f:
                mirror = json.load(f)
            if not isinstance(mirror, dict):
                raise ValueError("backup mirror must be a JSON object")
            label = str(mirror.get("label") or name)[:40]
            if (now - parse_time(mirror["observed_at"])).total_seconds() > MIRROR_STALE_SECONDS:
                problems.append(label + ": health mirror stale")
                continue
            age = (now - parse_time(mirror["last_snapshot_at"])).total_seconds()
            if age > int(mirror["max_age_seconds"]):
                problems.append("%s: newest upload %d min old" % (label, round(age / 60)))
        except (OSError, ValueError, OverflowError, KeyError, TypeError):
            problems.append(name + ": unreadable mirror")
    return problems


def ready_once(url, timeout):
    try:
        with READY_OPENER.open(url, timeout=timeout) as response:
            return response.status == 200
    except (urllib.error.URLError, OSError, ValueError, http.client.HTTPException):
        return False


def ready(url, timeout, retry_seconds, interval):
    """Probe immediately, then bound retries and their socket timeouts by the window.

    When the next interval would exhaust the window, leave up to one probe timeout
    (at most half the remaining window) for a final attempt. Do not accept even a
    successful probe if it returns after the deadline.
    """
    if retry_seconds <= 0:
        return ready_once(url, timeout)

    deadline = time.monotonic() + retry_seconds
    final_attempt = False
    while True:
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            return False
        if ready_once(url, min(timeout, remaining)):
            return time.monotonic() <= deadline
        remaining = deadline - time.monotonic()
        if final_attempt or remaining <= 0:
            return False
        if interval >= remaining:
            final_attempt = True
            time.sleep(remaining - min(timeout, remaining / 2))
        else:
            time.sleep(interval)


def ping(url, ok, body, timeout):
    """Send one ping; a failed ping is reported but the other check still runs."""
    if not isinstance(url, str) or any(c.isspace() or ord(c) < 32 or ord(c) == 127 for c in url):
        return False
    try:
        parsed = urllib.parse.urlsplit(url)
        if (parsed.scheme != "https" or not parsed.hostname or parsed.username is not None
                or parsed.password is not None or parsed.fragment):
            return False
        _ = parsed.port  # Reject invalid port syntax before urllib opens a connection.
        target = url if ok else parsed._replace(path=parsed.path.rstrip("/") + "/fail").geturl()
    except ValueError:
        return False
    for _ in range(2):
        try:
            request = urllib.request.Request(target, data=body.encode("utf-8")[:9000],
                                             method="POST",
                                             headers={"User-Agent": "firecontroller-heartbeat"})
            with PING_OPENER.open(request, timeout=timeout):
                return True
        except ValueError:
            return False
        except (urllib.error.URLError, OSError, http.client.HTTPException):
            continue
    return False


def main(argv=None, now=None):
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--config", required=True, help="owner-private JSON with reachability_ping_url and backup_ping_url")
    p.add_argument("--health", required=True, help="directory of redacted offsite health mirrors")
    p.add_argument("--readyz", required=True, help="public readiness URL")
    p.add_argument("--timeout", type=float, default=10)
    p.add_argument("--ready-retry-seconds", type=float, default=45,
                   help="keep retrying /readyz this long before sending the reachability /fail ping")
    p.add_argument("--ready-retry-interval", type=float, default=15)
    a = p.parse_args(argv)
    try:
        with open(a.config, encoding="utf-8") as f:
            config = json.load(f)
    except FileNotFoundError:
        print(json.dumps({"state": "not_configured"}))
        return 0
    report = {}
    failed = False
    url = config.get("reachability_ping_url", "")
    if url:
        up = ready(a.readyz, a.timeout, a.ready_retry_seconds, a.ready_retry_interval)
        sent = ping(url, up, "readyz ok" if up else "readyz did not answer 200", a.timeout)
        report["reachability"] = {"ok": up, "sent": sent}
        failed = failed or not sent
    url = config.get("backup_ping_url", "")
    if url:
        backup_now = now if now is not None else datetime.datetime.now(datetime.timezone.utc)
        problems = backup_problems(a.health, backup_now)
        sent = ping(url, not problems, "\n".join(problems) or "offsite backups current", a.timeout)
        report["backup"] = {"ok": not problems, "problems": problems, "sent": sent}
        failed = failed or not sent
    print(json.dumps(report))
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
