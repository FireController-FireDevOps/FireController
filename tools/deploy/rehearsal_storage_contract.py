"""Trusted installer ABI and report handoff for scoped schema rehearsals."""
from contextlib import ExitStack, contextmanager
import json
import os
from pathlib import Path
import re
import stat
import subprocess

from artifact_retention import Refuse, bounded_json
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
                root, protected_root=policy["protected_root"], max_bytes=policy["aggregate_bytes"],
                require_exec=True))
        except (OSError, StorageRefusal) as exc:
            raise Refuse(f"unqualified rehearsal volume: {exc}") from exc
        yield fd, launcher, info


def _exact_scoped_inventory(directory, expected_name=None):
    """Read at most two entries for an exact empty or singleton inventory."""
    with os.scandir(directory) as entries:
        first = next(entries, None)
        if expected_name is None:
            return first is None
        return first is not None and first.name == expected_name and next(entries, None) is None


def prepare_report_handoff(work, revision, operation_identity, result_identity, require_current):
    """Publish nonterminal owner proof before mutating any report names."""
    operation = __import__("rehearsal_operation")
    work = Path(work)
    output = work / "output"
    report = output / "rehearsal.json"
    require_current()
    work_stat, output_stat = work.lstat(), output.lstat()
    if (not stat.S_ISDIR(work_stat.st_mode) or not stat.S_ISDIR(output_stat.st_mode)
            or work_stat.st_dev != output_stat.st_dev or output.is_mount()
            or not _exact_scoped_inventory(output, report.name)):
        raise Refuse("unexpected scoped report output")
    before = report.lstat()
    hashes = operation.checked_report(report, revision)
    if (not stat.S_ISREG(before.st_mode) or before.st_dev != work_stat.st_dev
            or before.st_nlink != 1
            or operation.file_identity(report.lstat()) != operation.file_identity(before)):
        raise Refuse("non-exclusive or changed scoped report")
    pins = dict(work_identity=(work_stat.st_dev, work_stat.st_ino),
                output_identity=(output_stat.st_dev, output_stat.st_ino),
                report_identity=(before.st_dev, before.st_ino), report_hashes=hashes)
    pending = work / "report-handoff-intent.json"
    data = work / "data"
    data_stat = data.lstat()
    if (not stat.S_ISDIR(data_stat.st_mode) or data_stat.st_dev != work_stat.st_dev
            or [data_stat.st_dev, data_stat.st_ino] != result_identity.get("data_identity")):
        raise Refuse("scoped report data directory changed")
    require_current()
    # Sync the already-verified source names before making their intent durable.
    operation.sync_directory(output)
    operation.sync_directory(data)
    require_current()
    if (operation.file_identity(output.lstat()) != operation.file_identity(output_stat)
            or operation.file_identity(data.lstat()) != operation.file_identity(data_stat)
            or operation.file_identity(report.lstat()) != operation.file_identity(before)):
        raise Refuse("scoped report staging changed during sync")
    operation.new_json(pending, {
        "state": "scoped_report_handoff_pending", "revision": revision,
        "operation": operation_identity, "result": result_identity, "report": pins,
    })
    return pending, pending.lstat(), pins


def finish_report_handoff(pending, expected):
    """Remove this invocation's intent only after terminal receipt durability."""
    operation = __import__("rehearsal_operation")
    if operation.file_identity(pending.lstat()) != operation.file_identity(expected):
        raise Refuse("scoped report intent changed")
    pending.unlink()
    operation.sync_directory(pending.parent)


def _sync_handoff_boundary(work, sync_directory, require_current):
    """Persist the owning directory entry between live custody checks."""
    require_current()
    sync_directory(work)
    require_current()


