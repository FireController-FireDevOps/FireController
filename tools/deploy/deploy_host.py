#!/usr/bin/env python3
"""Host side of the fixed FireController deploy. Run by deploy.py, not by hand.

Steps, all under one deploy lock, the helper-generation lease and the shared
backup phase lock (managed backups and the offsite batch wait while a deploy
holds it):

1. Snapshot the live database (SQLite online backup) as the rollback point.
2. Rehearse the new binary's migrations on a copy of that snapshot, replay the
   retained review captures with it (docs/review-replay.md), and start and use
   it there once (docs/hosting.md#trial-start).
3. Stage the immutable helper generation and reconcile both stable role wrappers, keeping the verified old selection.
4. Drain and replace the deployment image (kubernetes.py), then verify.
"""
import argparse
import contextlib
import fcntl
import hashlib
import json
import math
import os
from pathlib import Path, PurePosixPath
import re
import select
import shutil
import signal
import sqlite3
import stat
import struct
import subprocess
import sys
import tempfile
import time
import urllib.request
import uuid

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import helper_generation

DATA_DB = Path("/var/lib/firecontroller/data/firecontroller.sqlite")
SNAPSHOTS = Path("/var/lib/firecontroller/predeploy")
WORK = Path("/var/lib/firecontroller/predeploy-work")
HELPER_RELEASES = Path("/var/lib/firecontroller/operator-offsite-v1/releases")
PHASE_LOCK = Path("/var/lib/firecontroller/operator-offsite-v1/coordination/phase.lock")
HELPER_ROOT = HELPER_RELEASES.parent
HELPER_LAUNCHER = HELPER_ROOT / "helper_generation.py"
HELPER_SELECTOR = HELPER_ROOT / "helper-generation.json"
DEPLOY_LOCK = Path("/root/firecontroller-deploy/deploy.lock")
INSTANCE_FILE = None  # required setting instance_file
CREDENTIAL = Path("/var/lib/firecontroller/data/bootstrap-admin.token")
URL = None  # required setting url
DROPINS = {
    "offsite-batch": Path("/etc/systemd/system/firecontroller-offsite-batch.service.d/60-backup-phase.conf"),
}
HELPER_UNITS = {
    "offsite-batch": "firecontroller-offsite-batch.service",
}
KEEP_SNAPSHOTS = 2
SNAPSHOT_COPY_TIMEOUT_SECONDS = 300
KUBECTL_COMMAND = ["k3s", "kubectl"]
NAMESPACE = "firecontroller"
DEPLOYMENT = "firecontroller"
KUBECTL = KUBECTL_COMMAND + ["-n", NAMESPACE]
SHA = re.compile(r"[0-9a-f]{40}")
HEX64 = re.compile(r"[0-9a-f]{64}")


class DeployError(RuntimeError):
    pass


def log(event, **fields):
    print(json.dumps({"time": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "event": event, **fields}), flush=True)


