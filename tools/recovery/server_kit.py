#!/usr/bin/env python3
"""Save the server's private set-up on this machine, for rebuilding after a lost server.

Backups hold FireController's records, not the files around it: the Kubernetes
objects, the operator folders with keys and logins, and the systemd units. This
reads them over SSH into one owner-private archive. It changes nothing on the
server. The archive contains secrets. See docs/rebuild-lost-server.md.
"""
import argparse
import datetime
import io
import json
import os
import re
import stat
import subprocess
import sys
import tarfile
from pathlib import Path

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


def folder_files(root):
    """Yield (path, reason): reason is None for a nonrecursive member to save."""
    try:
        root_info = root.lstat()
    except OSError:
        yield root, "unreadable folder"
        return
    if stat.S_ISLNK(root_info.st_mode):
        # os.walk follows a symlink supplied as its starting directory.
        yield root, None
        return
    unreadable = []
    for directory, names, files in os.walk(root, onerror=unreadable.append):
        # A visited real directory has metadata of its own, even if empty.
        # An unvisited or unreadable directory is reported below instead.
        yield Path(directory), None
        descend = []
        for name in sorted(names):
            path = Path(directory, name)
            if name in SKIP_DIRS:
                yield path, "folder skipped"
                continue
            try:
                info = path.lstat()
            except OSError:
                yield path, "unreadable folder"
                continue
            # os.walk lists directory symlinks in names but does not visit
            # them. Archive the link itself, never the contents of its target.
            if stat.S_ISLNK(info.st_mode):
                yield path, None
            else:
                descend.append(name)
        names[:] = descend
        for name in sorted(files):
            path = Path(directory, name)
            try:
                info = path.lstat()
            except OSError:
                yield path, "unreadable"
                continue
            if stat.S_ISLNK(info.st_mode):
                yield path, None
            elif not stat.S_ISREG(info.st_mode):
                continue
            elif info.st_size > MAX_FILE:
                yield path, "%d MB file skipped" % (info.st_size >> 20)
            else:
                yield path, None
    for error in unreadable:
        yield Path(error.filename or root), "unreadable folder"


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