def resume_report_handoff(work, revision, *, work_identity, output_identity,
                          report_identity, report_hashes, require_current, before_publish=None):
    """Resume only from independent durable owner pins and present custody.

    The caller must prove the original runner terminal and reload its durable
    pre-publication record. This never publishes terminal evidence itself.
    """
    operation = __import__("rehearsal_operation")
    work = Path(work)
    output = work / "output"
    staged = output / "rehearsal.json"
    canonical = work / "rehearsal.json"

    def identity(info):
        return info.st_dev, info.st_ino

    def optional(path):
        try:
            return path.lstat()
        except FileNotFoundError:
            return None

    def observe():
        require_current()
        root = work.lstat()
        if not stat.S_ISDIR(root.st_mode) or identity(root) != work_identity:
            raise Refuse("report handoff work identity changed")
        directory = optional(output)
        if directory is not None and (not stat.S_ISDIR(directory.st_mode)
                or identity(directory) != output_identity or output.is_mount()):
            raise Refuse("report handoff output identity changed")
        staged_info = optional(staged) if directory is not None else None
        canonical_info = optional(canonical)
        entries = [(p, info) for p, info in ((staged, staged_info),
                   (canonical, canonical_info)) if info is not None]
        if not entries or any(pin[0] != root.st_dev for pin in (output_identity, report_identity)):
            raise Refuse("report handoff has no exact report")
        if directory is not None and not _exact_scoped_inventory(
                output, staged.name if staged_info is not None else None):
            raise Refuse("unexpected scoped report output")
        for path, info in entries:
            if (not stat.S_ISREG(info.st_mode) or identity(info) != report_identity
                    or info.st_nlink != len(entries)
                    or operation.checked_report(path, revision) != report_hashes):
                raise Refuse("report handoff identity or bytes changed")
        return directory is not None, staged_info is not None, canonical_info is not None

    try:
        has_output, has_staged, has_canonical = observe()
        _sync_handoff_boundary(work, operation.sync_directory, require_current)
        if observe() != (has_output, has_staged, has_canonical):
            raise Refuse("report handoff changed during durability check")
        if before_publish is not None:
            before_publish()
            if observe() != (has_output, has_staged, has_canonical):
                raise Refuse("report handoff changed during launcher retirement")
        if not has_canonical:
            require_current()
            os.link(staged, canonical, follow_symlinks=False)
            if observe() != (True, True, True):
                raise Refuse("report handoff did not retain both exact names")
        operation.sync_directory(work)
        if has_staged:
            if observe() != (True, True, True):
                raise Refuse("report handoff changed before staged removal")
            staged.unlink()
        if has_output:
            if observe() != (True, False, True):
                raise Refuse("report handoff changed before output cleanup")
            operation.sync_directory(output)
            output.rmdir()
        operation.sync_directory(work)
        if observe() != (False, False, True):
            raise Refuse("report handoff did not finish in its canonical state")
    except OSError as exc:
        raise Refuse("scoped report handoff remains incomplete") from exc
    return report_hashes


def _opened_mount_identity(fd):
    try:
        with open(f"/proc/self/fdinfo/{fd}", encoding="ascii") as info:
            ids = [int(line.split()[1]) for line in info if line.startswith("mnt_id:")]
    except (OSError, ValueError, IndexError) as exc:
        raise Refuse("cannot bind scoped report mount identity") from exc
    if len(ids) != 1 or ids[0] <= 0:
        raise Refuse("cannot bind scoped report mount identity")
    return ids[0]


def _open_current_root(path):
    try:
        return os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC)
    except OSError as exc:
        raise Refuse("cannot open the admitted rehearsal root") from exc


def require_pinned_root(path, fd):
    path = Path(path)
    current_fd = _open_current_root(path)
    try:
        opened, observed, current = os.fstat(fd), os.fstat(current_fd), path.lstat()

        def identity(info):
            return info.st_dev, info.st_ino, info.st_uid, info.st_gid

        if (not all(stat.S_ISDIR(info.st_mode) for info in (opened, observed, current))
                or identity(opened) != identity(observed) or identity(observed) != identity(current)):
            raise Refuse("rehearsal mount changed after admission")
        if any(info.st_uid != os.geteuid() or stat.S_IMODE(info.st_mode) != 0o700
               for info in (opened, observed, current)):
            raise Refuse("operator-owned private rehearsal root required")
        mount_id = _opened_mount_identity(fd)
        if _opened_mount_identity(current_fd) != mount_id:
            raise Refuse("rehearsal mount changed after admission")
        return mount_id
    except OSError as exc:
        raise Refuse("cannot recheck the admitted rehearsal mount") from exc
    finally:
        os.close(current_fd)


