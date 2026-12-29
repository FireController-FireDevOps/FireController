#!/usr/bin/env python3
"""Save the server's private set-up on this machine, for rebuilding after a lost server.

Backups hold FireController's records, not the files around it: the Kubernetes
objects, the operator folders with keys and logins, and the systemd units. This
reads them over SSH into one owner-private archive. It changes nothing on the
server. The archive contains secrets. See docs/rebuild-lost-server.md.
"""
import argparse
import datetime
import errno
import gzip
import io
import json
import os
import re
import stat
import subprocess
import sys
import tarfile
import zlib
from itertools import chain
from pathlib import Path
from types import SimpleNamespace

MAX_FILE = 1 << 20  # configuration is small; a bigger file is a program or a record
MAX_TOTAL = 64 << 20
KINDS = "deployments,services,ingresses,configmaps,secrets,networkpolicies,persistentvolumeclaims"
OPTIONAL_KINDS = ("certificates.cert-manager.io", "ingressroutes.traefik.io", "middlewares.traefik.io")
CLUSTER_KINDS = ("clusterissuers.cert-manager.io",)
# Rebuilt by a deploy, a login or the next backup; never needed from the old server.
# "reviews" is the CodeRabbit CLI's own copy of past reviews; the controller's backups hold the results.
SKIP_DIRS = {"releases", "reviews", "state", "batch", "spool", "work", "cache", ".cache", "logs", "node_modules", "__pycache__"}


def add_bytes(archive, name, body):
    info = tarfile.TarInfo(name)
    info.size, info.mode = len(body), 0o600
    archive.addfile(info, io.BytesIO(body))


def regular_snapshot(info):
    return (info.st_dev, info.st_ino, info.st_mode, info.st_uid, info.st_gid,
            info.st_size, info.st_mtime_ns, info.st_ctime_ns)


def regular_member(archive, path, name, expected, opener=None):
    # The collector runs on Linux. Do not follow a last-component symlink or
    # block on a FIFO that replaced the directory entry before opening it.
    descriptor = opener() if opener else os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(descriptor, "rb") as source:
        before = os.fstat(source.fileno())
        if not stat.S_ISREG(before.st_mode) or regular_snapshot(before) != regular_snapshot(expected):
            raise OSError(errno.EIO, "file changed during collection")
        body = source.read(MAX_FILE + 1)
        if len(body) != before.st_size or regular_snapshot(os.fstat(source.fileno())) != regular_snapshot(before):
            raise OSError(errno.EIO, "file changed during collection")
        # Build the usual ownership, mode, time and hardlink metadata from the
        # same opened descriptor, only after the complete bounded read.
        # gettarinfo may reserve a hardlink entry, so a metadata failure here
        # must abort the whole kit rather than leave an unresolved reference.
        try:
            member = archive.gettarinfo(arcname=name, fileobj=source)
            if (member is None or not (member.isreg() or member.islnk())
                    or (member.isreg() and member.size != len(body))
                    or regular_snapshot(os.fstat(source.fileno())) != regular_snapshot(before)):
                raise OSError(errno.EIO, "metadata changed during collection")
        except OSError:
            raise SystemExit("a private file changed while preparing its archive metadata; nothing was saved")
        return member, io.BytesIO(body) if member.isreg() else None


