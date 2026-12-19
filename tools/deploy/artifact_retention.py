#!/usr/bin/env python3
"""Bounded, opt-in retention of redundant operator files. Dry-run by default."""
import argparse
from contextlib import ExitStack
import fcntl
import hashlib
import io
import json
import math
import os
from pathlib import Path
import re
import select
import socket
import stat
import sys
import time


class Refuse(ValueError):
    pass


MAX_MANIFEST_BYTES = 1024**2
MAX_TERMINAL_RECEIPT_BYTES = 128 * 1024
MAX_EXPIRY_TIMESTAMP = 253402300799  # 9999-12-31T23:59:59Z


def require_descriptor(fd, *, readable, purpose):
    """Check access without consuming input, emitting output, or taking ownership."""
    allowed = (os.O_RDONLY, os.O_RDWR) if readable else (os.O_WRONLY, os.O_RDWR)
    try:
        flags = fcntl.fcntl(fd, fcntl.F_GETFL)
        if flags & getattr(os, "O_PATH", 0) or flags & os.O_ACCMODE not in allowed:
            raise OSError("standard descriptor has incorrect access mode")
    except (OSError, ValueError) as exc:
        raise Refuse(purpose) from exc


def require_entrypoint_stdio():
    """Refuse before an open can recycle a missing standard descriptor."""
    require_descriptor(0, readable=True, purpose="readable stdin required")
    require_descriptor(1, readable=False, purpose="writable stdout required for operation report")
    require_descriptor(2, readable=False, purpose="writable stderr required for operation output")
    require_report_stream()


def require_entrypoint_report():
    """Check that a CLI can report a result before dispatching its work."""
    require_descriptor(1, readable=False, purpose="writable stdout required for operation report")
    require_report_stream()


def check_report_pipe(fd):
    """Notice an existing pipe or socket error without probing future delivery."""
    if not hasattr(select, "poll"):
        return
    mode = os.fstat(fd).st_mode
    if not (stat.S_ISFIFO(mode) or stat.S_ISSOCK(mode)):
        return
    poller = select.poll()
    # Errors are delivered regardless of the registered event mask. A full,
    # connected stream is not an error; never wait or write a probe byte.
    poller.register(fd, 0)
    if any(event & (select.POLLERR | select.POLLHUP | select.POLLNVAL)
           for _, event in poller.poll(0)):
        raise OSError("operation report stream is unavailable")
    if stat.S_ISSOCK(mode):
        check_unix_report_peer(fd)


def check_unix_report_peer(fd):
    """Check current write viability without sending payload or owning fd."""
    # Linux supports nonblocking, SIGPIPE-suppressed sends without changing
    # the shared open description. Keep poll-only preflight elsewhere.
    if not hasattr(socket, "MSG_DONTWAIT") or not hasattr(socket, "MSG_NOSIGNAL"):
        return
    # Wrapping an fd under a configured global default timeout can flip
    # its shared blocking mode. Do not attach in that case.
    if socket.getdefaulttimeout() is not None:
        raise OSError("cannot check report socket without changing its mode")
    stream = socket.socket(fileno=fd)
    try:
        if stream.family != socket.AF_UNIX or stream.type != socket.SOCK_STREAM:
            raise OSError("unsupported report socket type")
        try:
            stream.send(b"", socket.MSG_DONTWAIT | socket.MSG_NOSIGNAL)
        except BlockingIOError:
            pass  # Backpressure does not establish peer disconnection.
    finally:
        stream.detach()


def require_report_stream():
    """Validate the text stream independently of standard descriptor 1."""
    # Validate the stream that actually carries the JSON report as well as FD 1.
    # The two descriptors may differ under a supported in-process capture.
    try:
        if sys.stdout is None or not sys.stdout.writable():
            raise OSError("stdout unavailable")
        fd = sys.stdout.fileno()
        # A text report must not silently short-write and return after dispatch.
        # Read the shared descriptor's mode; never change it or probe by writing.
        if not os.get_blocking(fd):
            raise OSError("nonblocking report descriptor is unsupported")
        check_report_pipe(fd)
    except (OSError, ValueError) as exc:
        raise Refuse("writable stdout required for operation report") from exc
    if fd != 1:
        require_descriptor(fd, readable=False, purpose="writable stdout required for operation report")