def sha256(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


WAIT_PROGRESS_SECONDS = 60
WAIT_ALERT_SECONDS = 45 * 60
BACKUP_CANCEL_GRACE_SECONDS = 30


class BackupCancellation:
    def __init__(self, path, enabled):
        self.path = path
        self.enabled = enabled
        self.fd = None
        self.deadline = None

    def update(self, now):
        if not self.enabled:
            return
        if self.deadline is None:
            self.fd = os.open(self.path, os.O_RDWR | os.O_NOFOLLOW | os.O_NONBLOCK)
            info, named = os.fstat(self.fd), self.path.lstat()
            if not stat.S_ISREG(info.st_mode) or not os.path.samestat(info, named):
                raise DeployError("backup phase lease changed before cancellation request")
            # This is a distinct byte lock on the phase inode, independent of
            # the storage flock and the restore-proof OFD lock on the selector.
            region = struct.pack("@hhqqi0q", fcntl.F_WRLCK, os.SEEK_SET, 0, 1, 0)
            fcntl.fcntl(self.fd, helper_generation.F_OFD_SETLK, region)
            self.deadline = now + BACKUP_CANCEL_GRACE_SECONDS
            log("backup_cancellation_requested", settle_seconds=BACKUP_CANCEL_GRACE_SECONDS)
        elif self.fd is not None and now >= self.deadline:
            self.close()
            log("backup_cancellation_grace_elapsed", action="wait_for_custody")

    def close(self):
        if self.fd is not None:
            os.close(self.fd)
            self.fd = None


def flock_wait(path, *, lease=None, input_fd=None, started=None, backup_cancellation=None):
    """Acquire the existing inode. Only backup custody is allowed to queue."""
    fd = os.open(path, os.O_RDWR | os.O_NOFOLLOW | os.O_NONBLOCK)
    f = os.fdopen(fd, "r+")
    before = time.monotonic()
    try:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            raise DeployError("custody lock is not a regular file: " + str(path))
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            if lease is None:
                raise DeployError("another host deploy holds " + str(path)) from None
            wait_for_custody(fd, lease, before, started if started is not None else before,
                             input_fd, backup_cancellation)
        if lease is not None:
            log("custody_acquired", lease=lease, seconds=round(time.monotonic() - before, 2))
        return f
    except BaseException:
        f.close()
        raise


def wait_for_custody(fd, lease, before, started, input_fd, backup_cancellation):
    client = select.poll()
    if input_fd is not None:
        client.register(input_fd, select.POLLIN | select.POLLHUP | select.POLLERR)
    # The blocking acquisition belongs to the same open file description as
    # the parent's fd. Killing the waiter on disconnect leaves no orphan lock.
    with subprocess.Popen(["flock", "--exclusive", str(fd)], stdin=subprocess.DEVNULL,
                          pass_fds=(fd,)) as waiter:
        next_log = before
        next_report = started + WAIT_ALERT_SECONDS
        reported = False
        try:
            while True:
                if client.poll(0):
                    raise DeployError("deploy upload disconnected before custody")
                now = time.monotonic()
                if backup_cancellation is not None and waiter.poll() is None:
                    backup_cancellation.update(now)
                if now >= next_log:
                    log("waiting_for_custody", lease=lease, seconds=round(now - before, 2))
                    next_log = now + WAIT_PROGRESS_SECONDS
                if now >= next_report:
                    reported = update_wait_record(lease, fd, int(now - started)) or reported
                    next_report = now + WAIT_PROGRESS_SECONDS
                timeout = min(1, max(0, next_log - now), max(0, next_report - now))
                if backup_cancellation is not None and backup_cancellation.fd is not None:
                    timeout = min(timeout, max(0, backup_cancellation.deadline - now))
                try:
                    code = waiter.wait(timeout=timeout)
                except subprocess.TimeoutExpired:
                    continue
                if code != 0:
                    raise DeployError("could not acquire " + lease + " custody")
                if client.poll(0):
                    raise DeployError("deploy upload disconnected before custody")
                return
        finally:
            if waiter.poll() is None:
                waiter.kill()
            if reported:
                update_wait_record()


def custody_holder(fd):
    info = os.fstat(fd)
    key = (os.major(info.st_dev), os.minor(info.st_dev), info.st_ino)
    try:
        with open("/proc/locks") as locks:
            for row in locks:
                fields = row.split()
                if len(fields) < 8 or fields[1] != "FLOCK":
                    continue
                major, minor, inode = fields[5].split(":")
                pid = int(fields[4])
                if pid <= 0 or (int(major, 16), int(minor, 16), int(inode)) != key:
                    continue
                try:
                    group = Path(f"/proc/{pid}/cgroup").read_text()
                    unit = re.search(r"(?:^|/)(firecontroller-[a-z0-9-]+\.service)(?:/|$)", group, re.M)
                except OSError:
                    unit = None
                return {"pid": pid, "unit": unit[1] if unit else ""}
    except (OSError, ValueError):
        pass
    return {"pid": 0, "unit": ""}


def update_wait_record(lease=None, fd=None, seconds=0):
    proof = HEALTH_HOST_FILES[1]
    path = proof.with_name("deploy-wait.json")
    try:
        if lease is None:
            path.unlink(missing_ok=True)
            return True
        info = proof.lstat()
        if not stat.S_ISREG(info.st_mode) or stat.S_IMODE(info.st_mode) & 0o077:
            raise OSError("invalid instance health mirror permissions")
        value = {"version": 1, "instance_id": INSTANCE_FILE.read_text().strip(),
                 "observed_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
                 "lease": lease, "wait_seconds": seconds, **custody_holder(fd)}
        _atomic_replace(path, json.dumps(value) + "\n", 0o600, info.st_uid, info.st_gid)
        return True
    except (AttributeError, OSError):
        log("deploy_wait_health_unavailable", lease=lease)
        return False


def _verify_helper_unit(unit, expected_argv, require_inactive):
    """Check the command systemd actually loaded, without logging its arguments."""
    properties = ("LoadState", "ActiveState", "SubState", "MainPID", "ControlPID", "NeedDaemonReload", "ExecStart")
    try:
        result = subprocess.run(
            ["systemctl", "show", unit, "--no-pager"]
            + ["--property=" + value for value in properties],
            check=True, capture_output=True, text=True, timeout=30)
    except (OSError, subprocess.SubprocessError) as error:
        raise DeployError("could not verify effective systemd state for " + unit) from error
    values = {}
    for line in result.stdout.splitlines():
        if "=" not in line:
            continue
        key, value = line.split("=", 1)
        if key in properties:
            if key in values:
                raise DeployError("systemd returned duplicate state for " + unit)
            values[key] = value
    if set(values) != set(properties):
        raise DeployError("systemd returned incomplete effective state for " + unit)
    expected = "{ path=" + expected_argv[0] + " ; argv[]=" + " ".join(expected_argv) + " ; ignore_errors=no ; "
    command = values["ExecStart"]
    if (values["LoadState"] != "loaded" or values["NeedDaemonReload"] != "no"
            or not command.startswith(expected) or command.count("{ path=") != 1 or not command.endswith(" }")):
        raise DeployError("effective systemd launch does not match the verified wrapper for " + unit)
    if require_inactive and (values["ActiveState"] != "inactive" or values["SubState"] != "dead"
                             or values["MainPID"] != "0" or values["ControlPID"] != "0"):
        raise DeployError("first helper conversion requires " + unit + " to be inactive; retry after it exits")


SNAPSHOT_LABEL = re.compile(r"[0-9]{8}T[0-9]{6}Z-(?:[0-9a-f]{8}|unknown)")
PARTIAL_SUFFIX = ".partial"


def snapshot(source, root, label, keep=KEEP_SNAPSHOTS):
    """Online-backup the live database into root/<label>/ and keep the newest `keep` snapshots.

    The copy is built under a hidden name and renamed once it is complete, so
    an interrupted deploy never leaves a partial copy that counts as a snapshot."""
    root.mkdir(mode=0o700, exist_ok=True)
    target_dir = root / label
    if target_dir.exists() or target_dir.is_symlink():
        raise FileExistsError(target_dir)
    # The caller holds the deploy lock: any old hidden partial is abandoned.
    for abandoned in root.glob(".*" + PARTIAL_SUFFIX):
        name = abandoned.name[1:-len(PARTIAL_SUFFIX)]
        if SNAPSHOT_LABEL.fullmatch(name) and not abandoned.is_symlink() and abandoned.is_dir():
            shutil.rmtree(abandoned)
    partial = root / ("." + label + PARTIAL_SUFFIX)
    partial.mkdir(mode=0o700)
    target = partial / "firecontroller.sqlite"
    try:
        src = sqlite3.connect(Path(source).absolute().as_uri() + "?mode=ro", uri=True)
        try:
            dst = sqlite3.connect(str(target))
            try:
                # Read from one snapshot. Otherwise SQLite restarts a stepwise copy at
                # every write by the running controller and it never finishes.
                src.execute("BEGIN")
                src.execute("SELECT 1 FROM sqlite_schema LIMIT 1").fetchone()
                deadline = time.monotonic() + SNAPSHOT_COPY_TIMEOUT_SECONDS

                def check_copy_deadline(_status, _remaining, _total):
                    if time.monotonic() >= deadline:
                        raise DeployError("SQLite snapshot copy exceeded its time limit")

                src.backup(dst, pages=256, progress=check_copy_deadline, sleep=0.1)
            finally:
                dst.close()
        finally:
            src.close()
        os.chmod(target, 0o600)
        _fsync_path(target)
        marker = partial / ".snapshot-complete"
        marker.touch(mode=0o600, exist_ok=False)
        _fsync_path(marker)
        _fsync_path(partial, directory=True)
        partial.rename(target_dir)
        _fsync_path(root, directory=True)
    except BaseException:
        shutil.rmtree(partial, ignore_errors=True)
        raise
    prune_snapshots(root, keep, preserve=target_dir)
    return target_dir / "firecontroller.sqlite"


def prune_snapshots(root, keep, *, preserve=None):
    # Untagged legacy directories and incomplete staging dirs have no completion
    # evidence. Neither counts toward retention or becomes eligible for deletion.
    dirs = []
    for path in root.iterdir():
        if (path.is_symlink() or not path.is_dir()
                or not SNAPSHOT_LABEL.fullmatch(path.name)):
            continue
        marker, database = path / ".snapshot-complete", path / "firecontroller.sqlite"
        if not marker.is_symlink() and marker.is_file() and not database.is_symlink() and database.is_file():
            dirs.append(path)
    if keep > 0 and preserve in dirs:
        # A backward clock step can give this newly published copy the oldest label.
        dirs.remove(preserve)
        keep -= 1
    dirs.sort(key=lambda path: path.name)
    for old in dirs[:-keep] if keep > 0 else dirs:
        shutil.rmtree(old)


# The controller pod's per-domain schema deadline when its arguments set none
# (core.DefaultSchemaMigrationTimeout). The rehearsal uses the pod's own
# deadline, so a migration too slow to finish at pod startup fails here, before
# any rollout, instead of leaving a half-migrated database that the old image
# refuses.
STARTUP_MIGRATION_TIMEOUT = "30s"
REHEARSAL_SECONDS = 600
REHEARSAL_PREFIX = "fc-migrate-"
DURATION_SECONDS = {"h": 3600, "m": 60, "s": 1, "ms": 1e-3, "us": 1e-6, "\u00b5s": 1e-6, "ns": 1e-9}


def controller_args(deployment):
    return next((c.get("args", []) for c in deployment["spec"]["template"]["spec"].get("containers", [])
                 if c.get("name") == "controller"), [])


def controller_option(deployment, name):
    """The value the controller uses for one flag: the last one before `--`."""
    # The verified rollout module is available here after receive_release copies it.
    from kubernetes import CONTROLLER_VALUE_NAMES

    selected = None
    tokens = iter(controller_args(deployment))
    for token in tokens:
        if token == "--":
            break
        flag, equals, value = token.partition("=")
        wanted = flag in ("-" + name, "--" + name)
        if not wanted and flag not in CONTROLLER_VALUE_NAMES:
            continue
        selected_value = value if equals else next(tokens, None)
        if wanted:
            if not selected_value:
                raise DeployError("the controller's --%s argument has no value; live service unchanged" % name)
            selected = selected_value
        elif selected_value is None:
            raise DeployError("an existing controller argument has no value; live service unchanged")
    return selected


def duration_seconds(value):
    """Seconds in a Go duration the running controller already accepted."""
    parts = re.findall(r"([0-9]+(?:\.[0-9]*)?|\.[0-9]+)(h|ms|m|us|\u00b5s|ns|s)", value)
    if not parts or "".join(number + unit for number, unit in parts) != value.removeprefix("+"):
        raise DeployError("the controller's --schema-migration-timeout is not a duration; live service unchanged")
    return sum(float(number) * DURATION_SECONDS[unit] for number, unit in parts)


# A schema change runs after the new daemon takes the lock, so it pauses the
# zero-gap handover (docs/hosting.md#zero-gap-handover): the old daemon has
# stopped and the new one holds requests. Refuse a pause longer than this on
# the rehearsal copy; data work belongs in an online backfill.
MIGRATION_PAUSE_BUDGET_SECONDS = 5.0


def migration_pause_seconds(rehearsal):
    """Seconds a rollout of this release holds requests for schema work.

    Only the migration itself runs between the old daemon's exit and the new
    one serving: without a schema change the source was validated beside the
    old daemon, and after one it is validated once the new daemon serves."""
    if rehearsal.get("schema_changed") != "true":
        return 0.0
    try:
        return float(rehearsal["schema_seconds"])
    except (KeyError, ValueError):
        raise DeployError("migration rehearsal did not report its schema timing; live service unchanged") from None


# Results of the last deployed build: identifiers, states and hashes only.
REPLAY_DIR = Path("/var/lib/firecontroller/predeploy-replay")
# Enough for how every review ended (estimated at 100 s here, December 2026) with
# some to spare. The deploy says so when it isn't.
REPLAY_BUDGET_SECONDS = 120
# The replay and the trial start share the host with the live controller, which runs in its own
# cgroup: nice does not protect it there (21 Dec 2026: a trial at normal weight
# made it refuse 47 requests). A scope with the lowest weights and a hard cap of
# half a core does (22 Dec 2026: request times unchanged).
COPY_SCOPE = ["systemd-run", "--quiet", "--scope", "-p", "CPUWeight=1", "-p", "CPUQuota=50%", "-p", "IOWeight=1",
                "-p", "MemoryMax=1G", "--"]


def replay_reviews(fcd, copy, captures, root, accept=False, custody_fds=()):
    """Read the retained provider captures with the new build and refuse it when
    it reads one worse than the last deployed build did. Runs on the migrated
    copy; the live capture directories are only read. Returns the log fields."""
    root.mkdir(mode=0o700, exist_ok=True)
    candidate = root / "candidate.json"
    candidate.unlink(missing_ok=True)
    try:
        p = subprocess.run([*COPY_SCOPE, str(fcd), "replay-reviews", "--data-dir", str(copy), "--captures-dir", str(captures),
                            "--baseline", str(root / "deployed.json"), "--results", str(candidate),
                            "--budget", "%ds" % REPLAY_BUDGET_SECONDS], capture_output=True, text=True,
                           timeout=REPLAY_BUDGET_SECONDS + 120, pass_fds=custody_fds)
        if p.returncode != 0:
            raise ValueError(p.stderr[-400:])
        result = json.loads(p.stdout)
        if result.get("state") not in ("baseline", "passed", "regressed"):
            raise ValueError(p.stdout[:200])
    except (OSError, subprocess.SubprocessError, ValueError) as error:
        candidate.unlink(missing_ok=True)
        if not accept:
            raise DeployError("the review replay did not finish; live service unchanged. Fix it, or rerun with --accept-review-replay: " + str(error)[-400:]) from None
        return {"state": "failed", "accepted": True, "error": str(error)[-400:]}
    if result["state"] == "regressed" and not accept:
        candidate.unlink(missing_ok=True)
        shown = "; ".join("%s %s: %s (%s)" % (r["channel"], r["attempt"], r["kind"], r["detail"]) for r in result["regressions"][:5])
        raise DeployError("the new build reads %d retained review captures worse than the deployed build; live service unchanged. %s. "
                          "Fix the reader, or rerun with --accept-review-replay when the change is intended (docs/review-replay.md)."
                          % (result["regression_count"], shown))
    fields = {**result, "accepted": result["state"] == "regressed"}
    unread = result.get("skipped", 0) - result.get("skipped_polls", 0)
    if unread > 0:
        # First, so that it shows at the front of the log line.
        fields = {"incomplete": "NOT EVERYTHING WAS CHECKED: time ran out before the new build read how %d reviews ended. "
                                "Raise REPLAY_BUDGET_SECONDS (docs/review-replay.md)." % unread, **fields}
    return fields


def durable_candidate_replay_digest():
    """The existing completed replay must reach disk before its hold names it."""
    candidate = REPLAY_DIR / "candidate.json"
    if not candidate.is_file():
        return None
    _fsync_path(candidate)
    _fsync_path(REPLAY_DIR, directory=True)
    _fsync_path(REPLAY_DIR.parent, directory=True)
    return sha256(candidate)


def _matching_pending_assets(pending):
    expected = pending.get("assets_sha256")
    if expected is None:
        return None
    for name in ("candidate-assets.json", "held-assets.json"):
        binding = REPLAY_DIR / name
        if binding.is_file() and not binding.is_symlink() and sha256(binding) == expected:
            return binding
    return None


def keep_pending_assets(pending):
    """Keep an earlier hold's exact binding before a recovery replaces the candidate."""
    binding = _matching_pending_assets(pending)
    if binding == REPLAY_DIR / "candidate-assets.json":
        binding.replace(REPLAY_DIR / "held-assets.json")
        _fsync_path(REPLAY_DIR, directory=True)


def retain_candidate_assets(binding_path):
    """Retain exactly the ordinary deployment's binding, before naming it in the hold."""
    if binding_path is None:
        return None
    data = Path(binding_path).read_bytes()
    expected = hashlib.sha256(data).hexdigest()
    REPLAY_DIR.mkdir(mode=0o700, exist_ok=True)
    candidate = REPLAY_DIR / "candidate-assets.json"
    _atomic_replace(candidate, data.decode("utf-8"), 0o600, os.geteuid(), os.getegid())
    if sha256(candidate) != expected:
        raise DeployError("retained browser asset binding differs from the deployment input")
    _fsync_path(REPLAY_DIR.parent, directory=True)
    return expected


def verify_pending_assets(pending, source):
    binding = _matching_pending_assets(pending)
    if binding is None:
        raise DeployError("the pending release has no matching retained browser asset binding")
    if verify_assets(binding, source) is None:
        raise DeployError("the pending release's browser assets were not verified")


def promote_pending_replay(pending):
    """Publish only results bound to this candidate before clearing its hold."""
    expected = pending.get("replay_sha256")
    if expected is None:
        return
    # A recovery attempt may have reused candidate.json. Only the hold's
    # digest identifies the right file, including after a completed rename.
    for name in ("candidate.json", "held.json", "deployed.json"):
        result = REPLAY_DIR / name
        if result.is_file() and sha256(result) == expected:
            if name != "deployed.json":
                keep_replay_results(REPLAY_DIR, name)
            _fsync_path(REPLAY_DIR, directory=True)
            return
    raise DeployError("replay results do not match the pending release")


def keep_replay_results(root, name="candidate.json"):
    """The rolled-out build's readings become what the next build is held to."""
    candidate = root / name
    if candidate.is_file():
        candidate.replace(root / "deployed.json")


TRIAL_SECONDS = 420
# A network of its own with nothing but loopback, so the trial copy can reach
# nobody; the process namespace ends the service with its driver.
SEALED = ["unshare", "--net", "--pid", "--fork", "--kill-child"]


def trial_options(arguments):
    """Split the live controller's arguments into the ones the trial copy starts
    with and the names it must not get: every file (keys, catalog, alert
    addresses, health records) and the backup schedule."""
    options, withheld = [], []
    tokens = list(arguments)
    while tokens:
        token = tokens.pop(0)
        if token == "--":
            break
        name, equals, value = token.lstrip("-").partition("=")
        parts = [token]
        if not equals and tokens and not tokens[0].startswith("-"):
            value = tokens.pop(0)
            parts.append(value)
        if name in ("data-dir", "listen"):
            continue
        if value.startswith("/") or name.startswith("backup-"):
            withheld.append(name)
        else:
            options.extend(parts)
    return options, sorted(set(withheld))


def page_browser_image():
    """The page picture browser's image, or "" when this server has none."""
    p = subprocess.run([*KUBECTL, "get", "deployment", "firecontroller-page-pictures", "--ignore-not-found", "-o",
                        "jsonpath={.spec.template.spec.containers[0].image}"], capture_output=True, text=True, timeout=30)
    return p.stdout.strip() if p.returncode == 0 else ""


def start_trial(fcd, copy, arguments, accept="", custody_fds=(), browser_image="", assets=None):
    """Start the new release on the migrated copy, ask its main pages and API,
    and stop it. A failure stops the deploy before anything live changes,
    unless accept says why it may go on. Returns the log fields."""
    started = time.monotonic()
    options, withheld = trial_options(arguments)
    try:
        p = subprocess.run([*COPY_SCOPE, *SEALED, sys.executable, "-I", str(HERE / "trial_start.py"), "--fcd", str(fcd),
                            "--data-dir", str(copy), "--browser-image", browser_image, *(["--assets", str(assets)] if assets else []), "--", *options], capture_output=True, text=True,
                           timeout=TRIAL_SECONDS + 30, pass_fds=custody_fds)
        if p.returncode != 0:
            raise ValueError(p.stderr.strip()[-900:])
        result = {"state": "passed", **json.loads(p.stdout)}
    except (OSError, subprocess.SubprocessError, ValueError) as error:
        if not accept:
            raise DeployError("the new release failed its trial start on a copy of the database; live service unchanged. "
                              "Fix it, or rerun with --accept-trial-start 'REASON': " + str(error)) from None
        result = {"state": "failed", "error": str(error)}
    if accept:
        result["failure_accepted_because"] = accept
    return {**result, "withheld": withheld, "seconds": round(time.monotonic() - started, 2)}


def rehearse_migration(fcd, snapshot_path, work_root=WORK, custody_fds=(), domain_timeout=STARTUP_MIGRATION_TIMEOUT, on_copy=None):
    """Test-start the new release on a private copy of the snapshot: migrate it
    within the pod's per-domain deadline, then run the startup backup-source
    validation the daemon runs. Any failure stops the deploy before rollout.

    The deploy lock follows the rehearsal process, so a working copy that is
    already here belongs to a deploy that ended without cleaning up.
    on_copy receives the migrated copy before it is removed."""
    work_root.mkdir(mode=0o700, exist_ok=True)
    for abandoned in work_root.glob(REHEARSAL_PREFIX + "*"):
        shutil.rmtree(abandoned)
    seconds = max(REHEARSAL_SECONDS, math.ceil(duration_seconds(domain_timeout)))
    with tempfile.TemporaryDirectory(prefix=REHEARSAL_PREFIX, dir=str(work_root)) as work:
        os.chmod(work, 0o700)
        shutil.copy2(snapshot_path, Path(work) / "firecontroller.sqlite")
        p = subprocess.run([str(fcd), "migrate", "--data-dir", work, "--timeout", str(seconds) + "s", "--domain-timeout",
                            domain_timeout, "--validate-source"], capture_output=True, text=True,
                           timeout=seconds + 60, pass_fds=custody_fds)
        if p.returncode != 0:
            raise DeployError("migration rehearsal failed within the pod's startup deadline; live service unchanged. A slower migration needs its own plan: " + p.stderr[-400:])
        result = json.loads(p.stdout)
        if result.get("state") != "migrated" or result.get("quick_check") != "ok" or result.get("source_validation") != "ok":
            raise DeployError("migration rehearsal reported " + p.stdout[:200])
        if on_copy is not None:
            on_copy(Path(work))
        return result


def host_review_catalog(deployment):
    """The host path of the controller's --review-catalog file, or None when the
    controller runs without one. The path inside the pod maps through its
    volume mount to the hostPath volume."""
    spec = deployment["spec"]["template"]["spec"]
    catalog = controller_option(deployment, "review-catalog")
    if catalog is None:
        return None
    inside = PurePosixPath(catalog)
    volumes = {v.get("name"): v.get("hostPath", {}).get("path") for v in spec.get("volumes", [])}
    # A nested mount hides its parent at this path, even when it cannot be
    # mapped to a static host file. Select by visibility before validating.
    deepest = None
    controller = next(c for c in spec["containers"] if c.get("name") == "controller")
    for mount in controller.get("volumeMounts", []):
        root = PurePosixPath(mount["mountPath"])
        if (inside == root or root in inside.parents) and (
            deepest is None or len(root.parts) > len(deepest[0].parts)
        ):
            deepest = (root, mount)
    unavailable = "the review catalog %s is not on a hostPath volume; live service unchanged" % inside
    if deepest is None:
        raise DeployError(unavailable)
    root, mount = deepest
    host = volumes.get(mount.get("name"))
    if not host:
        raise DeployError(unavailable)
    relative = inside.relative_to(root)
    if mount.get("subPathExpr"):
        raise DeployError("the review catalog uses a dynamic subPathExpr; live service unchanged")
    subpath = mount.get("subPath", "")
    if subpath == "":
        return Path(host) / relative
    invalid = "the review catalog uses an invalid static subPath; live service unchanged"
    if not isinstance(subpath, str) or "\x00" in subpath:
        raise DeployError(invalid)
    suffix = PurePosixPath(subpath)
    if suffix.is_absolute() or ".." in suffix.parts or ".." in relative.parts:
        raise DeployError(invalid)
    host_root = Path(host)
    selected = host_root / suffix
    target = selected / relative
    try:
        resolved = selected.resolve()
        contained = (resolved.is_relative_to(host_root.resolve())
                     and target.resolve().is_relative_to(resolved))
    except (OSError, RuntimeError) as error:
        raise DeployError(invalid) from error
    if not contained:
        raise DeployError(invalid)
    return target


def check_review_catalog(fcd, catalog, custody_fds=()):
    """Load the review catalog the new pod will read with the new release
    before rollout: `<catalog>.next` when an operator staged one, else the live
    file. A catalog the new daemon refuses would crash-loop the replacement pod
    (21 Dec 2026), so it stops the deploy with the old pod still serving.
    Returns the staged file to switch in at rollout, or None."""
    if catalog is None:
        return None
    staged = catalog.with_name(catalog.name + ".next")
    target = staged if staged.exists() else catalog
    p = subprocess.run([str(fcd), "catalog-check", "--review-catalog", str(target)], capture_output=True, text=True,
                       timeout=60, pass_fds=custody_fds)
    if p.returncode != 0:
        raise DeployError("the new release rejects the review catalog %s; live service unchanged. Fix the catalog or the release first: %s"
                          % (target, p.stderr[-300:].strip()))
    return staged if target is staged else None


def catalog_switch_intent(catalog, staged):
    """What the rollout hold records before a staged catalog goes live."""
    if staged is None:
        return None
    return {"path": str(catalog), "previous": sha256(catalog) if catalog.exists() else None,
            "candidate": sha256(staged)}


def prepare_review_catalog(catalog, staged):
    """Make a checked `<catalog>.next` ready to rename over the live file, which
    stays untouched: the rollout checks it as the pod's user and renames it just
    before it replaces the pod. The daemon does not run as root, so the staged
    file takes the live file's owner and mode, or the database owner's on first
    use. The live file is copied to `<catalog>.previous`."""
    if staged is None:
        return
    try:
        info = catalog.stat()
        mode = stat.S_IMODE(info.st_mode)
    except FileNotFoundError:
        info, mode = DATA_DB.stat(), 0o600
    else:
        _atomic_replace(catalog.with_name(catalog.name + ".previous"), catalog.read_bytes().decode("utf-8"),
                        mode, info.st_uid, info.st_gid)
    _atomic_replace(staged, staged.read_bytes().decode("utf-8"), mode, info.st_uid, info.st_gid)


def restore_review_catalog(intent):
    """Undo a recorded switch whose release never went live, and stage the
    candidate again for the retry. A file that no longer matches the record was
    changed by an operator since, and is left alone."""
    if intent is None:
        return False
    catalog = Path(intent["path"])
    if not catalog.exists() or sha256(catalog) != intent["candidate"] or intent["candidate"] == intent["previous"]:
        return False
    staged, previous = (catalog.with_name(catalog.name + suffix) for suffix in (".next", ".previous"))
    info = catalog.stat()
    owner = (stat.S_IMODE(info.st_mode), info.st_uid, info.st_gid)
    if intent["previous"] is not None and (not previous.exists() or sha256(previous) != intent["previous"]):
        raise DeployError("the review catalog the live controller uses is no longer kept beside " + str(catalog))
    if not staged.exists():
        _atomic_replace(staged, catalog.read_text(encoding="utf-8"), *owner)
    if intent["previous"] is None:
        catalog.unlink()
        _fsync_path(catalog.parent, directory=True)
    else:
        _atomic_replace(catalog, previous.read_text(encoding="utf-8"), *owner)
    return True


def _fsync_path(path, *, directory=False):
    flags = os.O_RDONLY | (getattr(os, "O_DIRECTORY", 0) if directory else 0)
    fd = os.open(path, flags)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def _stage_helper_binary(fcd, target, fcd_sha):
    """Make the verified candidate durable before a selector can name it."""
    if target.parent.exists() or target.parent.is_symlink():
        release_info = target.parent.lstat()
        if not stat.S_ISDIR(release_info.st_mode) or stat.S_ISLNK(release_info.st_mode):
            raise DeployError("helper source release must be a regular non-symlink directory")
    if target.exists() or target.is_symlink():
        target_mode = target.lstat().st_mode
        if (not stat.S_ISREG(target_mode) or stat.S_ISLNK(target_mode) or not target_mode & 0o111
                or target_mode & 0o222 or sha256(target) != fcd_sha):
            raise DeployError("existing helper binary for this source has a different hash or file type")
        # An interrupted prior staging may have renamed this candidate without
        # establishing durability. Recheck and sync before publishing it.
        _fsync_path(target)
    else:
        target.parent.mkdir(mode=0o755, parents=True, exist_ok=True)
        fd, name = tempfile.mkstemp(prefix=".fcd.", suffix=".deploy.tmp", dir=str(target.parent))
        os.close(fd)
        tmp = Path(name)
        try:
            shutil.copy2(fcd, tmp)
            os.chmod(tmp, 0o555)
            if sha256(tmp) != fcd_sha:
                raise DeployError("helper binary copy hash mismatch")
            _fsync_path(tmp)
            os.replace(tmp, target)
        except BaseException:
            tmp.unlink(missing_ok=True)
            raise
    _fsync_path(target.parent, directory=True)
    # Persist the new release directory entry as well as the fcd entry inside it.
    _fsync_path(target.parent.parent, directory=True)


def _atomic_replace(path, content, mode, uid, gid):
    """Write one same-directory replacement while preserving the file identity policy."""
    path = Path(path)
    fd, name = tempfile.mkstemp(prefix="." + path.name + ".", suffix=".deploy.tmp", dir=str(path.parent))
    temporary = Path(name)
    try:
        os.fchown(fd, uid, gid)
        os.fchmod(fd, mode)
        with os.fdopen(fd, "w", encoding="utf-8") as stream:
            fd = -1
            stream.write(content)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
        _fsync_path(path.parent, directory=True)
    except BaseException:
        if fd >= 0:
            os.close(fd)
        try:
            temporary.unlink()
        except FileNotFoundError:
            pass
        raise


def _record_or_none(selector, releases):
    if selector.exists() or selector.is_symlink():
        try:
            return helper_generation.verify_record(helper_generation.read_record(selector), releases)
        except helper_generation.GenerationError as error:
            raise DeployError(str(error)) from error
    return None


def _ensure_helper_generation_lease(selector, phase_lock, releases, dropins, launcher):
    """Create the lease only for a validated legacy first conversion."""
    selector = Path(selector)
    releases = Path(releases)
    lease = helper_generation.lease_path(selector)
    if lease.exists() or lease.is_symlink():
        try:
            return helper_generation.ensure_generation_lease(selector, phase_lock)
        except (OSError, helper_generation.GenerationError) as error:
            raise DeployError("existing helper generation lease is invalid: " + str(error)) from error
    fence = helper_generation.manager_fence_path(selector)
    if selector.exists() or selector.is_symlink() or fence.exists() or fence.is_symlink():
        raise DeployError("installed helpers are missing their stable lease; refusing to recreate it")
    try:
        config = helper_generation.classify_dropin(
            Path(dropins["offsite-batch"]).read_text(), "batch", launcher, selector, releases)
        if config["state"] != "legacy":
            raise DeployError("converted helper wrappers require their existing lease and selector")
        helper_generation.coherent_template("batch", config["argv"], releases)
    except (KeyError, OSError, helper_generation.GenerationError) as error:
        raise DeployError("cannot provision first-conversion helper lease: " + str(error)) from error
    try:
        return helper_generation.ensure_generation_lease(selector, phase_lock)
    except (OSError, helper_generation.GenerationError) as error:
        raise DeployError("could not establish helper generation lease: " + str(error)) from error


def _install_helpers_locked(fcd, source, fcd_sha, releases=HELPER_RELEASES, dropins=DROPINS, reload=True,
                            selector=HELPER_SELECTOR, launcher=HELPER_LAUNCHER, phase_lock=PHASE_LOCK):
    """Stage the static batch wrapper and reconcile manager without activating a candidate.

    The legacy launch shape is parsed and verified before any file is changed.
    During conversion the selector stays on the old fcd until the wrapper has
    been written and systemd has reconciled it. The candidate is
    selected only after the controller rollout is independently verified.
    """
    releases = Path(releases)
    selector = Path(selector)
    launcher = Path(launcher)
    if not helper_generation.SOURCE.fullmatch(source) or not helper_generation.SHA256.fullmatch(fcd_sha):
        raise DeployError("helper source or sha256 is malformed")
    if (not Path(fcd).is_file() or Path(fcd).is_symlink()
            or not Path(fcd).stat().st_mode & 0o111 or sha256(fcd) != fcd_sha):
        raise DeployError("candidate fcd does not match its source hash")

    roles = {"offsite-batch": "batch"}
    parsed = {}
    templates = {}
    try:
        for name, role in roles.items():
            path = Path(dropins[name])
            text = path.read_text()
            config = helper_generation.classify_dropin(text, role, launcher, selector, releases)
            parsed[name] = {"role": role, "path": path, "text": text, "mode": path.stat().st_mode & 0o777,
                            "uid": path.stat().st_uid, "gid": path.stat().st_gid, **config}
            templates[name] = helper_generation.coherent_template(role, config["argv"], releases)
    except (KeyError, OSError, helper_generation.GenerationError) as error:
        raise DeployError("helper drop-in preflight failed: " + str(error)) from error

    old_generation = templates["offsite-batch"]
    selector_record = _record_or_none(selector, releases)
    try:
        phase_info = Path(phase_lock).lstat()
        helper_generation.validate_generation_lease(selector, phase_info.st_gid)
        if (selector_record is not None
                and helper_generation._selector_group(selector) != phase_info.st_gid):
            raise helper_generation.GenerationError("generation selector group differs from the backup phase lock")
        fenced = helper_generation.manager_fenced(selector, phase_lock)
    except (OSError, helper_generation.GenerationError) as error:
        raise DeployError("helper lease or first-conversion fence is unavailable: " + str(error)) from error
    try:
        selector_parent = selector.parent.lstat()
    except OSError as error:
        raise DeployError("helper selector directory is unavailable") from error
    if (not stat.S_ISDIR(selector_parent.st_mode) or stat.S_ISLNK(selector_parent.st_mode)
            or selector_parent.st_mode & 0o022):
        raise DeployError("helper selector directory must be trusted and not group/world writable")
    states = {item["state"] for item in parsed.values()}
    if fenced and states != {"wrapper"}:
        raise DeployError("legacy helper commands reappeared after the manager fence; refusing automatic conversion")
    if selector_record is None:
        if states != {"legacy"}:
            raise DeployError("converted helper wrappers require their existing generation selector")
        try:
            lock_info = Path(phase_lock).lstat()
        except OSError as error:
            raise DeployError("existing backup phase lock is unavailable") from error
        if not stat.S_ISREG(lock_info.st_mode) or Path(phase_lock).is_symlink():
            raise DeployError("backup phase lock must be an existing regular file")
        if not (lock_info.st_mode & 0o444):
            raise DeployError("backup phase lock grants no read access for the private selector")
    else:
        if states == {"legacy"} and selector_record["current"] != old_generation:
            raise DeployError("legacy helper drop-ins do not match the existing selected generation")

    target = releases / source / "fcd"
    try:
        _stage_helper_binary(fcd, target, fcd_sha)
    except OSError as error:
        raise DeployError("could not stage helper release: " + str(error)) from error

    try:
        launcher.parent.mkdir(mode=0o755, parents=True, exist_ok=True)
        launcher_source = HERE / "helper_generation.py"
        launcher_text = launcher_source.read_text()
        launcher_mode = 0o555
        if launcher.exists() or launcher.is_symlink():
            info = launcher.lstat()
            if not stat.S_ISREG(info.st_mode) or launcher.is_symlink():
                raise DeployError("stable helper launcher must be a regular non-symlink file")
            if launcher.read_text() != launcher_text or stat.S_IMODE(info.st_mode) != launcher_mode:
                _atomic_replace(launcher, launcher_text, launcher_mode, info.st_uid, info.st_gid)
        else:
            _atomic_replace(launcher, launcher_text, launcher_mode, os.geteuid(), os.getegid())
    except OSError as error:
        raise DeployError("could not install stable helper launcher: " + str(error)) from error

    if selector_record is None:
        try:
            selector_record = helper_generation.write_record(selector, old_generation, access_from=phase_lock)
        except (OSError, helper_generation.GenerationError) as error:
            raise DeployError("could not initialize verified old helper selection: " + str(error)) from error

    updates = []
    for name, item in parsed.items():
        if item["state"] == "wrapper":
            continue
        try:
            after = helper_generation.render_dropin(item["text"], item["role"], item["argv"],
                                                    launcher, selector, releases)
            if after != item["text"]:
                _atomic_replace(item["path"], after, item["mode"], item["uid"], item["gid"])
                updates.append(name)
        except (OSError, helper_generation.GenerationError) as error:
            raise DeployError("could not install " + name + " helper wrapper: " + str(error)) from error

    if reload:
        subprocess.run(["systemctl", "daemon-reload"], check=True, timeout=60)
        for name, role in roles.items():
            argv = helper_generation.wrapper_argv(role, parsed[name]["argv"], launcher, selector, releases)
            _verify_helper_unit(HELPER_UNITS[name], argv, require_inactive=not fenced)
        # On first conversion, legacy processes launched before daemon-reload
        # never held the new generation lease. Do not activate any candidate
        # until the effective unit is confirmed stopped. Their state output
        # is restricted to non-secret systemd properties.
        if not fenced:
            try:
                helper_generation.write_manager_fence(selector, phase_lock)
            except (OSError, helper_generation.GenerationError) as error:
                raise DeployError("could not record first-conversion manager fence: " + str(error)) from error
    return updates


def install_helpers(fcd, source, fcd_sha, releases=HELPER_RELEASES, dropins=DROPINS, reload=True,
                    selector=HELPER_SELECTOR, launcher=HELPER_LAUNCHER, phase_lock=PHASE_LOCK):
    """Run the staging/reload helper operation under generation-then-phase custody."""
    lease = _ensure_helper_generation_lease(selector, phase_lock, releases, dropins, launcher)
    with contextlib.ExitStack() as held:
        held.enter_context(flock_wait(lease, lease="helper-generation"))
        held.enter_context(flock_wait(phase_lock, lease="backup-phase"))
        return _install_helpers_locked(fcd, source, fcd_sha, releases, dropins, reload,
                                       selector, launcher, phase_lock)


def _select_verified_helper_generation_locked(selector, releases, source, fcd_sha):
    """Select a verified candidate; caller must hold generation then phase locks."""
    candidate = {"source": source, "sha256": fcd_sha}
    try:
        helper_generation.verify_generation(candidate, releases)
        record = helper_generation.verify_record(helper_generation.read_record(selector), releases)
        if record["pending"] is not None and record["pending"]["candidate"] != candidate:
            raise DeployError("pending rollout selects a different verified helper candidate")
        if record["pending"] is not None:
            promote_pending_replay(record["pending"])
        if record["current"] != candidate:
            return helper_generation.write_record(selector, candidate, record["current"])
        if record["pending"] is not None:
            return helper_generation.write_record(selector, candidate, record["previous"])
        return record
    except (OSError, helper_generation.GenerationError) as error:
        raise DeployError("could not select the verified helper generation: " + str(error)) from error


def _pending_controller_locked(record, source, image):
    """Return the recorded generation for an exact observed controller pair."""
    pending = record["pending"]
    prior = pending.get("prior_controller", record["current"])
    # The generation can be identical on redeploy. Settlement checks the rollout ID too.
    if (source, image) == (pending["candidate"]["source"], pending["image"]):
        return pending["candidate"]
    if (source, image) == (prior["source"], pending["old_image"]):
        return prior
    return None


def _begin_helper_rollout_locked(selector, releases, previous_source, previous_image, source, sha, image, *,
                                 recover_crashloop=False, catalog=None, rollout_id=None, replay_sha256=None,
                                 asset_binding=None):
    record = _record_or_none(selector, releases)
    if record is None:
        raise DeployError("active controller and helper generations must agree before rollout")
    if record["pending"] is None:
        prior = record["current"] if record["current"]["source"] == previous_source else None
    else:
        prior = _pending_controller_locked(record, previous_source, previous_image) if recover_crashloop else None
    if prior is None:
        raise DeployError("active controller and helper generations must agree before rollout")
    candidate = {"source": source, "sha256": sha}
    try:
        helper_generation.verify_generation(candidate, releases)
        pending = {"candidate": candidate, "image": image, "old_image": previous_image}
        if prior["source"] != record["current"]["source"]:
            # The candidate that is currently crash-looping was never selected.
            # Its identity comes only from the existing durable hold.
            helper_generation.verify_generation(prior, releases)
            pending["prior_controller"] = prior
        if rollout_id is not None:
            pending["rollout_id"] = rollout_id
        if replay_sha256 is not None:
            pending["replay_sha256"] = replay_sha256
        if catalog is not None:
            pending["catalog"] = catalog
        if record["pending"] is not None:
            keep_pending_assets(record["pending"])
        assets_sha256 = retain_candidate_assets(asset_binding)
        if assets_sha256 is not None:
            pending["assets_sha256"] = assets_sha256
        helper_generation.write_record(selector, record["current"], record["previous"], pending=pending)
    except (OSError, ValueError, helper_generation.GenerationError) as error:
        raise DeployError("could not persist helper rollout hold: " + str(error)) from error


SETTLE_READY_SECONDS = 150


def fence_deployment():
    """Read the deployment and make every replacement prepared earlier fail.

    kubernetes.py replaces the deployment at the resource version it read. This
    patch moves that version on, so a replacement still in flight from an
    interrupted rollout conflicts, and what this returns stays true."""
    marker = {"metadata": {"annotations": {"firecontroller.dev/rollout-fence": uuid.uuid4().hex}}}
    result = subprocess.run(KUBECTL + ["patch", "deployment", DEPLOYMENT, "--type", "merge", "-p", json.dumps(marker), "-o", "json"],
                            check=True, capture_output=True, text=True, timeout=60)
    return json.loads(result.stdout)


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *_):
        return None