def report_mount_identity(root, fd=None):
    """Bind report settlement to the same native opened storage mount."""
    if fd is None:
        opened = _open_current_root(root)
        try:
            return require_pinned_root(root, opened)
        finally:
            os.close(opened)
    return require_pinned_root(root, fd)


def read_installer_policy(path):
    """Safe bounded loading for the two operator-facing command lines."""
    operation = __import__("rehearsal_operation")
    try:
        _, _, raw = operation.verified_file(path, 32768, retain_bytes=True)
        value = bounded_json(raw, object_pairs_hook=operation.unique_report_fields)
        if not isinstance(value, dict):
            raise ValueError("installer storage policy must be a JSON object")
        return value
    except (OSError, ValueError) as exc:
        raise Refuse("cannot load installer storage policy") from exc


SCOPED_FAILURE_RECORD_MAX_BYTES = 64 * 1024


class ScopedFailureOutputUnresolved(Refuse):
    """Qualified output directory held nonempty; no cleanup authorized."""


def _require_scoped_failure_record_size(record):
    # Match publish_new_json's canonical settings; it writes no newline.
    if len(json.dumps(record, sort_keys=True).encode("utf-8")) > SCOPED_FAILURE_RECORD_MAX_BYTES:
        raise Refuse("scoped failure record exceeds the recovery limit")


def _failed_scaffold_identity(path, *, directory, check_empty=True):
    operation = __import__("rehearsal_operation")
    info = path.lstat()
    if directory:
        if (not stat.S_ISDIR(info.st_mode) or path.is_mount()
                or info.st_uid != os.geteuid() or info.st_mode & 0o022):
            raise Refuse("scoped failure output remains unresolved")
        if check_empty and not _exact_scoped_inventory(path):
            if path.name == "output":
                raise ScopedFailureOutputUnresolved("scoped failure output remains unresolved")
            raise Refuse("scoped failure output remains unresolved")
    elif not stat.S_ISREG(info.st_mode) or info.st_nlink != 1:
        raise Refuse("scoped failure launcher has another link or is unavailable")
    return list(operation.file_identity(info))


def _failed_scaffold_inventory(work, launcher_sha256):
    operation = __import__("rehearsal_operation")
    wrapper = work / "write-scope"
    _, verified = operation.checked_file(wrapper, launcher_sha256, 32 * 1024**2)
    identities = {name: _failed_scaffold_identity(
                      work / name, directory=name != "write-scope", check_empty=name != "output")
                  for name in ("output", "tmp", "write-scope")}
    if identities["write-scope"] != list(operation.file_identity(verified)):
        raise Refuse("scoped failure launcher changed")
    info = work.lstat()
    if (work.resolve() != work or not stat.S_ISDIR(info.st_mode)
            or info.st_uid != os.geteuid() or info.st_mode & 0o022
            or any(entry[0] != info.st_dev for entry in identities.values())):
        raise Refuse("scoped failure workspace identity differs")
    # The typed refusal certifies a nonempty output, not an unverified scaffold.
    # Check it only after tmp, launcher and workspace custody have all passed.
    if _failed_scaffold_identity(work / "output", directory=True) != identities["output"]:
        raise Refuse("scoped failure output changed")
    return {"work": [info.st_dev, info.st_ino], "entries": identities}