def bounded_regular_file(path, limit, *, private_mask=None):
    """Read bounded content and its identity from the same regular descriptor."""
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    try:
        before = os.fstat(fd)
        if not stat.S_ISREG(before.st_mode) or before.st_size > limit:
            raise Refuse("unsafe or oversized metadata file")
        if private_mask is not None and (before.st_uid != os.geteuid() or before.st_mode & private_mask):
            raise Refuse("metadata file must be private and operator-owned")
        data = bytearray()
        while len(data) <= limit:
            block = os.read(fd, min(65536, limit + 1 - len(data)))
            if not block:
                break
            data.extend(block)
        after = os.fstat(fd)
    finally:
        os.close(fd)
    if len(data) > limit or (before.st_size, before.st_mtime_ns, before.st_ctime_ns) != (
            after.st_size, after.st_mtime_ns, after.st_ctime_ns):
        raise Refuse("oversized or changed metadata file")
    return bytes(data), after


def publish_new_json(path, data):
    """Publish a complete, synced record without replacing any existing name."""
    path = Path(path)
    directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        try:
            fd = os.open(".", os.O_TMPFILE | os.O_WRONLY, 0o600, dir_fd=directory)
        except OSError as exc:
            raise Refuse("anonymous receipt staging unavailable on the operation filesystem") from exc
        with os.fdopen(fd, "w", encoding="utf-8") as out:
            os.fchmod(fd, 0o600)
            json.dump(data, out, sort_keys=True)
            out.flush()
            os.fsync(fd)
            staged = os.fstat(fd)
            try:
                # Supplying the destination dirfd makes Python use linkat.
                # Following the procfd link publishes the opened anonymous inode.
                os.link(f"/proc/self/fd/{fd}", path.name, dst_dir_fd=directory, follow_symlinks=True)
                os.fsync(directory)
            except BaseException:
                try:
                    final = os.stat(path.name, dir_fd=directory, follow_symlinks=False)
                except FileNotFoundError:
                    pass
                else:
                    if (final.st_dev, final.st_ino) == (staged.st_dev, staged.st_ino):
                        # This call owns only its own in-flight link. Keep any
                        # prior published evidence intact, even on a collision.
                        os.unlink(path.name, dir_fd=directory)
                        os.fsync(directory)
                raise
    finally:
        os.close(directory)


def receipt_witness_path(receipt):
    return receipt.with_name(receipt.name + ".committed")


def receipt_witness(data, info):
    return {"receipt_sha256": hashlib.sha256(data).hexdigest(),
            "receipt_identity": [info.st_dev, info.st_ino]}


def publication_attestation(receipt_path, receipt_data, receipt_stat, witness_data, witness_stat,
                            manifest_sha256, lock_stat):
    """Bind the success handoff, not a self-authenticating on-disk marker.

    The operator must carry this value from a separately observed exit-zero
    producer invocation. Never reconstruct the handoff from residual files.
    """
    payload = {
        "receipt_path": str(receipt_path),
        "receipt_sha256": hashlib.sha256(receipt_data).hexdigest(),
        "receipt_identity": artifact_identity(receipt_stat),
        "witness_sha256": hashlib.sha256(witness_data).hexdigest(),
        "witness_identity": artifact_identity(witness_stat),
        "manifest_sha256": manifest_sha256,
        "lock_identity": [lock_stat.st_dev, lock_stat.st_ino],
    }
    wire = json.dumps(payload, sort_keys=True, separators=(",", ":")).encode()
    return hashlib.sha256(b"firecontroller-artifact-publication-v1\0" + wire).hexdigest()


def artifact_identity(info):
    """Bind a terminal observation to a file instance, not just its pathname."""
    return [info.st_dev, info.st_ino, info.st_ctime_ns]


def lease_environment(lease, *, exclusive):
    """Describe the exact descriptor and mode acquired by the trusted wrapper."""
    fd = lease.fileno()
    info = os.fstat(fd)
    mode = "WRITE" if exclusive else "READ"
    return {"FC_ARTIFACT_LEASE_FD": str(fd),
            "FC_ARTIFACT_LEASE_IDENTITY": f"{info.st_dev}:{info.st_ino}:{mode}"}


def bounded_json(data, **kwargs):
    try:
        return json.loads(data, **kwargs)
    except RecursionError as error:
        raise Refuse("metadata nesting exceeds parser limit") from error


def validate_lease(lease):
    s = os.fstat(lease.fileno())
    if not stat.S_ISREG(s.st_mode) or s.st_uid != os.geteuid() or s.st_mode & 0o022:
        raise Refuse("lease must be a private operator-owned regular file")