def member_charge(archive, member):
    # Serialize exactly as addfile does, including extended PAX metadata and
    # long link targets, and account for the actual padded tar payload.
    header = len(member.tobuf(archive.format, archive.encoding, archive.errors))
    padded = ((member.size + tarfile.BLOCKSIZE - 1) // tarfile.BLOCKSIZE) * tarfile.BLOCKSIZE
    return header + padded


DIRECTORY_FLAGS = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW


def open_parent(path):
    if not path.is_absolute() or ".." in path.parts or path == Path("/"):
        raise OSError(errno.EINVAL, "noncanonical private path")
    return (os.open("/", DIRECTORY_FLAGS) if path.parent == Path("/")
            else open_without_links(path.parent, DIRECTORY_FLAGS))


def same_entry(parent, name, expected):
    try:
        return os.path.samestat(os.stat(name, dir_fd=parent, follow_symlinks=False), expected)
    except OSError:
        return False


def directory_files(path, parent, expected):
    """Keep the selected directory open while yielding its members."""
    try:
        descriptor = os.open(path.name, DIRECTORY_FLAGS, dir_fd=parent)
    except OSError:
        yield path, "unreadable folder", None, None, None
        return
    try:
        if not os.path.samestat(os.fstat(descriptor), expected):
            yield path, "folder changed during collection", None, None, None
            return
        try:
            with os.scandir(descriptor) as scan:
                names = sorted(entry.name for entry in scan)
        except OSError:
            yield path, "unreadable folder", None, None, None
            return
        yield path, None, expected, parent, descriptor
        descend = []
        for name in names:
            child = path / name
            try:
                info = os.stat(name, dir_fd=descriptor, follow_symlinks=False)
            except OSError:
                yield child, "unreadable", None, None, None
                continue
            # Preserve the existing skipped-directory rule for directory
            # links, without opening or traversing their targets.
            skipped_link = False
            if name in SKIP_DIRS and stat.S_ISLNK(info.st_mode):
                try:
                    skipped_link = stat.S_ISDIR(os.stat(name, dir_fd=descriptor).st_mode)
                except OSError:
                    pass
            if name in SKIP_DIRS and (stat.S_ISDIR(info.st_mode) or skipped_link):
                yield child, "folder skipped", None, None, None
            elif stat.S_ISDIR(info.st_mode):
                descend.append((child, info))
            elif stat.S_ISLNK(info.st_mode) or stat.S_ISREG(info.st_mode):
                yield child, None, info, descriptor, None
            else:
                yield child, "unsupported file type", None, None, None
        for child, info in descend:
            yield from directory_files(child, descriptor, info)
        # The descriptor protected reads even if its public name moved.
        # A complete kit must not silently claim that old name is current.
        if not same_entry(parent, path.name, expected):
            raise SystemExit("a private folder changed during collection; nothing was saved")
    finally:
        os.close(descriptor)


def folder_files(root, expected=None):
    """Yield members with the live parent descriptor and observed identity."""
    try:
        parent = open_parent(root)
    except OSError:
        yield root, "unreadable folder", None, None, None
        return
    try:
        try:
            info = os.stat(root.name, dir_fd=parent, follow_symlinks=False)
        except OSError:
            yield root, "unreadable folder", None, None, None
            return
        if expected is not None and not os.path.samestat(info, expected):
            yield root, "folder changed during collection", None, None, None
        elif stat.S_ISLNK(info.st_mode):
            yield root, None, info, parent, None
        elif stat.S_ISDIR(info.st_mode):
            yield from directory_files(root, parent, info)
        else:
            yield root, "not a folder", None, None, None
    finally:
        os.close(parent)


def single_file(path):
    try:
        parent = open_parent(path)
    except OSError:
        yield path, "unreadable", None, None, None
        return
    try:
        try:
            info = os.stat(path.name, dir_fd=parent, follow_symlinks=False)
        except OSError:
            yield path, "unreadable", None, None, None
            return
        yield path, None, info, parent, None
    finally:
        os.close(parent)


def selected_hardlinks(files, charge):
    """Only read multiply linked files when every link is a selected entry."""
    groups = {}
    for path, reason, info, parent, descriptor in files:
        if reason or not stat.S_ISREG(info.st_mode) or info.st_nlink == 1:
            yield path, reason, info, parent, descriptor
            continue
        # Overlapping selections and bind mounts cannot stand in for an
        # unselected link. Count distinct directory entries, not path strings.
        folder = os.fstat(parent)
        group = groups.setdefault((info.st_dev, info.st_ino), {})
        if path not in group:
            # Reserve the manifest space while the path is pending.
            size = len(json.dumps(str(path)).encode()) + 5
            charge(size)
            group[path] = (info, (folder.st_dev, folder.st_ino, path.name), size)

    for group in groups.values():
        count = len({entry for _, entry, _ in group.values()})
        for path, (expected, entry, size) in group.items():
            charge(-size)
            if count != expected.st_nlink:
                yield path, "hardlink outside selected settings", None, None, None
                continue
            # The original traversal closed its descriptors. Reopen the same
            # entry without following links and retain the original snapshot.
            for _, reason, info, parent, _ in single_file(path):
                if reason or regular_snapshot(info) != regular_snapshot(expected):
                    raise SystemExit("a private hardlink changed during collection; nothing was saved")
                folder = os.fstat(parent)
                if (folder.st_dev, folder.st_ino, path.name) != entry:
                    raise SystemExit("a private hardlink folder changed during collection; nothing was saved")
                yield path, None, expected, parent, None


def link_member(archive, path, name, expected, parent):
    # tarfile gets symlink metadata via the anchored parent, not the
    # independently mutable absolute path. Verify identity before and after
    # tarfile's lstat/readlink pair.
    if not same_entry(parent, path.name, expected):
        raise OSError(errno.EIO, "link changed during collection")
    # After gettarinfo starts, a replacement regular file could reserve
    # this name as a hardlink target. Never continue with that cache.
    try:
        member = archive.gettarinfo("/proc/self/fd/%d/%s" % (parent, path.name), arcname=name)
        if member is None or not member.issym() or not same_entry(parent, path.name, expected):
            raise OSError(errno.EIO, "link changed during collection")
    except OSError:
        raise SystemExit("a private link changed while preparing its archive metadata; nothing was saved") from None
    return member


def objects(command):
    result = subprocess.run(command, capture_output=True, timeout=60)
    if result.returncode:
        raise RuntimeError(result.stderr.decode(errors="replace").strip()[:300] or "kubectl failed")
    return json.loads(result.stdout)


def host_paths(value):
    """Every hostPath the pods mount."""
    if isinstance(value, dict):
        found = value.get("hostPath")
        if isinstance(found, dict) and isinstance(found.get("path"), str):
            yield found["path"]
        for item in value.values():
            yield from host_paths(item)
    elif isinstance(value, list):
        for item in value:
            yield from host_paths(item)


def open_without_links(path, flags):
    """Open an absolute canonical path without following any directory symlink."""
    if not path.is_absolute() or ".." in path.parts or path == Path("/"):
        raise OSError(errno.EINVAL, "noncanonical dependency path")
    directory_flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
    parent = os.open("/", directory_flags)
    try:
        for name in path.parts[1:-1]:
            child = os.open(name, directory_flags, dir_fd=parent)
            os.close(parent)
            parent = child
        return os.open(path.name, flags | os.O_NOFOLLOW, dir_fd=parent)
    finally:
        os.close(parent)


def strict_config(body):
    def unique(pairs):
        result = {}
        for key, value in pairs:
            if key in result:
                raise ValueError("duplicate key")
            result[key] = value
        return result
    value = json.loads(body, object_pairs_hook=unique)
    if not isinstance(value, dict) or type(value.get("version")) is not int or value["version"] != 1:
        raise ValueError("unsupported configuration")
    return value


def offsite_credentials(configs, seen, saved_paths, host_config, offsite_root, skip, check):
    """Only select references from the saved, documented host settings."""
    def read(path):
        if path not in configs:
            skip(path, "offsite configuration unavailable; credential dependency not collected")
            return None
        try:
            return strict_config(configs[path])
        except (ValueError, RecursionError):
            skip(path, "invalid offsite configuration; credential dependency not collected")
            return None

    def literal(value):
        if not isinstance(value, str) or not value or len(value) > 4096 or any(ord(c) < 32 for c in value):
            return None
        path = Path(value)
        if not path.is_absolute() or str(path) != value or ".." in path.parts:
            return None
        return path

    destinations = {host_config / "offsite.json"} & seen
    for batch in (host_config / "batch.json", host_config / "offsite-batch.json"):
        if batch not in seen:
            continue
        value = read(batch)
        if value is None:
            continue
        members = value.get("configs")
        if not isinstance(members, list) or not 1 <= len(members) <= 8:
            skip(batch, "invalid offsite batch dependencies")
            continue
        for member in members:
            path = literal(member)
            if path is None or path.parent != host_config or path.suffix != ".json":
                # A legacy destination may already be in the ordinary
                # operator-folder inventory. This is only a diagnostic;
                # its contents and credential references remain out of scope.
                if path in saved_paths:
                    check(path, "destination path already saved outside documented host settings; "
                                "credential dependency not checked; verify it by hand")
                else:
                    skip(path if path is not None else batch,
                         "destination configuration outside documented host settings; put it back by hand")
                continue
            destinations.add(path)
    for destination in sorted(destinations):
        value = read(destination)
        if value is None:
            continue
        path = literal(value.get("rclone_config"))
        if path == offsite_root / "rclone.conf" or (path is not None
                and path.parent == offsite_root / "rclone-configs"
                and re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,127}[.]conf", path.name)):
            yield path
        else:
            skip(destination, "rclone_config outside documented private configuration paths; put it back by hand")


def credential_members(archive, path, offsite_root):
    """Archive explicit private credentials and parent metadata, never a directory walk."""
    flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
    root_fd = open_without_links(offsite_root, flags)
    parent_fd = root_fd
    try:
        if path.parent != offsite_root:
            parent_fd = os.open("rclone-configs", flags, dir_fd=root_fd)
        folders = [(offsite_root, root_fd)]
        if parent_fd != root_fd:
            folders.append((path.parent, parent_fd))
        expected = os.stat(path.name, dir_fd=parent_fd, follow_symlinks=False)
        if (not stat.S_ISREG(expected.st_mode) or expected.st_mode & 0o077
                or expected.st_nlink != 1 or expected.st_size > MAX_FILE):
            raise OSError(errno.EINVAL, "credential is not a bounded private regular file")
        for folder, descriptor in folders:
            info = os.fstat(descriptor)
            if info.st_mode & 0o077 or info.st_uid != expected.st_uid:
                raise OSError(errno.EACCES, "credential directory is not private and owned")
            member = archive.gettarinfo(arcname="files" + str(folder),
                                        fileobj=SimpleNamespace(name=str(folder), fileno=lambda: descriptor))
            if member is None or not member.isdir():
                raise OSError(errno.EIO, "credential directory changed")
            yield folder, member, None
        member, body = regular_member(archive, path, "files" + str(path), expected,
                                      lambda: os.open(path.name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK,
                                                      dir_fd=parent_fd))
        if not member.isreg():
            raise OSError(errno.EINVAL, "credential alias not collected")
        yield path, member, body
    finally:
        if parent_fd != root_fd:
            os.close(parent_fd)
        os.close(root_fd)


class KitPaths:
    """Apply the same record exclusions before walking or opening any source."""

    def __init__(self, root, host_config, offsite_root):
        try:
            self.roots = {root, root.resolve()}
            self.offsite = {offsite_root, offsite_root.resolve()}
            # Deployment snapshots and migration rehearsals also contain the database.
            records = ("data", "managed-backups", "predeploy", "predeploy-work")
            self.records = {base / name for base in self.roots for name in records}
            self.records.update([p.resolve() for p in self.records])
            settings = {host_config, host_config.resolve()}
        except (OSError, RuntimeError):
            raise SystemExit("cannot resolve private kit folders; nothing was saved") from None
        if any(a == b or a in b.parents or b in a.parents
               for a in settings for b in self.roots | self.records):
            raise SystemExit("host settings and data folders overlap; nothing was saved")

    def exclusion(self, path, *, credential=False):
        try:
            candidates = {path, path.resolve()}
        except (OSError, RuntimeError):
            return "unresolved; put it back by hand"
        if any(p == record or record in p.parents for p in candidates for record in self.records):
            return "records excluded; recover from backups"
        if any(p == root or p in root.parents for p in candidates for root in self.roots | self.records):
            return "contains data root; put other contents back by hand"
        # A broad mount must not walk the credential store. The separate
        # dependency pass opens only explicitly referenced private files.
        if not credential and any(p == d or p in d.parents or d in p.parents
                                  for p in candidates for d in self.offsite):
            return "offsite folder excluded; only referenced credentials are collected"
        return None


def collect(settings, output, systemd=Path("/etc/systemd/system"), host_config=Path("/etc/firecontroller"),
            offsite_root=Path("/var/lib/firecontroller-offsite")):
    """Runs on the server: write the archive to output."""
    root = Path(settings["data_root"])
    paths = KitPaths(root, host_config, offsite_root)
    kubectl, namespace = settings["kubectl"], ["-n", settings["namespace"]]
    skipped, saved, directories, mounted, checks, total = [], [], [], [], [], 0
    manifest = {"version": 1, "settings": settings, "mounted": mounted,
                "saved": saved, "directories": directories, "skipped": skipped, "checks": checks}

    def charge(size):
        nonlocal total
        total += size
        if total > MAX_TOTAL:
            raise SystemExit("the private folders hold more than %d MB; nothing was saved" % (MAX_TOTAL >> 20))

    def record(entries, value):
        # JSON indent=1 adds at most five bytes per string for list whitespace
        # and separators. Charge before retaining any growing manifest entry.
        charge(len(json.dumps(value).encode()) + 5)
        entries.append(value)

    def matching(directory, prefix):
        # glob can silently turn an unreadable source into an empty match.
        try:
            return sorted(path for path in directory.iterdir() if path.name.startswith(prefix))
        except OSError:
            record(skipped, str(directory) + ": unreadable folder")
            return []

    with tarfile.open(fileobj=output, mode="w|gz") as archive:
        # The private-file budget covers the manifest as well as members. Its
        # empty lists form a fixed scaffold; reserve the kit header and maximum
        # possible final payload padding. Kubernetes object exports are separate.
        scaffold = json.dumps(manifest, indent=1).encode()
        kit_member = tarfile.TarInfo("kit.json")
        charge(member_charge(archive, kit_member) + len(scaffold) + tarfile.BLOCKSIZE - 1)
        main = objects(kubectl + namespace + ["get", KINDS, "-o", "json"])
        main["items"] = [i for i in main["items"] if i.get("type") not in ("kubernetes.io/tls", "helm.sh/release.v1")]
        add_bytes(archive, "kubernetes/objects.json", json.dumps(main, indent=1).encode())
        for kind, scope in [(k, namespace) for k in OPTIONAL_KINDS] + [(k, []) for k in CLUSTER_KINDS]:
            try:
                add_bytes(archive, "kubernetes/" + kind + ".json",
                          json.dumps(objects(kubectl + scope + ["get", kind, "-o", "json"]), indent=1).encode())
            except RuntimeError:
                record(skipped, kind + ": not on this server or not readable")
        folders = []
        for path in matching(root, "operator-"):
            try:
                info = path.lstat()
            except OSError:
                record(skipped, str(path) + ": unreadable folder")
                continue
            if stat.S_ISLNK(info.st_mode):
                record(skipped, str(path) + ": operator folder linked; target contents not saved")
            elif stat.S_ISDIR(info.st_mode):
                folders.append((path, info))
            else:
                record(skipped, str(path) + ": not an operator folder")
        try:
            host_info = host_config.lstat()
        except OSError:
            host_info = None
        if host_info is None or not stat.S_ISDIR(host_info.st_mode):
            record(skipped, str(host_config) + ": host settings unavailable or linked; put them back by hand")
        else:
            folders.append((host_config, host_info))
        mounted_seen = set()
        for path in host_paths(main):
            if path not in mounted_seen:
                record(mounted, path)
                mounted_seen.add(path)
        mounted.sort()
        for path in map(Path, mounted):
            if reason := paths.exclusion(path):
                record(skipped, str(path) + ": mounted, " + reason)
                continue
            if path.is_symlink() and path.is_dir():
                record(skipped, str(path) + ": mounted folder linked; target contents not saved")
            if any(f == path or f in path.parents for f, _ in folders):
                continue
            try:
                info = path.lstat()
                if path.is_dir():
                    folders.append((path, info))
                    continue
            except OSError:
                pass
            record(skipped, str(path) + ": mounted, not a folder; put it back by hand")

        def selected(path, *, folder=False, expected=None):
            if reason := paths.exclusion(path):
                yield path, reason, None, None, None
            elif folder:
                yield from folder_files(path, expected)
            else:
                yield from single_file(path)

        def unit_files():
            for path in matching(systemd, "firecontroller-"):
                if path.is_dir():
                    if path.name.endswith(".d"):
                        yield from selected(path, folder=True)
                    else:
                        record(skipped, str(path) + ": not a unit drop-in folder")
                else:
                    yield from selected(path)

        files = chain(
            (item for folder, expected in folders for item in selected(folder, folder=True, expected=expected)),
            unit_files(), selected(Path(settings["instance_file"])))
        # The instance file and a mounted folder can also be in host_config.
        seen, regular_paths, configs = set(), set(), {}
        # A later JSON setting can be a hardlink to a non-JSON member.
        # Retain only multiply linked payloads, bounded by the kit budget.
        linked_bodies = {}

        def save_member(path, member, body):
            # Every source uses the same budget, manifest and archive write.
            # A failed tar write must abort even if the source was optional.
            charge(member_charge(archive, member))
            record(directories if member.isdir() else saved, str(path))
            archive.addfile(member, body)

        for path, reason, info, parent, descriptor in selected_hardlinks(files, charge):
            if path in seen:
                continue
            seen.add(path)
            if reason is None:
                try:
                    name = "files" + str(path)
                    directory = stat.S_ISDIR(info.st_mode)
                    if directory and descriptor is None:
                        record(skipped, str(path) + ": not a regular file")
                        continue
                    body = None
                    if directory:
                        member = archive.gettarinfo(arcname=name,
                                                    fileobj=SimpleNamespace(name=str(path), fileno=lambda: descriptor))
                        if member is None or not member.isdir():
                            raise SystemExit("a private folder changed while preparing its archive metadata; nothing was saved")
                    elif stat.S_ISREG(info.st_mode):
                        if info.st_size > MAX_FILE:
                            record(skipped, str(path) + ": %d MB file skipped" % (info.st_size >> 20))
                            continue
                        source_config = path.parent == host_config and path.suffix == ".json"
                        opener = lambda: os.open(path.name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK,
                                                 dir_fd=parent)
                        member, body = regular_member(archive, path, name, info, opener)
                        if member.isreg():
                            regular_paths.add(path)
                            if info.st_nlink > 1:
                                linked_bodies[member.name] = body.getvalue()
                        elif member.linkname not in linked_bodies:
                            raise SystemExit("a private hardlink target changed during collection; nothing was saved")
                        if source_config:
                            configs[path] = body.getvalue() if member.isreg() else linked_bodies[member.linkname]
                    elif stat.S_ISLNK(info.st_mode):
                        member = link_member(archive, path, name, info, parent)
                    else:
                        record(skipped, str(path) + ": unsupported file type")
                        continue
                except OSError as error:
                    reason = "unreadable: " + (error.strerror or "error")
                else:
                    save_member(path, member, body)
                    continue
            record(skipped, "%s: %s" % (path, reason))

        def dependency_skip(path, reason):
            record(skipped, "%s: %s" % (path, reason))

        def dependency_check(path, reason):
            record(checks, "%s: %s" % (path, reason))

        saved_paths = set(map(Path, saved))
        for path in sorted(set(offsite_credentials(configs, seen, saved_paths, host_config, offsite_root,
                                                   dependency_skip, dependency_check))):
            if path in regular_paths:
                continue
            parents = {offsite_root, path.parent}
            if (path in seen or any(p in seen and str(p) not in directories for p in parents)
                    or paths.exclusion(path, credential=True)):
                dependency_skip(path, "credential dependency not saved as a private regular file")
                continue
            try:
                # Build all members before writing so metadata/open refusals
                # report the dependency without partially adding it.
                members = list(credential_members(archive, path, offsite_root))
            except OSError as error:
                dependency_skip(path, "credential dependency unreadable: " + (error.strerror or "error"))
                continue
            for member_path, member, body in members:
                if member_path in seen:
                    continue
                seen.add(member_path)
                save_member(member_path, member, body)
        # Last, so an archive cut short is recognised by its absence.
        add_bytes(archive, "kit.json", json.dumps(manifest, indent=1).encode())


def read_kit(archive_file):
    try:
        with gzip.open(archive_file, "rb") as source:
            with tarfile.open(fileobj=source, mode="r:") as archive:
                kit = json.load(archive.extractfile("kit.json"))
            # Tar stops at its end marker, before gzip necessarily checks
            # CRC and ISIZE. Consume the stream through EOF in bounded chunks.
            while source.read(1 << 20):
                pass
            return kit
    except zlib.error as error:
        raise OSError(errno.EIO, "invalid compressed kit") from error


def save(settings, output):
    """Runs on the workstation: fetch the archive and check it is whole."""
    remote = {k: settings[k] for k in ("data_root", "kubectl", "namespace", "instance_file")}
    # The settings travel ahead of the program on stdin; nothing needs quoting for the remote shell.
    program = Path(__file__).read_bytes() + b"\ncollect(json.loads(%r), sys.stdout.buffer)\n" % json.dumps(remote).encode()
    program = program.replace(b'if __name__ == "__main__":', b"if False:")
    output = output.absolute()
    directory = open_parent(output)
    try:
        info = os.fstat(directory)
        if info.st_uid != os.geteuid() or info.st_mode & 0o077:
            raise PermissionError("the output folder must be owned by you and private (chmod 700)")
        partial = output.name + ".partial"
        descriptor = os.open(partial, os.O_RDWR | os.O_CREAT | os.O_EXCL, 0o600, dir_fd=directory)
        with os.fdopen(descriptor, "w+b") as target:
            original = os.fstat(descriptor)
            try:
                subprocess.run(["ssh", "-o", "BatchMode=yes", "--", settings["host"], "python3 -I -"],
                               input=program, stdout=target, check=True, timeout=600)
                target.flush()
                os.fsync(descriptor)
                target.seek(0)
                kit = read_kit(target)
                if (not same_entry(directory, partial, original)
                        or not os.path.samestat(info, output.parent.lstat())):
                    raise OSError("the output folder or partial file changed")
                # On Linux link the open, verified inode directly. Elsewhere
                # both names stay relative to the same owner-private directory.
                if sys.platform.startswith("linux"):
                    os.link(f"/proc/self/fd/{descriptor}", output.name, dst_dir_fd=directory,
                            follow_symlinks=True)
                else:
                    os.link(partial, output.name, src_dir_fd=directory, dst_dir_fd=directory,
                            follow_symlinks=False)
                return kit
            finally:
                if same_entry(directory, partial, original):
                    os.unlink(partial, dir_fd=directory)
    finally:
        os.close(directory)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    config = Path.home() / ".config" / "firecontroller"
    parser.add_argument("--settings", type=Path, default=config / "deploy.json", help="the deploy settings file")
    parser.add_argument("--output-dir", type=Path, default=config / "recovery", help="owner-private folder for the kit")
    args = parser.parse_args(argv)
    settings = {"data_root": "/var/lib/firecontroller", "kubectl": ["k3s", "kubectl"], "namespace": "firecontroller",
                **json.loads(args.settings.read_text())}
    if not re.fullmatch(r"[A-Za-z0-9_.@:-]+", settings["host"]) or settings["host"].startswith("-"):
        parser.error("host must be a plain SSH target")
    args.output_dir.mkdir(mode=0o700, parents=True, exist_ok=True)
    output = args.output_dir / datetime.datetime.now().strftime("server-kit-%Y%m%d-%H%M%S.tar.gz")
    try:
        kit = save(settings, output)
    except (OSError, KeyError, tarfile.TarError, EOFError, subprocess.SubprocessError) as error:
        print("No kit was saved: %s" % error, file=sys.stderr)
        return 1
    print("Saved %d files to %s. It holds secrets: keep it private, and keep a second copy off this machine." % (len(kit["saved"]), output))
    for line in kit["skipped"]:
        print("  not saved: " + line)
    for line in kit.get("checks", []):
        print("  check: " + line)
    return 0


if __name__ == "__main__":
    sys.exit(main())
