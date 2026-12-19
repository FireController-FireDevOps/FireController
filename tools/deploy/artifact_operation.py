#!/usr/bin/env python3
"""Run an enrolled operation or consumer under the artifact-retention lease."""
import argparse
import fcntl
import hashlib
import json
import os
import re
from pathlib import Path
import subprocess
import time

import owned_group
from artifact_retention import (
    MAX_MANIFEST_BYTES, MAX_TERMINAL_RECEIPT_BYTES, Refuse, artifact_identity, bounded_json, bounded_regular_file,
    canonical_relative, lease_environment, open_lease, publish_new_json, regular, validate_lease,
    publication_attestation, receipt_witness, receipt_witness_path, require_descriptor, require_entrypoint_stdio, validated_entries,
    write_report,
)


def lease_subprocess_options(*, required=False, expected_mode=None):
    """Preserve managed custody through a foreground local subprocess boundary."""
    if expected_mode not in (None, "READ", "WRITE"):
        raise Refuse("invalid expected artifact lease mode")
    raw = os.environ.get("FC_ARTIFACT_LEASE_FD")
    identity = os.environ.get("FC_ARTIFACT_LEASE_IDENTITY")
    if raw is None and identity is None and not required and expected_mode is None:
        return {}
    expected = re.fullmatch(r"([0-9]{1,20}):([0-9]{1,20}):(READ|WRITE)", identity or "")
    if raw is None or not re.fullmatch(r"[0-9]{1,10}", raw) or int(raw) < 3 or expected is None:
        raise Refuse("valid inherited artifact lease required")
    if expected_mode is not None and expected[3] != expected_mode:
        raise Refuse(f"inherited artifact lease must be {expected_mode}")
    fd = int(raw)
    try:
        duplicate = os.dup(fd)
        try:
            lease = os.fdopen(duplicate, "r+")
        except BaseException:
            os.close(duplicate)
            raise
        with lease:
            validate_lease(lease)
            st = os.fstat(lease.fileno())
            if (st.st_dev, st.st_ino) != (int(expected[1]), int(expected[2])):
                raise Refuse("inherited artifact lease identity changed")
            # fdinfo reports locks on this open file description (including
            # stdlib dup), not locks that happen to exist on the same pathname.
            # Never probe by taking a new lock or upgrading/dropping this one.
            with open(f"/proc/self/fdinfo/{lease.fileno()}", "rb") as status:
                body = status.read(8193)
            flock_lines = [line for line in body.splitlines()
                           if line.startswith(b"lock:") and b"FLOCK" in line.split()]
            matching = None if len(flock_lines) != 1 else re.fullmatch(
                rb"lock:\s+\d+:\s+FLOCK\s+ADVISORY\s+(READ|WRITE)\s+-?\d+\s+"
                rb"([0-9a-f]+):([0-9a-f]+):([0-9]+)\s+0\s+EOF", flock_lines[0])
            if (len(body) > 8192 or matching is None or matching[1] != expected[3].encode("ascii")
                    or (int(matching[2],16), int(matching[3],16), int(matching[4])) !=
                    (os.major(st.st_dev), os.minor(st.st_dev), st.st_ino)):
                raise Refuse("expected inherited artifact flock is not held")
    except (OSError, OverflowError) as error:
        raise Refuse("unavailable inherited artifact lease") from error
    return {"pass_fds": (fd,)}


def enrolled_source_identities(root, entries, lock_stat, manifest_stat):
    protected = {(s.st_dev, s.st_ino) for s in (lock_stat, manifest_stat)}
    identities = []
    sources = set()
    for entry in entries:
        try:
            _, info = regular(root, entry["path"])
        except FileNotFoundError:
            identities.append(None)
        else:
            identity = (info.st_dev, info.st_ino)
            if identity in protected:
                raise Refuse("workflow metadata cannot be a cleanup artifact")
            if identity in sources:
                raise Refuse("enrolled sources alias the same file")
            sources.add(identity)
            identities.append(artifact_identity(info))
    # Recovery paths may be shared. Keep each identity pass independent.
    for recovery_path in dict.fromkeys(entry["recovery_path"] for entry in entries):
        try:
            _, info = regular(root, recovery_path)
        except FileNotFoundError:
            continue
        if (info.st_dev, info.st_ino) in sources:
            raise Refuse("recovery copy aliases a deletion candidate")
    return identities


def require_unused_receipt_paths(receipt, witness):
    """A lookup failure other than proven absence must not start a producer."""
    for candidate in (receipt, witness):
        try:
            os.lstat(candidate)
        except FileNotFoundError:
            continue
        except OSError as exc:
            raise Refuse("cannot establish an unused terminal receipt path") from exc
        raise Refuse("terminal receipt already exists")