def open_lease(path, *, readonly=False):
    # Inspect first so a FIFO cannot block open; NONBLOCK also covers replacement
    # between lstat and open. Ancestors must resolve to this exact canonical path.
    path = Path(path)
    if not path.is_absolute() or path.resolve() != path:
        raise Refuse("lease must have a canonical absolute path")
    before = path.lstat()
    if not stat.S_ISREG(before.st_mode) or before.st_uid != os.geteuid() or before.st_mode & 0o022:
        raise Refuse("unsafe existing lease")
    fd = os.open(path, (os.O_RDONLY if readonly else os.O_RDWR) | os.O_NOFOLLOW | os.O_NONBLOCK)
    if fd < 3:
        # Do not export a lease as a standard stream. Duplication keeps the
        # same open file description (and thus the same flock), not a reopen.
        with ExitStack() as standard_descriptor:
            standard_descriptor.callback(os.close, fd)
            fd = fcntl.fcntl(fd, fcntl.F_DUPFD_CLOEXEC, 3)
    try:
        lease = os.fdopen(fd, "r" if readonly else "r+")
    except BaseException:
        os.close(fd)
        raise
    try:
        validate_lease(lease)
        opened = os.fstat(fd)
        if (before.st_dev, before.st_ino) != (opened.st_dev, opened.st_ino):
            raise Refuse("lease changed during open")
    except BaseException:
        try:
            lease.close()
        except BaseException:
            # Cleanup must not replace the interrupted or refused validation.
            pass
        raise
    return lease


def canonical_relative(relative):
    if (not isinstance(relative, str) or not relative or "\0" in relative or
            Path(relative).as_posix() != relative or "\\" in relative or
            Path(relative).is_absolute() or any(p in (".", "..") for p in relative.split("/"))):
        raise Refuse("non-canonical relative artifact path")
    try:
        os.fsencode(relative)
    except UnicodeEncodeError as exc:
        raise Refuse("artifact path cannot be encoded by the filesystem") from exc
    return relative


def regular(root, relative):
    canonical_relative(relative)
    parts = Path(relative).parts
    if not parts or Path(relative).is_absolute() or any(p in (".", "..") for p in parts):
        raise Refuse("invalid relative artifact path")
    current = root
    for part in parts:
        current = current / part
        s = current.lstat()
        if stat.S_ISLNK(s.st_mode):
            raise Refuse("symlink artifact path")
    if not stat.S_ISREG(s.st_mode):
        raise Refuse("artifact must be a regular file")
    return current, s


def file_version(info):
    return info.st_dev, info.st_ino, info.st_size, info.st_mtime_ns, info.st_ctime_ns


def digest(path, expected, *, durable_root=None):
    flags = os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK
    with ExitStack() as opened:
        directories = []
        if durable_root is not None:
            relative = path.parent.relative_to(durable_root)
            dir_flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
            root_fd = os.open(durable_root, dir_flags)
            opened.callback(os.close, root_fd)
            directories.append((None, root_fd))
            for component in relative.parts:
                child = os.open(component, dir_flags, dir_fd=directories[-1][1])
                opened.callback(os.close, child)
                directories.append((component, child))
        directory = directories[-1][1] if directories else None
        fd = os.open(path.name if directories else path, flags, dir_fd=directory)
        opened.callback(os.close, fd)
        before = os.fstat(fd)
        if not stat.S_ISREG(before.st_mode):
            raise Refuse("artifact must be a regular file")
        if file_version(before) != file_version(expected):
            raise Refuse("artifact changed since enrollment selection")
        h = hashlib.sha256()
        remaining = expected.st_size
        while remaining:
            block = os.read(fd, min(65536, remaining))
            if not block:
                raise Refuse("artifact shortened during verification")
            remaining -= len(block)
            h.update(block)
        if file_version(os.fstat(fd)) != file_version(expected):
            raise Refuse("artifact changed during verification")
        if directories:
            os.fsync(fd)
            # Persist every path component, starting at the file's
            # containing directory and ending at the enrollment root.
            for _, ancestor_fd in reversed(directories):
                os.fsync(ancestor_fd)
            if (file_version(os.stat(path.name, dir_fd=directory, follow_symlinks=False)) != file_version(before)
                    or not os.path.samestat(os.fstat(root_fd), durable_root.lstat())
                    or any(not os.path.samestat(os.fstat(child_fd),
                              os.stat(component, dir_fd=parent_fd, follow_symlinks=False))
                           for (_, parent_fd), (component, child_fd)
                           in zip(directories, directories[1:]))):
                raise Refuse("recovery copy changed during durability proof")
        after = os.fstat(fd)
        if file_version(before) != file_version(after):
            raise Refuse("artifact changed during verification")
    return h.hexdigest(), after