def collect(settings, output, systemd=Path("/etc/systemd/system"), host_config=Path("/etc/firecontroller")):
    """Runs on the server: write the archive to output."""
    root = Path(settings["data_root"])
    kubectl, namespace = settings["kubectl"], ["-n", settings["namespace"]]
    skipped, saved, directories, total = [], [], [], 0
    with tarfile.open(fileobj=output, mode="w|gz") as archive:
        main = objects(kubectl + namespace + ["get", KINDS, "-o", "json"])
        main["items"] = [i for i in main["items"] if i.get("type") not in ("kubernetes.io/tls", "helm.sh/release.v1")]
        add_bytes(archive, "kubernetes/objects.json", json.dumps(main, indent=1).encode())
        for kind, scope in [(k, namespace) for k in OPTIONAL_KINDS] + [(k, []) for k in CLUSTER_KINDS]:
            try:
                add_bytes(archive, "kubernetes/" + kind + ".json",
                          json.dumps(objects(kubectl + scope + ["get", kind, "-o", "json"]), indent=1).encode())
            except RuntimeError:
                skipped.append(kind + ": not on this server or not readable")
        folders = sorted(p for p in root.glob("operator-*") if p.is_dir() and not p.is_symlink())
        if host_config.is_symlink() or not host_config.is_dir():
            skipped.append(str(host_config) + ": host settings unavailable or linked; put them back by hand")
        else:
            folders.append(host_config)
        mounted = sorted(set(host_paths(main)))
        protected = (root / "data", root / "managed-backups")
        resolved_root = root.resolve()
        resolved_protected = tuple(p.resolve() for p in protected)
        for path in map(Path, mounted):
            # Never walk the retained records or a broad mount that could
            # contain them. Check aliases as well as the declared path.
            try:
                resolved = path.resolve()
            except (OSError, RuntimeError):
                skipped.append(str(path) + ": mounted, unresolved; put it back by hand")
                continue
            if (any(p == path or p in path.parents for p in protected)
                    or any(p == resolved or p in resolved.parents for p in resolved_protected)):
                skipped.append(str(path) + ": mounted, records excluded; recover from backups")
                continue
            if (path == root or path in root.parents or resolved == resolved_root
                    or resolved in resolved_root.parents
                    or any(resolved in p.parents for p in resolved_protected)):
                skipped.append(str(path) + ": mounted, contains data root; put other contents back by hand")
                continue
            if any(f == path or f in path.parents for f in folders):
                continue
            if path.is_dir():
                folders.append(path)
            else:
                skipped.append(str(path) + ": mounted, not a folder; put it back by hand")
        files = [item for folder in folders for item in folder_files(folder)]
        files += [(p, None) for p in sorted(systemd.glob("firecontroller-*")) if p.is_file()]
        files += [item for d in sorted(systemd.glob("firecontroller-*.d")) for item in folder_files(d)]
        files.append((Path(settings["instance_file"]), None))
        # The instance file and a mounted folder can also be in host_config.
        seen = set()
        for path, reason in files:
            if path in seen:
                continue
            seen.add(path)
            if reason is None:
                try:
                    info = path.lstat()
                    name = "files" + str(path)
                    directory = stat.S_ISDIR(info.st_mode)
                    if directory:
                        member = archive.gettarinfo(str(path), arcname=name)
                        if member is None or not member.isdir():
                            skipped.append(str(path) + ": folder changed during collection")
                            continue
                        # Charge actual directory headers (including PAX) and
                        # their manifest paths, not filesystem directory sizes.
                        total += len(member.tobuf(archive.format, archive.encoding, archive.errors))
                        total += len(json.dumps(str(path)).encode()) + 2
                    elif not stat.S_ISLNK(info.st_mode):
                        total += info.st_size
                    if total > MAX_TOTAL:
                        raise SystemExit("the private folders hold more than %d MB; nothing was saved" % (MAX_TOTAL >> 20))
                    if directory:
                        archive.addfile(member)  # metadata only, never recurse
                        directories.append(str(path))
                    else:
                        archive.add(path, arcname=name, recursive=False)
                        saved.append(str(path))
                    continue
                except OSError as error:
                    reason = "unreadable: " + (error.strerror or "error")
            skipped.append("%s: %s" % (path, reason))
        # Last, so an archive cut short is recognised by its absence.
        add_bytes(archive, "kit.json", json.dumps({"version": 1, "settings": settings, "mounted": mounted,
                                                   "saved": saved, "directories": directories,
                                                   "skipped": skipped}, indent=1).encode())


def read_kit(path):
    with tarfile.open(path, "r:gz") as archive:
        return json.load(archive.extractfile("kit.json"))


def save(settings, output):
    """Runs on the workstation: fetch the archive and check it is whole."""
    remote = {k: settings[k] for k in ("data_root", "kubectl", "namespace", "instance_file")}
    # The settings travel ahead of the program on stdin; nothing needs quoting for the remote shell.
    program = Path(__file__).read_bytes() + b"\ncollect(json.loads(%r), sys.stdout.buffer)\n" % json.dumps(remote).encode()
    program = program.replace(b'if __name__ == "__main__":', b"if False:")
    partial = output.with_name(output.name + ".partial")
    descriptor = os.open(partial, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    try:
        with os.fdopen(descriptor, "wb") as target:
            subprocess.run(["ssh", "-o", "BatchMode=yes", "--", settings["host"], "python3 -I -"], input=program, stdout=target, check=True, timeout=600)
            target.flush()
            os.fsync(target.fileno())
        kit = read_kit(partial)
        os.link(partial, output)  # never replaces an older kit
    finally:
        partial.unlink()
    return kit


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
    if args.output_dir.stat().st_mode & 0o077:
        parser.error("the output folder must be private (chmod 700)")
    output = args.output_dir / datetime.datetime.now().strftime("server-kit-%Y%m%d-%H%M%S.tar.gz")
    try:
        kit = save(settings, output)
    except (OSError, KeyError, tarfile.TarError, EOFError, subprocess.SubprocessError) as error:
        print("No kit was saved: %s" % error, file=sys.stderr)
        return 1
    print("Saved %d files to %s. It holds secrets: keep it private, and keep a second copy off this machine." % (len(kit["saved"]), output))
    for line in kit["skipped"]:
        print("  not saved: " + line)
    return 0


if __name__ == "__main__":
    sys.exit(main())