def resume_admission():
    """Lift a drain that an interrupted rollout left on the running controller."""
    request = urllib.request.Request(URL + "/api/v1/operator/deployment-drain", method="DELETE", headers={
        "Authorization": "Bearer " + CREDENTIAL.read_text().strip(), "X-FC-Instance": INSTANCE_FILE.read_text().strip()})
    with urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect).open(request, timeout=10) as response:
        if json.loads(response.read(16385)).get("draining") is not False:
            raise DeployError("the running controller still refuses new review work")


def prior_still_serving(deployment, image):
    """Whether the previous release's pod is still up and ready.

    A rolling replacement keeps it until the new pod is ready, and it holds the
    daemon lock, so while it serves the new release has not opened the database."""
    selector = ",".join(k + "=" + v for k, v in deployment["spec"]["selector"]["matchLabels"].items())
    digest = image.split("@", 1)[1]
    return any(p["status"].get("phase") == "Running" and not p["metadata"].get("deletionTimestamp")
               and any(c["name"] == "controller" and c.get("ready") and digest in c.get("imageID", "")
                       for c in p["status"].get("containerStatuses", []))
               for p in kubectl_json("get", "pods", "-l", selector)["items"])


def return_to_prior(pending, prior, fence):
    """Point the deployment back at the release whose pod never stopped serving.

    An old image can't open a database the new release migrated. While the
    rollout is paused Kubernetes can't stop the old pod, so once it is seen
    serving after the pause, the new release can't get the daemon lock before
    the old template is back."""
    image = pending["old_image"]

    # Like the original replacement, neither patch may arrive after the
    # next recovery has fenced this deployment, even if kubectl timed out.
    guard = {"op": "test", "path": "/metadata/annotations/firecontroller.dev~1rollout-fence", "value": fence}

    def patch(*operations):
        subprocess.run(KUBECTL + ["patch", "deployment", DEPLOYMENT, "--type", "json", "-p", json.dumps([guard, *operations])],
                       check=True, capture_output=True, text=True, timeout=60)

    patch({"op": "add", "path": "/spec/paused", "value": True})
    operations = [{"op": "remove", "path": "/spec/paused"}]
    try:
        deadline = time.monotonic() + 30
        while (deployment := kubectl_json("get", "deployment", DEPLOYMENT))["status"].get("observedGeneration") != deployment["metadata"]["generation"]:
            if time.monotonic() >= deadline:
                raise DeployError("Kubernetes did not confirm the paused rollout")
            time.sleep(1)
        if not prior_still_serving(deployment, image):
            raise DeployError("the previous release stopped serving, so the new one may have changed the database")
        labels = ",".join(k + "=" + v for k, v in deployment["spec"]["selector"]["matchLabels"].items())
        template = next((r["spec"]["template"] for r in kubectl_json("get", "replicasets", "-l", labels)["items"]
                         if r["spec"].get("replicas") and (controller_source({"spec": r["spec"]}), controller_image({"spec": r["spec"]})) == (prior["source"], image)), None)
        if template is None:
            raise DeployError("the previous release's pod template is gone")
        template["metadata"]["labels"].pop("pod-template-hash", None)
        operations.append({"op": "replace", "path": "/spec/template", "value": template})
    finally:
        patch(*operations)
    verify_when_ready(prior["source"], image)