def mapping_links(proc):
    try:
        links = list((proc / "map_files").iterdir())
        # An exited leader can expose an empty map_files directory while a
        # surviving thread still owns mappings. Never infer absence from it.
        if not links and any(thread.name.isdigit() and thread.name != proc.name
                             for thread in (proc / "task").iterdir()):
            raise Refuse("empty leader mapping inventory with surviving threads")
        return links
    except FileNotFoundError:
        if proc.exists():
            raise Refuse("mapping inventory unavailable for a live process")
        return []  # Process exited during inventory.


def thread_reference_links(proc):
    """Stream thread cwd and descriptors; neither is necessarily shared."""
    try:
        for thread in (proc / "task").iterdir():
            if not thread.name.isdigit():
                continue
            yield thread / "cwd"
            try:
                yield from (thread / "fd").iterdir()
            except FileNotFoundError:
                if thread.exists():
                    raise Refuse("descriptor inventory unavailable for a live thread") from None
    except FileNotFoundError:
        if proc.exists():
            raise Refuse("thread inventory unavailable for a live process") from None


def mount_inventory():
    """Read the mount inventory once and reject a restricted procfs view."""
    mounts = []
    full_proc = False
    for line in Path("/proc/self/mountinfo").read_bytes().split(b"\n"):
        if not line:
            continue
        # Linux delimits fields with ASCII spaces, not Unicode whitespace.
        before, sep, after = line.partition(b" - ")
        fields, filesystem = before.split(b" "), after.split(b" ")
        if not sep or len(fields) < 6 or len(filesystem) != 3 or not fields[4].startswith(b"/"):
            raise Refuse("cannot establish complete mount inventory")
        mounts.append(fields[4])
        if fields[4] == b"/proc":
            if fields[3] != b"/" or filesystem[0] != b"proc":
                raise Refuse("cannot establish an unfiltered procfs inventory")
            options = fields[5].split(b",") + filesystem[2].split(b",")
            if any((opt.startswith(b"hidepid=") and opt not in {b"hidepid=0", b"hidepid=off"})
                   or opt.startswith(b"subset=") for opt in options):
                raise Refuse("cannot establish an unfiltered procfs inventory")
            full_proc = True
    if not full_proc:
        raise Refuse("cannot establish an unfiltered procfs inventory")
    return mounts


class ActivePaths(list):
    """Path, file, working-directory and open-directory identity references."""
    def __init__(self, paths, file_ids, cwd_ids=(), directory_fd_ids=()):
        super().__init__(paths)
        self.file_ids = frozenset(file_ids)
        self.cwd_ids = frozenset(cwd_ids)
        self.directory_fd_ids = frozenset(directory_fd_ids)


def mapping_file_ids(proc):
    """Fall back to kernel device/inode fields when map_files cannot be stat'ed."""
    try:
        with (proc / "maps").open("rb") as maps:
            identities = set()
            for line in maps:
                try:
                    _, _, _, device, inode, *_ = line.split(maxsplit=5)
                    major, minor = device.split(b":")
                    inode = int(inode)
                    dev = os.makedev(int(major, 16), int(minor, 16))
                except (ValueError, OverflowError) as exc:
                    raise Refuse("cannot establish complete mapped file identity inventory") from exc
                if inode > 0:
                    identities.add((dev, inode))
            return identities
    except FileNotFoundError:
        if proc.exists():
            raise Refuse("mapping identity inventory unavailable for a live process") from None
        return set()


_DELETED_LINK_SUFFIX = " (deleted)"


def _linked_literal_reference(target, info):
    # A positive link count alone is insufficient: an unlinked procfs
    # spelling may refer to an inode that has another hard link.
    if info is None or not info.st_nlink or not target.startswith("/"):
        return False
    try:
        named = os.lstat(target)
    except OSError:
        return False
    return (named.st_dev, named.st_ino) == (info.st_dev, info.st_ino)


