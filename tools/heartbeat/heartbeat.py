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

The backup check also leaves its redacted result beside the health mirrors, so
instance health can report a check that stays failed. A deploy runs the new
script with --check-config against the host's settings before it ships.
"""
import argparse
import datetime
import http.client
import json
import math
import os
import re
import stat
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request

MIRROR_STALE_SECONDS = 5 * 60  # same as backuphealth.ReporterMaxAge
MAX_MIRRORS = 8
MAX_MIRROR_BYTES = 8 << 10
INSTANCE_ID = re.compile(r"instance_[0-9a-f]{32}")
MIRROR_NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,122}\.json")
RECORD = "heartbeat.json"  # this script's own result
SKIP_MIRRORS = {"restore-proof.json", "deploy-wait.json", RECORD}  # results that are not a destination's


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


def read_mirror(path):
    # Like backuphealth.ReadMirror, accept only bounded, private regular files.
    # A configured basename must not be able to escape via a symlink or block on a FIFO.
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as f:
        info = os.fstat(f.fileno())
        if (not stat.S_ISREG(info.st_mode) or info.st_mode & 0o077
                or info.st_size > MAX_MIRROR_BYTES):
            raise ValueError("invalid backup mirror")
        raw = f.read(MAX_MIRROR_BYTES + 1)
    if len(raw) > MAX_MIRROR_BYTES:
        raise ValueError("invalid backup mirror")
    try:
        return json.loads(raw.decode("utf-8"))
    except RecursionError:
        raise ValueError("invalid backup mirror") from None


def settings_problems(expected_instance, expected_mirrors):
    """What the backup check needs from the host settings and does not have."""
    if not isinstance(expected_instance, str) or not INSTANCE_ID.fullmatch(expected_instance):
        return ["backup instance not configured or invalid"]
    if (not isinstance(expected_mirrors, list) or not 1 <= len(expected_mirrors) <= MAX_MIRRORS
            or any(not isinstance(name, str) or not MIRROR_NAME.fullmatch(name)
                   or name in SKIP_MIRRORS for name in expected_mirrors)
            or len(set(expected_mirrors)) != len(expected_mirrors)):
        return ["backup mirrors not configured or invalid"]
    return []


def backup_problems(health_dir, now, expected_instance, expected_mirrors):
    """Short labels for unhealthy configured destinations, never directory discovery."""
    problems = settings_problems(expected_instance, expected_mirrors)
    if problems:
        return problems
    for position, filename in enumerate(expected_mirrors, start=1):
        destination = f"destination {position}"
        try:
            mirror = read_mirror(os.path.join(health_dir, filename))
            compared_at = now if now is not None else datetime.datetime.now(datetime.timezone.utc)
            if not isinstance(mirror, dict) or type(mirror.get("version")) is not int or mirror["version"] != 1:
                raise ValueError("invalid backup mirror")
            if mirror.get("instance_id") != expected_instance:
                problems.append(destination + ": wrong backup instance")
                continue
            observed = parse_time(mirror["observed_at"])
            if observed > compared_at:
                problems.append(destination + ": health mirror timestamp is in the future")
                continue
            if (compared_at - observed).total_seconds() > MIRROR_STALE_SECONDS:
                problems.append(destination + ": health mirror stale")
                continue
            snapshot = parse_time(mirror["last_snapshot_at"])
            maximum = mirror["max_age_seconds"]
            if snapshot > observed or type(maximum) is not int or not 60 <= maximum <= 30 * 24 * 60 * 60:
                raise ValueError("invalid backup age")
            age = (compared_at - snapshot).total_seconds()
            if age > maximum:
                problems.append("%s: newest upload %d min old" % (destination, round(age / 60)))
        except FileNotFoundError:
            problems.append(destination + ": health mirror missing")
        except (OSError, ValueError, OverflowError, KeyError, TypeError):
            problems.append(destination + ": unreadable mirror")
    return problems


def record_backup_check(health_dir, problems, now):
    """Leave the result, and since when it has failed, for the daemon's instance health."""
    now = now or datetime.datetime.now(datetime.timezone.utc)
    path = os.path.join(health_dir, RECORD)
    since = None
    if problems:
        since = now
        try:
            since = min(now, parse_time(read_mirror(path)["failing_since"]))
        except (OSError, ValueError, OverflowError, KeyError, TypeError):
            pass  # The last run passed or left no usable result.
    stamp = lambda at: at.strftime("%Y-%m-%dT%H:%M:%SZ") if at else ""
    value = {"version": 1, "observed_at": stamp(now), "failing_since": stamp(since),
             "problem": re.sub(r"[0-9]+ min old", "too old", problems[0]) if problems else ""}
    temporary = None
    try:
        owner = os.stat(health_dir)
        fd, temporary = tempfile.mkstemp(prefix=".heartbeat-", dir=health_dir)
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            json.dump(value, f)
            os.fchown(f.fileno(), owner.st_uid, owner.st_gid)
        os.replace(temporary, path)
        temporary = None
    except OSError:
        pass  # The pings are the check; this only repeats its result locally.
    finally:
        if temporary is not None:
            try:
                os.unlink(temporary)
            except OSError:
                pass