def verify_when_ready(source, image):
    """An interrupted rollout may still be starting its pod."""
    deadline = time.monotonic() + SETTLE_READY_SECONDS
    while True:
        try:
            return verify(source, image)
        except (DeployError, OSError, subprocess.SubprocessError) as error:
            if time.monotonic() >= deadline:
                raise DeployError("the live controller is not ready: %s. If it is crash-looping, deploy a fixed release with --recover-crashloop"
                                  % str(error)[:200]) from error
        time.sleep(5)


def controller_source(deployment):
    return deployment["spec"]["template"]["metadata"].get("annotations", {}).get("firecontroller.dev/source-commit", "unknown")


def _settle_pending_rollout_locked(selector, releases, recover_crashloop=False):
    """Finish what an interrupted rollout left, from its hold and the live deployment.

    The caller holds the deploy, helper and backup locks, so no earlier deploy
    is still running, and the fence stops its last request. The controller that
    is live and ready is then the outcome: its helper is selected, and if the
    new release never arrived its catalog switch and drain are undone. Returns
    "candidate", "prior", "crashloop" (hold kept for the replacement) or None
    when nothing was pending."""
    record = _record_or_none(selector, releases)
    if record is None or record["pending"] is None:
        return None
    pending = record["pending"]
    deployment = fence_deployment()
    source, image = controller_source(deployment), controller_image(deployment)
    live = _pending_controller_locked(record, source, image)
    if live is None:
        raise DeployError("the live controller is neither release of the interrupted rollout; restore one of them before deploying")
    if recover_crashloop:
        # Save the held rollout before replay_reviews reuses candidate.json.
        # Another failed preflight must not overwrite the saved results.
        replay = REPLAY_DIR / "candidate.json"
        if pending.get("replay_sha256") and replay.is_file() and sha256(replay) == pending["replay_sha256"]:
            replay.replace(REPLAY_DIR / "held.json")
            _fsync_path(REPLAY_DIR, directory=True)
        keep_pending_assets(pending)
        log("rollout_hold_kept_for_crashloop_recovery", source=source, image=image)
        return "crashloop"
    prior = pending.get("prior_controller", record["current"])
    outcome = "candidate" if live == pending["candidate"] else "prior"
    catalog_restored = False
    if (source, image) == (prior["source"], pending["old_image"]) and outcome == "candidate":
        observed = deployment["spec"]["template"].get("metadata", {}).get("annotations", {})
        if "rollout_id" in pending:
            if observed.get("firecontroller.dev/rollout-id") != pending["rollout_id"]:
                outcome, live = "prior", prior
        elif "catalog" in pending:
            raise DeployError("cannot identify the catalog of this older interrupted redeploy")
    # The fence already identifies a prior template, including a same-image
    # redeploy's rollout identity. Verify its helper and undo the recorded
    # catalog switch before waiting for that release to become ready.
    prior_catalog_checked = outcome == "prior"
    if prior_catalog_checked:
        try:
            helper_generation.verify_generation(live, releases)
            catalog_restored = restore_review_catalog(pending.get("catalog"))
        except (OSError, ValueError, helper_generation.GenerationError) as error:
            raise DeployError("could not settle the interrupted rollout: " + str(error)) from error
    try:
        verify_when_ready(source, image)
    except DeployError:
        # The new release never became ready, for example because its image is gone.
        if live != pending["candidate"] or image == pending["old_image"] or not prior_still_serving(deployment, pending["old_image"]):
            raise
        fence = deployment["metadata"].get("annotations", {}).get("firecontroller.dev/rollout-fence")
        if not fence:
            raise DeployError("cannot confirm the rollout fence for recovery")
        return_to_prior(pending, prior, fence)
        live, source, image = prior, prior["source"], pending["old_image"]
        # The fenced deployment describes the failed candidate, even when
        # both images use the same helper generation.
        outcome = "prior"
    try:
        if not prior_catalog_checked:
            helper_generation.verify_generation(live, releases)
        if outcome == "prior":
            if not prior_catalog_checked:
                catalog_restored = restore_review_catalog(pending.get("catalog"))
        else:
            verify_pending_assets(pending, source)
            promote_pending_replay(pending)
        resume_admission()
        helper_generation.write_record(selector, live, record["previous"] if live == record["current"] else record["current"])
    except (OSError, ValueError, helper_generation.GenerationError) as error:
        raise DeployError("could not settle the interrupted rollout: " + str(error)) from error
    log("rollout_settled", outcome=outcome, source=source, image=image, catalog_restored=catalog_restored)
    return outcome