def active_paths(root=None):
    """Retain open/mapped files, process directories and mount trees."""
    try:
        mounts = mount_inventory()
    except OSError as exc:
        raise Refuse("cannot establish complete mount inventory") from exc
    result = {}
    file_ids = set()
    cwd_ids = set()
    directory_fd_ids = set()

    def process_entries(proc):
        yield proc / "cwd"
        yield proc / "exe"
        yield from thread_reference_links(proc)
        yield from mapping_links(proc)

    for proc in Path("/proc").iterdir():
        if not proc.name.isdigit():
            continue
        try:
            # A file-backed mmap outlives its descriptor. map_files links retain
            # exact pathnames, unlike the ambiguous textual /proc/PID/maps column.
            fallback_maps = False
            for item in process_entries(proc):
                try:
                    target = os.readlink(item)
                    result[target] = None
                    is_cwd = item.name == "cwd"
                    if is_cwd and target == "/":
                        continue
                    info = None
                    try:
                        info = item.stat()
                    except PermissionError:
                        if item.parent != proc / "map_files":
                            raise
                        fallback_maps = True
                    else:
                        identity = (info.st_dev, info.st_ino)
                        if is_cwd:
                            if not stat.S_ISDIR(info.st_mode):
                                raise Refuse("cannot establish working directory identity")
                            cwd_ids.add(identity)
                        elif stat.S_ISREG(info.st_mode):
                            file_ids.add(identity)
                        elif item.parent.name == "fd" and stat.S_ISDIR(info.st_mode):
                            directory_fd_ids.add(identity)
                    finally:
                        if target.endswith(_DELETED_LINK_SUFFIX) and not _linked_literal_reference(target, info):
                            result[target.removesuffix(_DELETED_LINK_SUFFIX)] = None
                except FileNotFoundError:
                    pass  # Thread exited, descriptor closed, or no kernel link.
            if fallback_maps:
                file_ids.update(mapping_file_ids(proc))
        except FileNotFoundError:
            pass
        except PermissionError as exc:
            raise Refuse("cannot establish complete active-process inventory") from exc
    for encoded in mounts:
        mount_path = os.fsdecode(encoded)
        # Decode exactly the kernel mountinfo escapes in one pass. In
        # particular a literal backslash followed by 012 is not a newline.
        escapes = {"040": " ", "011": "\t", "012": "\n", "134": "\\"}
        mount = re.sub(r"\\(040|011|012|134)", lambda m: escapes[m[1]], mount_path)
        # The backing mount and its ancestors hold storage, not an active consumer.
        if root is None or not Path(root).is_relative_to(mount):
            result[mount] = None
    return ActivePaths(result, file_ids, cwd_ids, directory_fd_ids)


class ReferenceIndex:
    """Keep exact spelling and index the existing ancestor-prefix rule."""

    def __init__(self, references):
        self.file_ids = frozenset(getattr(references, "file_ids", ()))
        self.directory_ids = frozenset(getattr(references, "cwd_ids", ())) | frozenset(
            getattr(references, "directory_fd_ids", ())
        )
        # Exclude the literal filesystem root, not unrelated procfs spellings.
        self.exact = frozenset(ref for ref in references if ref != "/")
        self.ancestors = frozenset(ref.rstrip("/") for ref in self.exact)

    def contains(self, path, source_stat=None):
        if (source_stat is not None
                and (source_stat.st_dev, source_stat.st_ino) in self.file_ids):
            return True
        path = str(path)
        if path in self.exact:
            return True
        candidate = Path(path)
        # String component boundaries preserve exact kernel spelling. Do not
        # resolve or otherwise reinterpret a process's retained pathname.
        while "/" in path:
            path = path.rsplit("/", 1)[0]
            if path in self.ancestors:
                return True
        if self.directory_ids:
            for parent in candidate.parents:
                if not parent.is_absolute() or parent == Path(parent.anchor):
                    continue
                try:
                    info = parent.lstat()
                except OSError as exc:
                    raise Refuse("cannot establish artifact ancestor identity") from exc
                if not stat.S_ISDIR(info.st_mode):
                    raise Refuse("cannot establish artifact ancestor directory")
                if (info.st_dev, info.st_ino) in self.directory_ids:
                    return True
        return False


def retained_by_reference(path, references, source_stat=None):
    index = references if isinstance(references, ReferenceIndex) else ReferenceIndex(references)
    return index.contains(path, source_stat)


def valid_expiry(value):
    return (type(value) in (int, float)
            and (type(value) is int or math.isfinite(value))
            and 0 <= value <= MAX_EXPIRY_TIMESTAMP)