def _resume_failed_scaffold(work, inventory, launcher_sha256, *, require_current=lambda: None):
    """Apply only the next exact scaffold remove under current owner custody."""
    operation = __import__("rehearsal_operation")
    info = work.lstat()
    if (work.resolve() != work or not stat.S_ISDIR(info.st_mode)
            or info.st_uid != os.geteuid() or info.st_mode & 0o022
            or inventory.get("work") != [info.st_dev, info.st_ino]):
        raise Refuse("scoped failure intent belongs to another workspace")
    entries = inventory.get("entries")
    if (not isinstance(entries, dict) or set(entries) != {"output", "tmp", "write-scope"}
            or any(not isinstance(entry, list) or len(entry) != 8 or entry[0] != info.st_dev
                   for entry in entries.values())):
        raise Refuse("scoped failure intent has incomplete identities")
    present = {}
    for name in ("tmp", "output", "write-scope"):
        try:
            actual = _failed_scaffold_identity(work / name, directory=name != "write-scope")
        except FileNotFoundError:
            actual = None
        if actual is not None and actual != entries[name]:
            raise Refuse("scoped failure scaffold changed")
        present[name] = actual is not None
    if not present["tmp"] or (present["output"] and not present["write-scope"]):
        raise Refuse("scoped failure scaffold removal order differs")
    if present["write-scope"]:
        _, verified = operation.checked_file(work / "write-scope", launcher_sha256, 32 * 1024**2)
        if list(operation.file_identity(verified)) != entries["write-scope"]:
            raise Refuse("scoped failure launcher changed")
    try:
        if present["output"]:
            if _failed_scaffold_identity(work / "output", directory=True) != entries["output"]:
                raise Refuse("scoped failure output changed")
            require_current()
            (work / "output").rmdir()
            operation.sync_directory(work)
        if present["write-scope"]:
            if _failed_scaffold_identity(work / "write-scope", directory=False) != entries["write-scope"]:
                raise Refuse("scoped failure launcher changed")
            require_current()
            (work / "write-scope").unlink()
        operation.sync_directory(work)
    except OSError as exc:
        raise Refuse("scoped failure cleanup remains unresolved") from exc


def retire_failed_launch_scaffold(work, launcher_sha256):
    """Retire exact empty scaffold while the qualified caller owns custody."""
    work = Path(work)
    _resume_failed_scaffold(work, _failed_scaffold_inventory(work, launcher_sha256), launcher_sha256)


def bounded_failure_provenance(root, data, mount_fd, custody, consumer):
    """Witness original bounded failure custody while all leases remain held."""
    require_pinned_root(root, mount_fd)
    root_info = os.fstat(mount_fd)
    data_info = data.lstat()
    own = os.fstat(consumer.fileno())
    if (not isinstance(custody, dict) or set(custody) != {"root_identity", "leases"}
            or custody["root_identity"] != [root_info.st_dev, root_info.st_ino]
            or not isinstance(custody["leases"], list) or len(custody["leases"]) != 3
            or not stat.S_ISDIR(data_info.st_mode) or data.resolve() != data
            or data.is_mount() or data_info.st_dev != root_info.st_dev
            or data_info.st_uid != os.geteuid() or data_info.st_mode & 0o077):
        raise Refuse("bounded failure custody differs")
    if not _exact_scoped_inventory(data, "firecontroller.sqlite"):
        raise Refuse("unexpected scoped failed database inventory")
    identities = []
    for lease in custody["leases"]:
        if not isinstance(lease, list) or len(lease) != 3 or not isinstance(lease[0], str):
            raise Refuse("bounded failure lease identity differs")
        path = Path(lease[0])
        if not path.is_absolute() or path.resolve() != path or root == path or root in path.parents:
            raise Refuse("bounded failure lease is not independently retained")
        actual = path.lstat()
        if (not stat.S_ISREG(actual.st_mode) or actual.st_nlink != 1
                or lease[1:] != [actual.st_dev, actual.st_ino]
                or lease[1:] in identities):
            raise Refuse("bounded failure lease identity differs")
        identities.append(lease[1:])
    if identities[-1] != [own.st_dev, own.st_ino]:
        raise Refuse("bounded failure consumer lease identity differs")
    with open(f"/proc/self/fdinfo/{mount_fd}", encoding="ascii") as fdinfo:
        mount_ids = [int(line.split()[1]) for line in fdinfo if line.startswith("mnt_id:")]
    if len(mount_ids) != 1 or mount_ids[0] <= 0:
        raise Refuse("bounded failure mount identity unavailable")
    require_pinned_root(root, mount_fd)
    return {"version": 1, "bounded_custody": custody,
            "data_identity": [data_info.st_dev, data_info.st_ino],
            "mount_identity": [mount_ids[0], root_info.st_dev, root_info.st_ino]}