def require_rollout_record(selector, expected):
    """Refuse a release selected before another deploy changed what is live."""
    if expected is None:
        return
    record = selector.read_bytes() if selector.exists() else b""
    if hashlib.sha256(record).hexdigest() != expected:
        raise DeployError("another deploy finished after this one chose its release; live service unchanged. Run the deploy again")


def _fail_rollout_locked(event, **fields):
    """Report a failed rollout after settling it, so that offsite backups can
    continue unless the live controller itself needs attention."""
    try:
        outcome = _settle_pending_rollout_locked(HELPER_SELECTOR, HELPER_RELEASES)
        fields.update(helper_state="settled", live=outcome)
    except (DeployError, OSError, ValueError, subprocess.SubprocessError) as error:
        fields.update(helper_state="held", settle_error=str(error)[:300])
    log(event, **fields)
    return 1


HEALTH_HOST_FILES = (Path("/var/lib/firecontroller/operator-hosted-v1/health-push.url"),
                     Path("/var/lib/firecontroller/operator-health/restore-proof.json"))
MERGE_GATE_HOST_FILES = (Path("/var/lib/firecontroller/operator-hosted-v1/merge-gate.json"),
                         Path("/var/lib/firecontroller/operator-hosted-v1/merge-gate.pem"))

# Host settings deploy.py may send (see tools/deploy/README.md "Settings").
# Anything left out keeps the value above, which is the reference setup.
HOST_SETTINGS = ("data_root", "deploy_root", "instance_file", "url", "kubectl", "namespace", "deployment",
                 "keep_snapshots", "cancel_running_backups")