def validated_entries(manifest):
    if not isinstance(manifest, dict):
        raise Refuse("invalid enrollment manifest")
    entries = manifest.get("artifacts")
    if type(manifest.get("version")) is not int or manifest["version"] != 1 or not isinstance(entries, list) or len(entries) > 1024:
        raise Refuse("invalid or oversized enrollment manifest")
    for e in entries:
        if (not isinstance(e, dict) or not isinstance(e.get("revision"), str) or
                not re.fullmatch(r"[0-9a-f]{40}", e["revision"])):
            raise Refuse("enrollment revision is required")
        if not valid_expiry(e.get("expires_at")):
            raise Refuse("finite enrollment expiry within the Unix timestamp bounds is required")
        expected_hash = e.get("sha256")
        if not isinstance(expected_hash, str) or not re.fullmatch(r"[0-9a-f]{64}", expected_hash):
            raise Refuse("valid SHA-256 enrollment digest required")
        canonical_relative(e.get("path"))
        canonical_relative(e.get("recovery_path"))
    paths = [e["path"] for e in entries]
    if len(set(paths)) != len(paths):
        raise Refuse("invalid or duplicate enrollment")
    # A recovery copy must never be another deletion candidate in this run.
    recovery_paths = {e.get("recovery_path") for e in entries}
    if set(paths) & recovery_paths:
        raise Refuse("recovery copies overlap deletion candidates")
    # A slash-terminated ancestor is a lexical prefix of every descendant.
    # Its descendants sort immediately after it, even if sibling names share
    # its stem. Check adjacency instead of repeatedly copying path prefixes.
    enrolled = sorted(path + "/" for path in set(paths) | recovery_paths)
    for i in range(1, len(enrolled)):
        if enrolled[i].startswith(enrolled[i - 1]):
            raise Refuse("an enrolled file path is an ancestor of another")
    return entries


def still_names_verified_file(root, relative, verified):
    """Read-only pathname observation, never a persistent custody guarantee."""
    try:
        _, observed = regular(root, relative)
    except (FileNotFoundError, NotADirectoryError, Refuse):
        return False
    return file_version(observed) == file_version(verified)