def execute(root, lock_path, command, manifest_path=None, consumer=False, producer_only=False):
    if consumer and producer_only:
        raise Refuse("consumer and unenrolled producer modes are exclusive")
    root = Path(root)
    if root.resolve() != root or not root.is_dir() or not command:
        raise Refuse("canonical existing root and command required")
    # Direct library calls also route child stdout to FD 2.
    require_descriptor(2, readable=False, purpose="writable stderr required for operation output")
    with open_lease(lock_path) as lock:
        fcntl.flock(lock, (fcntl.LOCK_SH if consumer else fcntl.LOCK_EX) | fcntl.LOCK_NB)
        lock_stat = os.fstat(lock.fileno())
        if consumer or producer_only:
            if manifest_path is not None:
                raise Refuse("unenrolled operations cannot issue terminal receipts")
        else:
            if manifest_path is None:
                raise Refuse("bounded enrollment manifest required")
            data, manifest_stat = bounded_regular_file(manifest_path, MAX_MANIFEST_BYTES)
            manifest = bounded_json(data)
            entries = validated_entries(manifest)
            if any(entry.get("kind") not in ("build", "rehearsal-copy")
                   or entry.get("terminal") is not True for entry in entries):
                raise Refuse("terminal build or rehearsal-copy enrollment required")
            relative = canonical_relative(manifest.get("workflow_receipt"))
            # Receipt is top-level and new, never an alias to an earlier operation.
            if "/" in relative:
                raise Refuse("receipt must be a new top-level file")
            receipt_path = root / relative
            witness_path = receipt_witness_path(receipt_path)
            if any(entry[key].split("/", 1)[0] in (receipt_path.name, witness_path.name)
                   for entry in entries for key in ("path", "recovery_path")):
                raise Refuse("receipt metadata overlaps enrollment")
            require_unused_receipt_paths(receipt_path, witness_path)
            enrolled_source_identities(root, entries, lock_stat, manifest_stat)
        env = dict(os.environ, **lease_environment(lock, exclusive=not consumer))
        try:
            owned_group.require_waitable_child()
        except owned_group.Unsettled as error:
            raise Refuse(str(error)) from error
        # Ctrl-C, errors and leftover members all stop the group while the
        # lease is still held. Ctrl-C during launch or settlement is raised
        # only once the group has settled.
        try:
            with owned_group.deferred_interrupt() as interrupt:
                process = subprocess.Popen(command, cwd=root, start_new_session=True,
                                           stdout=2, pass_fds=(lock.fileno(),), env=env)
                code, left = owned_group.wait(process, cancelled=interrupt.pending)
        except owned_group.Unsettled:
            raise Refuse("operation group did not stop; lease custody unresolved") from None
        if left:
            raise Refuse("operation left descendants; they were stopped; no terminal receipt issued")
        if code != 0:
            raise Refuse("operation failed; no terminal receipt issued")
        if consumer or producer_only:
            return {"state": "consumer_finished" if consumer else "producer_finished_unenrolled"}
        final_data, final_manifest_stat = bounded_regular_file(manifest_path, MAX_MANIFEST_BYTES)
        if final_data != data:
            raise Refuse("enrollment changed during operation")
        identities = enrolled_source_identities(root, entries, lock_stat, final_manifest_stat)
        result = {"state": "terminal", "finished_at": time.time(), "root": str(root),
                  "manifest_sha256": hashlib.sha256(data).hexdigest(),
                  "lock_identity": [lock_stat.st_dev, lock_stat.st_ino],
                  "identity_version": 1, "artifact_identities": identities}
        publish_new_json(receipt_path, result)
        # No witness may be created unless the preceding publication returned
        # successfully. A leftover receipt alone is inspectable, not authority.
        receipt_data, receipt_stat = bounded_regular_file(
            receipt_path, MAX_TERMINAL_RECEIPT_BYTES, private_mask=0o022)
        if bounded_json(receipt_data) != result:
            raise Refuse("terminal receipt changed before publication witness")
        witness = receipt_witness(receipt_data, receipt_stat)
        publish_new_json(witness_path, witness)
        witness_data, witness_stat = bounded_regular_file(
            witness_path, MAX_TERMINAL_RECEIPT_BYTES, private_mask=0o022)
        if bounded_json(witness_data) != witness:
            raise Refuse("publication witness changed before success handoff")
        # Only the separately captured output of the successful invocation
        # carries this handoff. Never store it with the receipt or witness.
        return dict(result, publication_attestation=publication_attestation(
            receipt_path, receipt_data, receipt_stat, witness_data, witness_stat,
            result["manifest_sha256"], lock_stat))


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--root", required=True, type=Path)
    p.add_argument("--lock-file", required=True, type=Path)
    p.add_argument("--manifest", type=Path)
    modes = p.add_mutually_exclusive_group()
    modes.add_argument("--consumer", action="store_true")
    modes.add_argument("--producer-only", action="store_true",
                       help="exclusive custody only; no enrollment or terminal receipt")
    p.add_argument("command", nargs=argparse.REMAINDER)
    a = p.parse_args()
    command = a.command[1:] if a.command[:1] == ["--"] else a.command
    require_entrypoint_stdio()
    write_report(json.dumps(execute(a.root, a.lock_file, command, a.manifest, a.consumer, a.producer_only)))


if __name__ == "__main__":
    main()