def apply_settings(values):
    """Point this run at another host layout. Unknown keys are refused."""
    global DATA_DB, SNAPSHOTS, WORK, REPLAY_DIR, HELPER_RELEASES, PHASE_LOCK, HELPER_ROOT, HELPER_LAUNCHER, HELPER_SELECTOR
    global DEPLOY_LOCK, INSTANCE_FILE, CREDENTIAL, URL, KUBECTL_COMMAND, NAMESPACE, DEPLOYMENT, KUBECTL
    global KEEP_SNAPSHOTS, HEALTH_HOST_FILES, MERGE_GATE_HOST_FILES
    unknown = set(values) - set(HOST_SETTINGS)
    if unknown:
        raise DeployError("unknown host settings: " + ", ".join(sorted(unknown)))
    if "data_root" in values:
        root = Path(values["data_root"])
        if not root.is_absolute():
            raise DeployError("data_root must be an absolute path")
        DATA_DB = root / "data" / "firecontroller.sqlite"
        CREDENTIAL = root / "data" / "bootstrap-admin.token"
        SNAPSHOTS, WORK = root / "predeploy", root / "predeploy-work"
        REPLAY_DIR = root / "predeploy-replay"
        HELPER_RELEASES = root / "operator-offsite-v1" / "releases"
        PHASE_LOCK = root / "operator-offsite-v1" / "coordination" / "phase.lock"
        HELPER_ROOT = HELPER_RELEASES.parent
        HELPER_LAUNCHER, HELPER_SELECTOR = HELPER_ROOT / "helper_generation.py", HELPER_ROOT / "helper-generation.json"
        HEALTH_HOST_FILES = (root / "operator-hosted-v1" / "health-push.url", root / "operator-health" / "restore-proof.json")
        MERGE_GATE_HOST_FILES = (root / "operator-hosted-v1" / "merge-gate.json", root / "operator-hosted-v1" / "merge-gate.pem")
    if "deploy_root" in values:
        DEPLOY_LOCK = Path(values["deploy_root"]) / "deploy.lock"
    if "instance_file" in values:
        INSTANCE_FILE = Path(values["instance_file"])
    if "url" in values:
        if not re.fullmatch(r"https?://[^/\s]+", values["url"]):
            raise DeployError("url must be an origin such as https://controller.example.net")
        URL = values["url"]
    if "kubectl" in values:
        if not isinstance(values["kubectl"], list) or not values["kubectl"] or not all(isinstance(v, str) and v for v in values["kubectl"]):
            raise DeployError("kubectl must be a command list such as [\"k3s\", \"kubectl\"]")
        KUBECTL_COMMAND = list(values["kubectl"])
    NAMESPACE = values.get("namespace", NAMESPACE)
    DEPLOYMENT = values.get("deployment", DEPLOYMENT)
    KUBECTL = KUBECTL_COMMAND + ["-n", NAMESPACE]
    if "keep_snapshots" in values:
        if not isinstance(values["keep_snapshots"], int) or values["keep_snapshots"] < 1:
            raise DeployError("keep_snapshots must be at least 1")
        KEEP_SNAPSHOTS = values["keep_snapshots"]


def instance_health_mode(requested, current_args, present):
    """Keep instance health on without a flag: enable it when both staged host
    files exist or the controller already has it; refuse when it is enabled
    and a file is missing (the daemon would refuse to start)."""
    enabled_now = any(value.split("=", 1)[0].lstrip("-") == "health-push-url-file" for value in current_args)
    mode = requested
    if mode is None and (enabled_now or present):
        mode = "enable"
    if mode == "enable" and not present:
        raise DeployError("instance health is enabled but a staged host file is missing: "
                          + ", ".join(str(path) for path in HEALTH_HOST_FILES))
    return mode


def merge_gate_mode(requested, current_args, present):
    """The merge gate is only turned on explicitly. A plain deploy keeps it as
    it is, and refuses when it is on and a staged file is missing (the daemon
    would refuse to start)."""
    enabled_now = any(value.split("=", 1)[0].lstrip("-") == "merge-gate-config" for value in current_args)
    if (requested == "enable" or (requested is None and enabled_now)) and not present:
        raise DeployError("the merge gate is enabled but a staged host file is missing: "
                          + ", ".join(str(path) for path in MERGE_GATE_HOST_FILES))
    return requested


def kubectl_json(*args):
    return json.loads(subprocess.run(KUBECTL + list(args) + ["-o", "json"], check=True, capture_output=True, text=True, timeout=60).stdout)


def controller_image(deployment):
    return next(c["image"] for c in deployment["spec"]["template"]["spec"]["containers"] if c["name"] == "controller")


def verify(source, image):
    d = kubectl_json("get", "deployment", DEPLOYMENT)
    annotations = d["spec"]["template"]["metadata"].get("annotations", {})
    if annotations.get("firecontroller.dev/source-commit") != source or controller_image(d) != image:
        raise DeployError("deployment does not name the new source and image")
    if d["status"].get("readyReplicas") != 1 or d["status"].get("updatedReplicas") != 1:
        raise DeployError("new pod is not ready")
    pods = kubectl_json("get", "pods", "-l", ",".join(k + "=" + v for k, v in d["spec"]["selector"]["matchLabels"].items()))["items"]
    running = [p for p in pods if p["status"].get("phase") == "Running" and not p["metadata"].get("deletionTimestamp")]
    if len(running) != 1:
        raise DeployError("expected exactly one running controller pod")
    marker = annotations.get("firecontroller.dev/rollout-id")
    if marker and running[0]["metadata"].get("annotations", {}).get("firecontroller.dev/rollout-id") != marker:
        raise DeployError("running controller has not switched to the new rollout")
    status = next(c for c in running[0]["status"]["containerStatuses"] if c["name"] == "controller")
    digest = image.split("@", 1)[1]
    if not status.get("ready") or digest not in status.get("imageID", ""):
        raise DeployError("running controller is not the deployed image")
    started = time.monotonic()
    with urllib.request.urlopen(URL + "/readyz", timeout=10) as r:
        if r.status != 200:
            raise DeployError("readyz failed")
    return {"pod": running[0]["metadata"]["name"], "restarts": status.get("restartCount"),
            "readyz_seconds": round(time.monotonic() - started, 2)}


def verify_assets(binding_path, expected_source):
    if binding_path is None:
        return None
    sys.path.insert(0, str(HERE))
    from browser_asset_binding import Refuse, verify_live

    def fetch(path):
        with urllib.request.urlopen(URL + path, timeout=10) as r:
            return r.read()
    try:
        binding = json.loads(Path(binding_path).read_text())
        if not isinstance(binding, dict) or binding.get("source") != expected_source:
            raise Refuse("source binding differs")
        return verify_live(binding, expected_source, fetch("/"), fetch)
    except ValueError as error:
        raise DeployError("browser asset verification failed: " + str(error)) from error


def recent_release_images(count=3):
    """Image digests of the newest releases this deployment ran, the live one first."""
    items = [r for r in kubectl_json("get", "replicasets")["items"]
             if any(o["kind"] == "Deployment" and o["name"] == DEPLOYMENT for o in r["metadata"].get("ownerReferences", []))]
    items.sort(key=lambda r: int(r["metadata"].get("annotations", {}).get("deployment.kubernetes.io/revision", 0)), reverse=True)
    digests = []
    for item in items:
        digest = controller_image(item).split("@", 1)[-1]
        if digest not in digests:
            digests.append(digest)
    return set(digests[:count])


def prune_after_deploy(keep_images, releases=HELPER_RELEASES, dropins=None, keep_recent=2,
                       selector=HELPER_SELECTOR, launcher=HELPER_LAUNCHER):
    """Remove FireController images and helper binaries no longer in use.

    Keeps the given image digests (see recent_release_images), helper releases named
    by any FireController systemd unit or drop-in, and the newest `keep_recent`.
    """
    generation = _record_or_none(Path(selector), releases)
    if generation is not None and generation["pending"] is not None:
        raise DeployError("cannot safely prune while a helper rollout is pending")
    # Kubernetes also names each image "sha256:<its id>". An image, with all its
    # files, stays on the disk until that last name goes too.
    names = {}
    for name, digest in image_references().items():
        names.setdefault(digest, []).append(name)
    ours = ("localhost/firecontroller:", "localhost/firecontroller@")
    removed_images = 0
    for digest, refs in names.items():
        mine = [name for name in refs if name.startswith(ours)]
        if not mine or digest in keep_images:
            continue
        if all(name.startswith(ours + ("sha256:",)) for name in refs):
            mine = refs
        removed = True
        for name in mine:
            result = subprocess.run(["k3s", "ctr", "-n", "k8s.io", "images", "rm", name], capture_output=True, timeout=60)
            if result.returncode:
                removed = False
        if removed:
            removed_images += 1
    referenced = set()
    units = list(Path("/etc/systemd/system").glob("firecontroller-*.service")) + list(Path("/etc/systemd/system").glob("firecontroller-*.service.d/*.conf"))
    for unit in (dropins if dropins is not None else units):
        text = Path(unit).read_text()
        referenced |= set(re.findall(r"/releases/([0-9a-f]{40})/", text))
        try:
            referenced |= helper_generation.referenced_sources(text, launcher, selector, releases)
        except helper_generation.GenerationError as error:
            raise DeployError("cannot safely prune helper releases: " + str(error)) from error
    if generation is not None:
        referenced.add(generation["current"]["source"])
        if generation["previous"] is not None:
            referenced.add(generation["previous"]["source"])
    dirs = sorted((d for d in releases.iterdir() if d.is_dir() and not d.is_symlink()), key=lambda d: d.stat().st_mtime)
    recent = dirs[-keep_recent:] if keep_recent else []
    keep = referenced | {d.name for d in recent}
    removed_releases = [d.name for d in dirs if d.name not in keep]
    for name in removed_releases:
        shutil.rmtree(releases / name)
    return {"images_removed": removed_images, "helper_releases_removed": len(removed_releases)}


STAGING_NAME = re.compile(r"[0-9a-f]{40}(?:\.[A-Za-z0-9]{8})?")


def prune_staging(current, keep_recent=2):
    """Remove old deploy staging directories beside this one.

    Each deploy uploads a ~240 MB staging directory that nothing removed; 80 of
    them filled 18 GB and starved the offsite batch of its disk headroom. Keep
    the running deploy's own directory and the newest `keep_recent`.
    """
    current = Path(current).resolve()
    root = current.parent
    if not STAGING_NAME.fullmatch(current.name):
        raise DeployError("unexpected staging directory layout")
    dirs = sorted((d for d in root.iterdir()
                   if d.is_dir() and not d.is_symlink() and STAGING_NAME.fullmatch(d.name)),
                  key=lambda d: d.stat().st_mtime)
    keep = {current.name} | {d.name for d in (dirs[-keep_recent:] if keep_recent else [])}
    removed = [d for d in dirs if d.name not in keep]
    for d in removed:
        shutil.rmtree(d)
    return {"staging_removed": len(removed)}


# A deploy holds every custody lock while it receives a release, which usually
# takes about two minutes. deploy.py's UPLOAD_STALL_SECONDS outlasts the longest
# time this side can go without reading.
RECEIPT_IDLE_SECONDS = 120  # without one byte moving
RECEIPT_SECONDS = 30 * 60  # for the whole upload, including feeding the image import
MATERIALIZE_SECONDS = 300
IMPORT_FINISH_SECONDS = 300  # for the import once it has the whole image
IMPORT_STOP_SECONDS = (10, 10, 30)  # after end of input, after TERM, after KILL


class ImporterStillRunning(DeployError):
    """The importer may still write, so what it uses must stay."""


def wait_to_move(fd, event, deadline, what):
    """Wait until fd can move bytes, but not past the idle or overall limit."""
    left = deadline - time.monotonic()
    poll = select.poll()
    poll.register(fd, event)
    if left <= 0 or not poll.poll(min(RECEIPT_IDLE_SECONDS, left) * 1000):
        limit = ("took longer than %g s" % RECEIPT_SECONDS if deadline <= time.monotonic()
                 else "stalled for %g s" % RECEIPT_IDLE_SECONDS)
        raise DeployError(what + " " + limit + "; live service unchanged")


def read_upload(stream, size, deadline):
    wait_to_move(stream.fileno(), select.POLLIN, deadline, "deploy upload")
    return stream.read(size)


def copy_receipt(stream, write, size, deadline):
    while size:
        block = read_upload(stream, min(size, 1 << 20), deadline)
        if not block:
            raise DeployError("deploy upload disconnected before receipt completed")
        write(block)
        size -= len(block)