def run(root, manifest, current, rollback, references, *, apply=False,
        now=None, max_verify_bytes=1024**3, min_free_bytes=0,
        enrolled_identities=None):
    now = time.time() if now is None else now
    root = Path(root)
    if root.resolve() != root or not root.is_dir():
        raise Refuse("root must be a canonical directory")
    if not re.fullmatch(r"[0-9a-f]{40}", current) or not re.fullmatch(r"[0-9a-f]{40}", rollback):
        raise Refuse("current and verified rollback revisions are required")
    if current == rollback:
        raise Refuse("current and previous rollback must be distinct")
    entries = validated_entries(manifest)
    source_identities = set()
    for e in entries:
        try:
            _, s = regular(root, e["path"])
            if (s.st_dev, s.st_ino) in source_identities:
                raise Refuse("enrolled sources alias the same file")
            source_identities.add((s.st_dev, s.st_ino))
        except FileNotFoundError:
            pass
    result = {"mode": "apply" if apply else "dry-run", "files": [],
              "verified_bytes": 0, "removed_attributed_allocated_bytes": 0}
    removals = []
    reference_index = ReferenceIndex(references)
    for e in entries:
        item = {"path": e["path"], "state": "retained"}
        result["files"].append(item)
        if e.get("revision") in (current, rollback):
            item["reason"] = "current_or_rollback"
            continue
        if (e.get("kind") not in ("build", "rehearsal-copy") or
                e.get("terminal") is not True or e["expires_at"] > now):
            item["reason"] = "not_expired_terminal_enrollment"
            continue
        try:
            path, source_stat = regular(root, e["path"])
        except FileNotFoundError:
            item["reason"] = "already_absent"
            continue
        if enrolled_identities is not None and enrolled_identities[e["path"]] != artifact_identity(source_stat):
            item["reason"] = "artifact_instance_not_enrolled"
            continue
        if reference_index.contains(path, source_stat):
            item["reason"] = "active_reference"
            continue
        recovery, recovery_stat = regular(root, e["recovery_path"])
        if (recovery_stat.st_dev, recovery_stat.st_ino) in source_identities:
            raise Refuse("recovery copy aliases a deletion candidate")
        cost = source_stat.st_size + recovery_stat.st_size
        if cost > max_verify_bytes:
            item["reason"] = "pair_exceeds_verification_budget"
            continue
        if result["verified_bytes"] + cost > max_verify_bytes:
            item["reason"] = "verification_budget"
            continue
        result["verified_bytes"] += cost
        source_hash, verified_stat = digest(path, source_stat)
        try:
            # Syncing the exact recovery identity is not an independent
            # attestation of persistent mount backing. Extending apply to
            # unqualified recovery storage requires a separate owner proof.
            recovery_hash, verified_recovery_stat = digest(recovery, recovery_stat, durable_root=root if apply else None)
        except OSError as exc:
            if not apply:
                raise
            raise Refuse("cannot verify durable recovery copy") from exc
        if (file_version(verified_recovery_stat) != file_version(recovery_stat)
                or (verified_recovery_stat.st_dev, verified_recovery_stat.st_ino) in source_identities):
            raise Refuse("recovery copy changed since enrollment selection")
        if source_hash != e["sha256"] or recovery_hash != source_hash:
            raise Refuse("equivalent-copy hash verification failed")
        if (verified_stat.st_dev, verified_stat.st_ino, verified_stat.st_size, verified_stat.st_mtime_ns) != (
                source_stat.st_dev, source_stat.st_ino, source_stat.st_size, source_stat.st_mtime_ns):
            raise Refuse("artifact changed since enrollment selection")
        if (enrolled_identities is not None
                and artifact_identity(verified_stat) != enrolled_identities[e["path"]]):
            raise Refuse("enrolled artifact identity changed during verification")
        if not apply:
            # This is a point-in-time pathname observation, not removal authority.
            if not (still_names_verified_file(root, e["path"], verified_stat)
                    and still_names_verified_file(root, e["recovery_path"], verified_recovery_stat)):
                item["reason"] = "changed_during_verification"
                continue
        item["state"] = "eligible"
        removals.append((path, verified_stat, item))
    # Complete validation before deleting any selected file.
    if apply:
        for index, (path, verified_stat, item) in enumerate(removals):
            # All producers must hold the same lock, including recovery-copy writers.
            failure = None
            try:
                last = path.lstat()
                if (last.st_ino, last.st_dev, last.st_size, last.st_mtime_ns) != (
                        verified_stat.st_ino, verified_stat.st_dev, verified_stat.st_size, verified_stat.st_mtime_ns):
                    failure = "changed_before_removal"
                elif enrolled_identities is not None and artifact_identity(last) != artifact_identity(verified_stat):
                    failure = "changed_before_removal"
                else:
                    directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
                    try:
                        if not os.path.samestat(os.fstat(directory), path.parent.lstat()):
                            failure = "changed_before_removal"
                        else:
                            path.unlink()
                            try:
                                os.fsync(directory)
                            except OSError:
                                failure = "unlinked_removal_durability_unconfirmed"
                    finally:
                        os.close(directory)
            except OSError:
                if failure is None:
                    failure = "removal_failed"
            if failure is not None:
                item.update(state="failed", reason=failure)
                result["removal_failed"] = True
                for _, _, untouched in removals[index + 1:]:
                    untouched.update(state="retained", reason="not_attempted_after_failure")
                break
            item["state"] = "removed"
            if last.st_nlink == 1:
                # File allocation is not freed space: other inodes may share extents.
                result["removed_attributed_allocated_bytes"] += last.st_blocks * 512
    try:
        fs = os.statvfs(root)
    except OSError:
        if not apply:
            raise  # Preserve the read-only inspector's established refusal.
        # Measurement failure cannot undo files already removed or hide their
        # dispositions. No observed size or threshold verdict is available.
        result["headroom_unavailable"] = True
    else:
        result["free_bytes"] = fs.f_bavail * fs.f_frsize
        result["headroom_alert"] = result["free_bytes"] < min_free_bytes
    return result


def write_report(report):
    """Write one JSON report line completely, or raise; the only report writer.

    Deploy report CLIs in this slice report through here (pinned by
    test_deploy_entrypoint_contracts), so a lost or short write fails the
    command instead of exiting zero without its report.
    """
    line = (report if isinstance(report, str) else json.dumps(report, sort_keys=True)) + "\n"
    stream = sys.stdout
    if isinstance(stream, io.StringIO):
        stream.write(line)
        return
    # Write synchronously to the preflight-checked descriptor so an error
    # cannot be deferred to interpreter shutdown or retried by buffering.
    fd = stream.fileno()
    pending = memoryview(line.encode("utf-8"))
    while pending:
        count = os.write(fd, pending)
        if count <= 0:
            raise OSError("operation report write made no progress")
        pending = pending[count:]


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--root", type=Path, required=True)
    p.add_argument("--manifest", type=Path, required=True)
    p.add_argument("--lock-file", type=Path, required=True)
    p.add_argument("--current-revision", required=True)
    p.add_argument("--verified-rollback-revision", required=True)
    p.add_argument("--max-verify-bytes", type=int, default=1024**3)
    p.add_argument("--min-free-bytes", type=int, default=0)
    p.add_argument("--apply", action="store_true")
    p.add_argument("--publication-attestation",
                   help="exact attestation from independently observed successful producer stdout; required for apply")
    a = p.parse_args()
    if a.max_verify_bytes <= 0 or a.min_free_bytes < 0:
        p.error("invalid byte budget")
    require_entrypoint_stdio()
    # Use an existing operator-owned lock; never silently create a different lock.
    with open_lease(a.lock_file) as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        result = collect_locked(a, lock)
    try:
        write_report(result)
    except (OSError, ValueError):
        message = "Artifact retention could not deliver its JSON report."
        if a.apply:
            message += " Files may already have been removed. Inspect the original enrollment; do not rerun automatically."
        # One short, generic diagnostic; never copy a private error or retry stdout.
        try:
            if sys.stderr is not None:
                sys.stderr.write(message + "\n")
                sys.stderr.flush()
        except (OSError, ValueError):
            pass
        raise SystemExit(1) from None
    if result.get("removal_failed") or result.get("headroom_unavailable"):
        raise SystemExit(1)