def check_config(path):
    """Whether this version can run with the host's settings. Never prints a value."""
    try:
        with open(path, encoding="utf-8") as f:
            config = json.load(f)
    except FileNotFoundError:
        return 0  # The heartbeat is optional.
    except (OSError, ValueError, RecursionError):
        config = None
    problems = ["settings file unreadable"]
    if isinstance(config, dict):
        problems = []
        if config.get("backup_ping_url"):
            problems = settings_problems(config.get("backup_instance_id"), config.get("backup_mirrors"))
    print("\n".join(problems) or "ok")
    return 3 if problems else 0


def ready_once(url, timeout):
    try:
        with READY_OPENER.open(url, timeout=timeout) as response:
            return response.status == 200
    except (urllib.error.URLError, OSError, ValueError, http.client.HTTPException):
        return False


def elapsed_attempt(operation, timeout, slots=None):
    """Bound elapsed I/O through response headers as well as socket inactivity.

    None means no timely outcome. An outstanding daemon thread can finish, but
    cannot delay the other check or standalone process exit.
    """
    finished = threading.Event()
    result = None
    completed_at = None

    def probe():
        nonlocal result, completed_at
        try:
            if slots is None:
                result = operation()
            else:
                remaining = deadline - time.monotonic()
                if remaining > 0:
                    result = operation(remaining)
        except Exception:
            # Transport failures must not print a configured endpoint.
            pass
        finally:
            completed_at = time.monotonic()
            if slots is not None:
                slots.release()
            finished.set()

    deadline = time.monotonic() + timeout
    if slots is not None:
        if not slots.acquire(timeout=max(0, deadline - time.monotonic())):
            return None
        if time.monotonic() >= deadline:
            slots.release()
            return None
    try:
        threading.Thread(target=probe, daemon=True).start()
    except RuntimeError:
        if slots is not None:
            slots.release()
        return None
    if (not finished.wait(max(0, deadline - time.monotonic()))
            or completed_at > deadline):
        return None
    return result



def ready_attempt(url, timeout, slots=None):
    if slots is None:
        return elapsed_attempt(lambda: ready_once(url, timeout), timeout)
    return elapsed_attempt(lambda remaining: ready_once(url, remaining), timeout, slots)

def ready(url, timeout, retry_seconds, interval):
    """Probe immediately, then bound retries and their socket timeouts by the window.

    When the next interval would exhaust the window, leave up to one probe timeout
    (at most half the remaining window) for a final attempt. Do not accept even a
    successful probe if it returns after the deadline.
    """
    if not math.isfinite(timeout) or timeout <= 0 or not math.isfinite(retry_seconds):
        return False
    if not math.isfinite(interval) or interval < 0:
        return False
    if retry_seconds <= 0:
        return ready_attempt(url, timeout) is True

    deadline = time.monotonic() + retry_seconds
    final_attempt = False
    slots = threading.BoundedSemaphore(2)
    while True:
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            return False
        outcome = ready_attempt(url, min(timeout, remaining), slots=slots)
        if outcome:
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
    if not math.isfinite(timeout) or timeout <= 0:
        return False
    try:
        request = urllib.request.Request(target, data=body.encode("utf-8")[:9000],
                                         method="POST",
                                         headers={"User-Agent": "firecontroller-heartbeat"})
    except ValueError:
        return False

    def send():
        try:
            with PING_OPENER.open(request, timeout=timeout):
                return True
        except ValueError:
            return None
        except (urllib.error.URLError, OSError, http.client.HTTPException):
            return False

    for _ in range(2):
        outcome = elapsed_attempt(send, timeout)
        if outcome is not False:
            # A timeout leaves delivery unknown. Do not post a duplicate.
            return outcome is True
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
    p.add_argument("--check-config", action="store_true", help="only check that the settings suit this version; sends no ping")
    a = p.parse_args(argv)
    if a.check_config:
        return check_config(a.config)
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
        problems = backup_problems(a.health, now, config.get("backup_instance_id"),
                                   config.get("backup_mirrors"))
        sent = ping(url, not problems, "\n".join(problems) or "offsite backups current", a.timeout)
        report["backup"] = {"ok": not problems, "problems": problems, "sent": sent}
        failed = failed or not sent
        record_backup_check(a.health, problems, now)
    print(json.dumps(report))
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