def image_references():
    result = subprocess.run(["k3s", "ctr", "-n", "k8s.io", "images", "ls"], check=True,
                            capture_output=True, text=True, timeout=60)
    refs = {}
    for line in result.stdout.splitlines()[1:]:
        fields = line.split()
        if len(fields) >= 3:
            refs[fields[0]] = fields[2]
    return refs


def cleanup_failed_import(before, tag, image, fds):
    """Remove only matching references added by this attempt, with no pending rollout."""
    try:
        digest = image.split("@", 1)[1]
        after = image_references()
        added = [name for name in (tag, image) if name not in before and after.get(name) == digest]
        if not added:
            return
        generation = _record_or_none(HELPER_SELECTOR, HELPER_RELEASES)
        active = controller_image(kubectl_json("get", "deployment", DEPLOYMENT))
        if active.endswith("@" + digest) or (generation is not None and generation["pending"] is not None):
            return
        for name in added:
            subprocess.run(["k3s", "ctr", "-n", "k8s.io", "images", "rm", name], check=True,
                           capture_output=True, timeout=60, pass_fds=fds)
    except (DeployError, OSError, subprocess.SubprocessError):
        log("partial_image_cleanup_unavailable")


def stop_importer(importer):
    """End and reap a failed import. A stop request that arrives now waits for it."""
    stops = [signal.SIGHUP, signal.SIGINT, signal.SIGTERM]
    signal.pthread_sigmask(signal.SIG_BLOCK, stops)
    importer.stdin.close()
    for end, seconds in zip((lambda: None, importer.terminate, importer.kill), IMPORT_STOP_SECONDS):
        end()
        try:
            importer.wait(seconds)
        except subprocess.TimeoutExpired:
            continue
        signal.pthread_sigmask(signal.SIG_UNBLOCK, stops)
        return
    # Its inherited descriptors keep all three locks held until it is really gone.
    raise ImporterStillRunning("host image import could not be stopped; the deploy locks stay held until process %d ends; "
                               "live service unchanged" % importer.pid)


def import_image(stream, size, source, image, fds, deadline):
    tag = "localhost/firecontroller:" + source
    before = image_references()
    try:
        importer = subprocess.Popen(["k3s", "ctr", "-n", "k8s.io", "images", "import", "-"], bufsize=0,
                                    stdin=subprocess.PIPE, stdout=subprocess.DEVNULL, pass_fds=fds)
        try:
            pipe = importer.stdin.fileno()
            os.set_blocking(pipe, False)

            def feed(block):
                left = memoryview(block)
                while left:
                    wait_to_move(pipe, select.POLLOUT, deadline, "host image import")
                    with contextlib.suppress(BlockingIOError):
                        left = left[os.write(pipe, left):]

            copy_receipt(stream, feed, size, deadline)
            if read_upload(stream, 1, deadline) != b"\n":
                raise DeployError("deploy upload disconnected before image receipt was confirmed")
            importer.stdin.close()
            if importer.wait(IMPORT_FINISH_SECONDS) != 0:
                raise DeployError("host image import failed")
        except BrokenPipeError as error:
            stop_importer(importer)
            raise DeployError("host image import stopped during receipt") from error
        except subprocess.TimeoutExpired as error:
            stop_importer(importer)
            raise DeployError("host image import did not finish within %g s; live service unchanged" % IMPORT_FINISH_SECONDS) from error
        except BaseException:
            stop_importer(importer)
            raise
        if image_references().get(tag) != image.split("@", 1)[1]:
            raise DeployError("host image digest differs from the verified generation package")
        # An imported OCI index needs the explicit digest alias for CRI.
        subprocess.run(["k3s", "ctr", "-n", "k8s.io", "images", "tag", "--force", tag, image],
                       check=True, stdout=subprocess.DEVNULL, timeout=60, pass_fds=fds)
        # Kubernetes' image clean-up deletes unused images on a full disk, and a
        # staged image is unused until the switch. prune_after_deploy still removes it.
        for name in (tag, image):
            subprocess.run(["k3s", "ctr", "-n", "k8s.io", "images", "label", name, "io.cri-containerd.pinned=pinned"],
                           check=True, stdout=subprocess.DEVNULL, timeout=60, pass_fds=fds)
    except ImporterStillRunning:
        raise
    except BaseException:
        cleanup_failed_import(before, tag, image, fds)
        raise


FREE_SPACE_RESERVE = 0.10  # of the disk, left free at the deploy's peak


def require_free_space(paths, upload_bytes, database):
    """Refuse before the upload when the deploy's peak would nearly fill a disk:
    the upload, its unpacked image, the snapshot and the rehearsal's copy."""
    need = 3 * upload_bytes + 2 * database.stat().st_size
    for path in paths:
        disk = shutil.disk_usage(path)
        if disk.free - need < FREE_SPACE_RESERVE * disk.total:
            raise DeployError("not enough free space for a deploy on the disk of %s: %.1f GB free, %.1f GB needed plus a %.1f GB reserve; "
                              "live service unchanged. Free space there, then retry."
                              % (path, disk.free / 1e9, need / 1e9, FREE_SPACE_RESERVE * disk.total / 1e9))


def receive_release(a, stream, work, fds):
    started = time.monotonic()
    deadline = started + RECEIPT_SECONDS
    package, assets, payload = work / "generation.tar", work / "assets.json", work / "payload"
    log("deploy_upload_ready")
    for path, size in ((package, a.package_bytes), (assets, a.assets_bytes)):
        with path.open("xb") as target:
            copy_receipt(stream, target.write, size, deadline)
    subprocess.run([sys.executable, "-I", str(HERE / "generation_package.py"), "materialize",
                    "--source", a.source, "--image", a.image, "--package", str(package),
                    "--package-sha256", a.package_sha256, "--output", str(payload)],
                   check=True, stdout=subprocess.DEVNULL, timeout=MATERIALIZE_SECONDS, pass_fds=fds)
    for module in ("deploy_host.py", "helper_generation.py", "browser_asset_binding.py"):
        if sha256(HERE / module) != sha256(payload / module):
            raise DeployError("host bootstrap differs from verified package: " + module)
    package.unlink()
    a.fcd, a.assets = payload / "fcd", assets
    if sha256(a.fcd) != a.fcd_sha256:
        raise DeployError("fcd binary does not match its hash")
    import_image(stream, a.image_bytes, a.source, a.image, fds, deadline)
    # Recovery can replay the recorded candidate from its immutable helper
    # release. Retain only the small rollout script and exact asset binding.
    shutil.copyfile(payload / "kubernetes.py", HERE / "kubernetes.py")
    a.assets = HERE / "assets.json"
    assets.replace(a.assets)
    log("deploy_upload_complete", seconds=round(time.monotonic() - started, 2))
    return payload