def collect_locked(a, lock):
    """Caller holds the existing exclusive artifact lease throughout this call."""
    validate_lease(lock)
    raw, manifest_stat = bounded_regular_file(a.manifest, MAX_MANIFEST_BYTES)
    manifest = bounded_json(raw)
    entries = validated_entries(manifest)
    receipt_path, _ = regular(a.root, manifest.get("workflow_receipt"))
    receipt_data, receipt_stat = bounded_regular_file(receipt_path, MAX_TERMINAL_RECEIPT_BYTES, private_mask=0o022)
    receipt = bounded_json(receipt_data)
    lock_stat = os.fstat(lock.fileno())
    protected_metadata = {(s.st_dev, s.st_ino) for s in (receipt_stat, lock_stat, manifest_stat)}
    expected = hashlib.sha256(raw).hexdigest()
    if (not isinstance(receipt, dict) or receipt.get("state") != "terminal" or
            receipt.get("manifest_sha256") != expected or
            receipt.get("root") != str(a.root.resolve()) or
            receipt.get("lock_identity") != [lock_stat.st_dev, lock_stat.st_ino]):
        raise Refuse("managed-operation terminal receipt does not match")
    if "identity_version" not in receipt and "artifact_identities" not in receipt:
        if a.apply:
            raise Refuse("legacy receipt cannot authorize deletion without artifact identity")
        # An old terminal receipt remains inspectable, but no present file
        # may appear eligible without a bound artifact instance.
        identities = [None] * len(entries)
    else:
        identities = receipt.get("artifact_identities")
        if (type(receipt.get("identity_version")) is not int or receipt["identity_version"] != 1
                or not isinstance(identities, list) or len(identities) != len(entries)
                or any(value is not None and (not isinstance(value, list) or len(value) != 3
                    or any(type(field) is not int or not 0 <= field < 2**64 for field in value))
                    for value in identities)):
            raise Refuse("invalid terminal artifact identities")
    if a.apply:
        witness_path = receipt_witness_path(receipt_path)
        try:
            witness_data, witness_stat = bounded_regular_file(
                witness_path, MAX_TERMINAL_RECEIPT_BYTES, private_mask=0o022)
        except OSError as exc:
            raise Refuse("terminal receipt publication unconfirmed; inspect original operation") from exc
        if bounded_json(witness_data) != receipt_witness(receipt_data, receipt_stat):
            raise Refuse("terminal receipt publication witness does not match")
        supplied = getattr(a, "publication_attestation", None)
        if (not isinstance(supplied, str) or not re.fullmatch(r"[0-9a-f]{64}", supplied)
                or supplied != publication_attestation(receipt_path, receipt_data, receipt_stat,
                                                      witness_data, witness_stat, expected, lock_stat)):
            raise Refuse("producer success attestation missing or mismatched; inspect original operation")
        protected_metadata.add((witness_stat.st_dev, witness_stat.st_ino))
    for e in entries:
        try:
            _, s = regular(a.root, e["path"])
            if (s.st_dev, s.st_ino) in protected_metadata:
                raise Refuse("workflow metadata cannot be a cleanup artifact")
        except FileNotFoundError:
            pass
    if a.apply:
        # The witness follows successful receipt publication. Settle the
        # witness directory before any artifact unlink.
        directory = os.open(receipt_path.parent, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
        try:
            os.fsync(directory)
        finally:
            os.close(directory)
    return run(a.root, manifest, a.current_revision, a.verified_rollback_revision,
        active_paths(a.root), apply=a.apply, max_verify_bytes=a.max_verify_bytes,
        min_free_bytes=a.min_free_bytes,
        enrolled_identities={e["path"]: identity for e, identity in zip(entries, identities)})


if __name__ == "__main__":
    main()