def publish_scoped_launch_failure(work, launcher_sha256, evidence, *, recovery=None, require_current=None):
    """Retain verified owner evidence before changing the launch scaffold.

    The caller still holds and has verified custody. This nonterminal record
    is never disposal authority; uncertain interruption remains inspection-only.
    """
    operation = __import__("rehearsal_operation")
    work = Path(work)
    completion = {
        "failed_foreground_reaped": "failure.json",
        "qualified_supervised_failure_evidence_only": "supervised-failure.json",
    }.get(evidence.get("state"))
    if completion is None:
        raise Refuse("unqualified scoped failure disposition")
    if recovery is not None and (recovery.get("version") != 1
            or not callable(require_current)):
        raise Refuse("unqualified bounded failure provenance")
    check = require_current or (lambda: None)
    extension = {} if recovery is None else {"recovery": recovery}
    pending = work / "scoped-failure-intent.json"
    def publish(path, record):
        _require_scoped_failure_record_size(record)
        try:
            operation.new_json(path, record)
        except OSError as exc:
            raise Refuse("scoped failure record publication remains unresolved") from exc

    try:
        # Neither a new nor a resumed intent may remove scaffold if its terminal
        # evidence cannot subsequently be published and verified by this reader.
        _require_scoped_failure_record_size(evidence)
        if not pending.exists() and not pending.is_symlink():
            check()
            scaffold = _failed_scaffold_inventory(work, launcher_sha256)
            if recovery is not None:
                check()
            publish(pending, {
                "state": "scoped_failure_cleanup_pending",
                "launcher_sha256": launcher_sha256,
                "evidence": evidence,
                "scaffold": scaffold,
                **extension,
            })
        _, pending_info, raw = operation.verified_file(
            pending, SCOPED_FAILURE_RECORD_MAX_BYTES, retain_bytes=True, durable=True)
        intent = json.loads(raw)
        if (pending_info.st_nlink != 1 or not isinstance(intent, dict)
                or set(intent) != {"state", "launcher_sha256", "evidence", "scaffold"} | set(extension)
                or (recovery is not None and intent.get("recovery") != recovery)
                or intent["state"] != "scoped_failure_cleanup_pending"
                or intent["launcher_sha256"] != launcher_sha256 or intent["evidence"] != evidence
                or not isinstance(intent["scaffold"], dict)):
            raise Refuse("scoped failure cleanup identity differs")
        completion_path = work / completion
        completed = completion_path.exists() or completion_path.is_symlink()
        if completed:
            _, completed_info, complete_raw = operation.verified_file(
                completion_path, SCOPED_FAILURE_RECORD_MAX_BYTES, retain_bytes=True, durable=True)
            if (recovery is None or completed_info.st_nlink != 1
                    or json.loads(complete_raw) != evidence
                    or any((work / name).exists() or (work / name).is_symlink()
                           for name in ("output", "write-scope"))):
                raise Refuse("conflicting scoped failure completion")
        _sync_handoff_boundary(work, operation.sync_directory, check)
        if operation.file_identity(pending.lstat()) != operation.file_identity(pending_info):
            raise Refuse("scoped failure intent changed during durability check")
        if require_current is None:
            _resume_failed_scaffold(work, intent["scaffold"], launcher_sha256)
        else:
            _resume_failed_scaffold(work, intent["scaffold"], launcher_sha256, require_current=check)
        if not completed:
            check()
            publish(completion_path, evidence)
    except Refuse:
        raise
    except (OSError, ValueError) as exc:
        raise Refuse("scoped failure cleanup remains unresolved") from exc
    try:
        if operation.file_identity(pending.lstat()) != operation.file_identity(pending_info):
            raise Refuse("scoped failure intent changed")
        check()
        pending.unlink()
        operation.sync_directory(work)
    except OSError as exc:
        raise Refuse("scoped failure intent retirement remains unresolved") from exc
