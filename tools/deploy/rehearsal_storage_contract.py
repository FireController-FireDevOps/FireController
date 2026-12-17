"""Trusted installer ABI and report handoff for scoped schema rehearsals."""
from contextlib import ExitStack, contextmanager
import json
import os
from pathlib import Path
import re
import stat
import subprocess

from artifact_retention import Refuse
from rehearsal_storage import inspect_candidate, StorageRefusal


ABI = "fc-rehearsal-storage-v1"
POLICY_FIELDS = {"abi", "aggregate_bytes", "protected_root", "launcher",
                 "launcher_sha256", "qualified_runner_sha256"}


def validate_policy(policy, runner_sha256):
    """Check administrator policy before mkdir/staging or any runner startup."""
    if not isinstance(policy, dict) or set(policy) != POLICY_FIELDS or policy["abi"] != ABI:
        raise Refuse("explicit storage ABI v1 policy required")
    for field in ("launcher_sha256", "qualified_runner_sha256"):
        if not isinstance(policy[field], str) or not re.fullmatch(r"[0-9a-f]{64}", policy[field]):
            raise Refuse("exact storage implementation digests required")
    if runner_sha256 != policy["qualified_runner_sha256"]:
        raise Refuse("runner digest not qualified for read-only lease and bounded storage ABI v1")
    for field in ("protected_root", "launcher"):
        value = policy[field]
        if not isinstance(value, str) or "\0" in value or not Path(value).is_absolute():
            raise Refuse("absolute storage policy paths required")
    n = policy["aggregate_bytes"]
    if type(n) is not int or not 0 < n <= 16 * 1024**3:
        raise Refuse("explicit bounded aggregate volume required")
    return policy


@contextmanager
def admit(policy, runner_sha256, work_root):
    """Pin the hard-bounded operation root and verify the trusted launcher."""
    operation = __import__("rehearsal_operation")
    policy = validate_policy(policy, runner_sha256)
    launcher, info = operation.checked_file(policy["launcher"], policy["launcher_sha256"], 32 * 1024**2)
    root = Path(work_root)
    if root in launcher.parents or not info.st_mode & stat.S_IXUSR:
        raise Refuse("trusted executable launcher required outside rehearsal root")
    try:
        subprocess.run([str(launcher), "--probe"], check=True, timeout=5,
                       stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                       env={"LC_ALL": "C"})
        operation.checked_file(launcher, policy["launcher_sha256"], 32 * 1024**2)
    except (OSError, subprocess.SubprocessError) as exc:
        raise Refuse("installed rehearsal launcher cannot enforce scoped writes") from exc
    with ExitStack() as custody:
        try:
            fd = custody.enter_context(inspect_candidate(
                root, protected_root=policy["protected_root"], max_bytes=policy["aggregate_bytes"]))
        except (OSError, StorageRefusal) as exc:
            raise Refuse(f"unqualified rehearsal volume: {exc}") from exc
        yield fd, launcher, info


def publish_report(work, revision):
    """Move already durable checked bytes to the canonical receipt path, no replacement.

    Caller must have reaped the scoped child and re-established consumer
    custody. No terminal evidence is emitted here or on any partial failure.
    """
    operation = __import__("rehearsal_operation")
    work = Path(work)
    output = work / "output"
    staged = output / "rehearsal.json"
    canonical = work / "rehearsal.json"
    if (output.is_symlink() or not output.is_dir()
            or output.is_mount() or {p.name for p in output.iterdir()} != {staged.name}):
        raise Refuse("unexpected scoped report output")
    expected, semantics = operation.checked_report(staged, revision)
    before = staged.lstat()
    if before.st_nlink != 1 or before.st_dev != work.stat().st_dev:
        raise Refuse("non-exclusive scoped report")
    try:
        # Atomic no-replace publication in the trusted parent. Recheck bytes
        # and inode on the destination before consuming the staged name.
        os.link(staged, canonical, follow_symlinks=False)
        after = canonical.lstat()
        if (after.st_dev, after.st_ino, after.st_nlink) != (before.st_dev, before.st_ino, 2):
            raise Refuse("scoped report changed during publication")
        if operation.checked_report(canonical, revision) != (expected, semantics):
            raise Refuse("scoped report bytes changed during publication")
        operation.sync_directory(work)
        staged.unlink()
        operation.sync_directory(output)
        output.rmdir()
        operation.sync_directory(work)
        final = canonical.lstat()
        if ((final.st_dev, final.st_ino, final.st_nlink) != (before.st_dev, before.st_ino, 1)
                or operation.checked_report(canonical, revision) != (expected, semantics)):
            raise Refuse("published scoped report changed during durable handoff")
    except OSError as exc:
        raise Refuse("scoped report publication/cleanup failed") from exc
    return expected, semantics


def require_pinned_root(path, fd):
    opened, current = os.fstat(fd), Path(path).lstat()
    if ((opened.st_dev, opened.st_ino) != (current.st_dev, current.st_ino)
            or not stat.S_ISDIR(current.st_mode)):
        raise Refuse("rehearsal mount changed after admission")


def read_installer_policy(path):
    """Safe bounded loading for the two operator-facing command lines."""
    operation = __import__("rehearsal_operation")
    try:
        _, _, raw = operation.verified_file(path, 32768, retain_bytes=True)
        return json.loads(raw)
    except (OSError, ValueError) as exc:
        raise Refuse("cannot load installer storage policy") from exc


def retire_failed_launch_scaffold(work, launcher_sha256):
    """On a proven terminal failure, remove only exact/empty scope scaffolding.

    Any payload (report/temp residue or changed wrapper) keeps the workspace
    unresolved. Existing duplicate disposal still must qualify all remaining
    inventory, source equivalence and durable receipts.
    """
    operation = __import__("rehearsal_operation")
    work = Path(work)
    wrapper = work / "write-scope"
    _, info = operation.checked_file(wrapper, launcher_sha256, 32 * 1024**2)
    if info.st_nlink != 1:
        raise Refuse("scoped failure launcher has another link")
    for name in ("output", "tmp"):
        child = work / name
        if child.is_symlink() or not child.is_dir() or child.is_mount() or any(child.iterdir()):
            raise Refuse("scoped failure output remains unresolved")
    try:
        (work / "output").rmdir()
        current = wrapper.lstat()
        if operation.file_identity(info) != operation.file_identity(current):
            raise Refuse("scoped failure launcher changed")
        wrapper.unlink()
        operation.sync_directory(work)
    except OSError as exc:
        raise Refuse("scoped failure cleanup remains unresolved") from exc