def prune_abandoned_receipts(current):
    # Only the new runner creates this private child, while holding all three
    # locks. Once we have custody no prior receiver or importer can use it.
    for stage in current.parent.iterdir():
        if not STAGING_NAME.fullmatch(stage.name) or stage.is_symlink() or not stage.is_dir():
            continue
        bulk = stage / "bulk"
        if bulk.is_dir() and not bulk.is_symlink():
            shutil.rmtree(bulk)


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--source", required=True)
    p.add_argument("--image", required=True, help="localhost/firecontroller@sha256:...")
    p.add_argument("--fcd", type=Path)
    p.add_argument("--fcd-sha256", required=True)
    p.add_argument("--assets", type=Path, help="browser asset binding JSON from deploy.py")
    p.add_argument("--package-sha256")
    p.add_argument("--package-bytes", type=int)
    p.add_argument("--assets-bytes", type=int)
    p.add_argument("--image-bytes", type=int)
    p.add_argument("--drain-seconds", type=int, default=600)
    p.add_argument("--recover-crashloop", action="store_true")
    p.add_argument("--expect-rollout-record", help="SHA-256 of the rollout record when deploy.py joined the queue; refuse if another deploy changed it")
    p.add_argument("--settings", type=Path, help="host settings JSON from deploy.py; omitted keys keep the reference setup")
    p.add_argument("--memory-limit", default="1536Mi", help="controller container memory limit, applied with the image")
    p.add_argument("--retention-mode", choices=["dry-run", "enabled"])
    p.add_argument("--detach-coderabbit-mount", help="remove the named legacy executable-only /coderabbit bind with the managed image")
    p.add_argument("--tmp-size-limit", help="size of the existing disk-backed Controller /tmp emptyDir; omit to preserve")
    p.add_argument("--require-idle", action="store_true", help="avoid backup cancellation and refuse forced replacement")
    p.add_argument("--accept-migration-pause", action="store_true", help="roll out a schema change whose rehearsed handover pause exceeds the budget (planned maintenance)")
    p.add_argument("--accept-review-replay", action="store_true", help="roll out although the new build reads retained review captures differently or could not replay them")
    p.add_argument("--accept-trial-start", metavar="REASON", default="", help="roll out even if the new build fails its trial start on a copy of the database; the reason is logged")
    p.add_argument("--backup-max-bytes", type=int)
    p.add_argument("--backup-keep", type=int)
    p.add_argument("--remote-mcp-mode", choices=["enable", "disable"], help="explicit MCP opt-in; enable only after staging the exact proxy location; omit to preserve current args")
    p.add_argument("--instance-health-mode", choices=["enable", "disable"], help="set or remove the instance health file flags; stage the host files first; omit to preserve current args")
    p.add_argument("--merge-gate-mode", choices=["enable", "disable"], help="set or remove the GitHub merge gate config flag; stage merge-gate.json and merge-gate.pem first; omit to preserve current args")
    p.add_argument("--page-picture-mode", choices=["enable", "disable"], help="connect or disconnect the page picture service; apply its manifest first (docs/page-pictures.md); omit to preserve current args")
    a = p.parse_args(argv)
    # Match the rollout driver's pure argument checks before doing any work.
    if a.memory_limit is not None and not re.fullmatch(r"[1-9][0-9]{0,5}(Mi|Gi)", a.memory_limit):
        p.error("memory limit must look like 512Mi or 1Gi")
    if a.tmp_size_limit is not None and not re.fullmatch(r"[1-9][0-9]{0,5}(Mi|Gi)", a.tmp_size_limit):
        p.error("tmp size limit must look like 512Mi or 1Gi")
    if a.detach_coderabbit_mount is not None and not re.fullmatch(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?", a.detach_coderabbit_mount):
        p.error("detaching CodeRabbit requires an exact volume name")
    if not 0 <= a.drain_seconds <= 3600:
        p.error("drain seconds must be from 0 through 3600")
    if a.backup_keep is not None and not 1 <= a.backup_keep <= 1000:
        p.error("managed backup count must be from 1 through 1000")
    if a.backup_max_bytes is not None and not 0 < a.backup_max_bytes <= (1 << 40):
        p.error("managed backup byte budget must be from 1 through 1099511627776")
    if a.detach_coderabbit_mount is not None and not a.require_idle:
        p.error("detaching CodeRabbit requires an idle rollout")
    settings = json.loads(a.settings.read_text()) if a.settings is not None else {}
    if not isinstance(settings, dict):
        p.error("settings must be a JSON object")
    cancel_backups = settings.get("cancel_running_backups", True)
    if not isinstance(cancel_backups, bool):
        p.error("cancel_running_backups must be a boolean")
    if a.require_idle:
        if a.recover_crashloop:
            p.error("idle rollout is incompatible with crash-loop recovery")
        cancel_backups = False
    if settings:
        apply_settings(settings)
    if not SHA.fullmatch(a.source) or not HEX64.fullmatch(a.fcd_sha256) or not re.fullmatch(r"localhost/[a-z0-9._/-]+@sha256:[0-9a-f]{64}", a.image):
        p.error("source, fcd hash or image reference is malformed")
    receive = any(v is not None for v in (a.package_sha256, a.package_bytes, a.assets_bytes, a.image_bytes))
    if receive:
        if (a.fcd is not None or a.assets is not None or not HEX64.fullmatch(a.package_sha256 or "")
                or any(v is None or v <= 0 for v in (a.package_bytes, a.assets_bytes, a.image_bytes))
                or not STAGING_NAME.fullmatch(HERE.name) or not HERE.name.startswith(a.source + ".")
                or HERE.parent != DEPLOY_LOCK.parent.resolve()):
            p.error("invalid deploy receipt settings or staging directory")
    elif a.fcd is None or sha256(a.fcd) != a.fcd_sha256:
        p.error("fcd binary does not match its hash")

    DEPLOY_LOCK.parent.mkdir(mode=0o700, exist_ok=True)
    DEPLOY_LOCK.touch(mode=0o600, exist_ok=True)
    with contextlib.ExitStack() as held:
        deploy_lock = held.enter_context(flock_wait(DEPLOY_LOCK))
        if receive:
            update_wait_record()
        try:
            generation_lease = _ensure_helper_generation_lease(
                HELPER_SELECTOR, PHASE_LOCK, HELPER_RELEASES, DROPINS, HELPER_LAUNCHER)
        except (OSError, helper_generation.GenerationError) as error:
            raise DeployError("could not establish helper generation lease: " + str(error)) from error
        started = time.monotonic()
        input_fd = 0 if receive else None
        with contextlib.closing(BackupCancellation(PHASE_LOCK, cancel_backups)) as cancellation:
            helper_lock = held.enter_context(flock_wait(generation_lease, lease="helper-generation",
                                                        input_fd=input_fd, started=started,
                                                        backup_cancellation=cancellation))
            backup_lock = held.enter_context(flock_wait(PHASE_LOCK, lease="backup-phase",
                                                        input_fd=input_fd, started=started,
                                                        backup_cancellation=cancellation))
        lock_descriptors = tuple(lock.fileno() for lock in (deploy_lock, helper_lock, backup_lock))
        payload = HERE
        if INSTANCE_FILE is None or URL is None:
            raise DeployError("deploy settings must give url and instance_file")
        require_rollout_record(HELPER_SELECTOR, a.expect_rollout_record)
        # Before the upload, so a drain left by the last run ends as soon as possible.
        _settle_pending_rollout_locked(HELPER_SELECTOR, HELPER_RELEASES, a.recover_crashloop)
        if receive:
            prune_abandoned_receipts(HERE)
            require_free_space((HERE, SNAPSHOTS.parent), a.package_bytes + a.assets_bytes + a.image_bytes, DATA_DB)
            work = HERE / "bulk"
            work.mkdir(mode=0o700)
            # A later deploy removes what a running importer still needs.
            held.push(lambda kind, *_: None if kind is ImporterStillRunning else shutil.rmtree(work))
            stream = held.enter_context(open(input_fd, "rb", buffering=0, closefd=False))
            payload = receive_release(a, stream, work, lock_descriptors)
        before = kubectl_json("get", "deployment", DEPLOYMENT)
        old_source = controller_source(before)
        old_image = controller_image(before)
        health_mode = instance_health_mode(a.instance_health_mode, controller_args(before),
                                           all(path.is_file() for path in HEALTH_HOST_FILES))
        gate_mode = merge_gate_mode(a.merge_gate_mode, controller_args(before),
                                    all(path.is_file() for path in MERGE_GATE_HOST_FILES))
        log("locked", previous_source=old_source, previous_image=old_image)
        label = time.strftime("%Y%m%dT%H%M%SZ", time.gmtime()) + "-" + old_source[:8]
        started = time.monotonic()
        snap = snapshot(DATA_DB, SNAPSHOTS, label, keep=KEEP_SNAPSHOTS)
        log("snapshot", path=str(snap), bytes=snap.stat().st_size, seconds=round(time.monotonic() - started, 2))

        started = time.monotonic()
        # Crash-loop recovery is held up by neither review reading nor the trial.
        def try_on_copy(copy):
            log("reviews_replayed", **replay_reviews(
                a.fcd, copy, DATA_DB.parent, REPLAY_DIR, accept=a.accept_review_replay or a.recover_crashloop,
                custody_fds=lock_descriptors))
            log("trial_started", **start_trial(
                a.fcd, copy, controller_args(before), accept=a.accept_trial_start or ("crash-loop recovery" if a.recover_crashloop else ""),
                custody_fds=lock_descriptors, browser_image=page_browser_image(), assets=a.assets))
        rehearsal = rehearse_migration(
            a.fcd, snap, work_root=WORK, custody_fds=lock_descriptors,
            domain_timeout=controller_option(before, "schema-migration-timeout") or STARTUP_MIGRATION_TIMEOUT,
            on_copy=try_on_copy)
        log("migration_rehearsed", seconds=round(time.monotonic() - started, 2), **rehearsal)
        catalog = host_review_catalog(before)
        staged_catalog = check_review_catalog(a.fcd, catalog, custody_fds=lock_descriptors)
        log("review_catalog_checked", path=str(catalog) if catalog else "", staged=bool(staged_catalog))
        pause = migration_pause_seconds(rehearsal)
        if pause > MIGRATION_PAUSE_BUDGET_SECONDS and not a.accept_migration_pause:
            raise DeployError("the schema change would hold requests for %.1f s during the handover (budget %.0f s); live service unchanged. "
                              "Move data work into an online backfill (docs/hosting.md#online-backfills), or rerun with --accept-migration-pause for planned maintenance."
                              % (pause, MIGRATION_PAUSE_BUDGET_SECONDS))

        started = time.monotonic()
        staged = _install_helpers_locked(a.fcd, a.source, a.fcd_sha256, releases=HELPER_RELEASES, dropins=DROPINS,
                                         selector=HELPER_SELECTOR, launcher=HELPER_LAUNCHER, phase_lock=PHASE_LOCK)
        log("helpers_staged", wrappers_updated=staged, seconds=round(time.monotonic() - started, 2))

        instance = INSTANCE_FILE.read_text().strip()
        rollout_cmd = [sys.executable, "-I", str(payload / "kubernetes.py"), "--image", a.image, "--source-revision", a.source,
                       "--url", URL, "--instance-id", instance, "--credential-file", str(CREDENTIAL),
                       "--drain-seconds", str(a.drain_seconds), "--memory-limit", a.memory_limit]
        if a.retention_mode is not None:
            rollout_cmd.extend(["--retention-mode", a.retention_mode])
        if a.detach_coderabbit_mount is not None:
            rollout_cmd.extend(["--detach-coderabbit-mount", a.detach_coderabbit_mount])
        if a.tmp_size_limit is not None:
            rollout_cmd.extend(["--tmp-size-limit", a.tmp_size_limit])
        if a.require_idle:
            rollout_cmd.append("--require-idle")
        if a.backup_max_bytes is not None:
            rollout_cmd.extend(["--backup-max-bytes", str(a.backup_max_bytes)])
        if a.backup_keep is not None:
            rollout_cmd.extend(["--backup-keep", str(a.backup_keep)])
        if a.remote_mcp_mode is not None:
            rollout_cmd.extend(["--remote-mcp-mode", a.remote_mcp_mode])
        if health_mode is not None:
            rollout_cmd.extend(["--instance-health-mode", health_mode])
        if gate_mode is not None:
            rollout_cmd.extend(["--merge-gate-mode", gate_mode])
        if a.page_picture_mode is not None:
            rollout_cmd.extend(["--page-picture-mode", a.page_picture_mode])
        if a.recover_crashloop:
            rollout_cmd.append("--recover-crashloop")
        if catalog is not None:
            rollout_cmd.extend(["--review-catalog", controller_option(before, "review-catalog")])
        if staged_catalog is not None:
            rollout_cmd.extend(["--switch-review-catalog", str(catalog)])
        prepare_review_catalog(catalog, staged_catalog)
        rollout_cmd.extend(["--namespace", NAMESPACE, "--deployment", DEPLOYMENT, "--kubectl", *KUBECTL_COMMAND])
        rollout_id = uuid.uuid4().hex
        _begin_helper_rollout_locked(HELPER_SELECTOR, HELPER_RELEASES, old_source, old_image,
                                     a.source, a.fcd_sha256, a.image,
                                     recover_crashloop=a.recover_crashloop,
                                     rollout_id=rollout_id, replay_sha256=durable_candidate_replay_digest(),
                                     catalog=catalog_switch_intent(catalog, staged_catalog), asset_binding=a.assets)
        rollback = {"rollback_image": old_image, "rollback_snapshot": str(snap)}
        try:
            rollout_env = {**os.environ, "FC_ROLLOUT_ID": rollout_id, "FC_ROLLOUT_CUSTODY_FDS": ",".join(map(str, lock_descriptors))}
            rollout = subprocess.run(rollout_cmd, capture_output=True, text=True,
                                     timeout=a.drain_seconds + 600, pass_fds=lock_descriptors, env=rollout_env)
        except (DeployError, OSError, ValueError, subprocess.SubprocessError) as error:
            return _fail_rollout_locked("rollout_failed", error=str(error)[:300], **rollback)
        if rollout.returncode != 0:
            return _fail_rollout_locked("rollout_failed", stderr=rollout.stderr[-600:], **rollback)
        log("rolled_out", result=rollout.stdout.strip()[-600:])
        try:
            checked = verify(a.source, a.image)
            assets = verify_assets(a.assets, a.source)
        except (DeployError, OSError, subprocess.SubprocessError) as error:
            return _fail_rollout_locked("rollout_unverified", error=str(error)[:300], **rollback)
        # The image and its embedded source are now independently observed.
        # Keep the old helper generation until this point, and write the new
        # selection while both the generation and phase locks remain held.
        try:
            selected = _select_verified_helper_generation_locked(HELPER_SELECTOR, HELPER_RELEASES,
                                                                  a.source, a.fcd_sha256)
        except DeployError as error:
            return _fail_rollout_locked("helper_selection_failed", error=str(error)[:300], **rollback)
        log("verified", source=a.source, image=a.image, assets=assets,
            helper_generation=selected["current"]["source"], **checked)
        try:
            log("pruned", **prune_after_deploy({a.image.split("@", 1)[1], old_image.split("@", 1)[1]}
                                              | recent_release_images(),
                                              releases=HELPER_RELEASES, selector=HELPER_SELECTOR,
                                              launcher=HELPER_LAUNCHER))
        except Exception as e:
            log("prune_skipped", error=str(e)[:200])  # the deploy itself already succeeded
        try:
            log("staging_pruned", **prune_staging(HERE if STAGING_NAME.fullmatch(HERE.name) else HERE.parent))
        except (DeployError, OSError) as e:
            log("staging_prune_skipped", error=str(e)[:200])
    return 0


def session_ended(_signal, _frame):
    raise DeployError("deploy host session ended")


if __name__ == "__main__":
    signal.signal(signal.SIGHUP, session_ended)
    signal.signal(signal.SIGTERM, session_ended)
    try:
        sys.exit(main())
    except (DeployError, OSError, subprocess.SubprocessError) as e:
        log("failed", error=str(e))
        sys.exit(1)
