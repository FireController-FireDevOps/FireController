#!/usr/bin/env python3
"""Package native binaries and install release-matched client skills."""
import argparse
import gzip
import hashlib
import io
import json
import os
from pathlib import Path, PurePosixPath
import posixpath
import re
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
from urllib.parse import quote, unquote, urlsplit, urlunsplit


RELEASE_BINARIES = ("fc", "fcd", "fcmcp")
# What a service hands to the machines that use it: no fcd, plus the wake helper.
SERVER_BUNDLE_BINARIES = {"fc": "./cmd/fc", "fcmcp": "./cmd/fcmcp", "fc-wake": "./tools/wake"}
SERVER_BUNDLE_FILES = ("tools/wake/install.sh",)
SERVER_BUNDLE_PLATFORMS = ("linux-amd64", "linux-arm64", "darwin-arm64")
REPOSITORY = "https://github.com/FireController-FireDevOps/FireController"
OPERATIONAL_SKILLS = ("firecontroller-use", "firecontroller-reviews")
SKILL_ROOTS = {
    "claude-code": Path(".claude/skills"),
    "codex": Path(".agents/skills"),
    "codex-legacy": Path(".codex/skills"),
}



def git_repository_env():
    """Keep Git bound to the explicitly selected checkout, not a caller repository."""
    env = os.environ.copy()
    for key in (
        "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE",
        "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
        "GIT_IMPLICIT_WORK_TREE", "GIT_NAMESPACE", "GIT_PREFIX",
        "GIT_GRAFT_FILE", "GIT_SHALLOW_FILE", "GIT_REPLACE_REF_BASE",
    ):
        env.pop(key, None)
    # Exact revision reads must use the stored Git objects, not local replacements.
    env["GIT_NO_REPLACE_OBJECTS"] = "1"
    return env


def installed_skill_guidance(files, revision, *, published_source=None):
    """Generate portable skill-local docs from this archive's canonical docs."""
    link_revision = published_source or revision
    # The MCP build input lives beside the skill, but is not an installed resource.
    result = {name: body for name, body in files.items()
              if name != "skills/firecontroller-use/mcp_guidance.go"}
    skills = sorted({name.split("/")[1] for name in files
                     if re.fullmatch(r"skills/[^/]+/SKILL\.md", name)})

    def rewrite(body, source, destination, skill):
        def link(value):
            parsed = urlsplit(value)
            if parsed.scheme or parsed.netloc:
                prefix = REPOSITORY + "/blob/"
                if not value.startswith(prefix):
                    return value
                branch, separator, path = parsed.path.removeprefix(
                    "/FireController-FireDevOps/FireController/blob/").partition("/")
                if not separator or branch not in {"main", "develop", revision}:
                    return value
                target = unquote(path)
            elif parsed.path:
                target = posixpath.normpath(posixpath.join(
                    posixpath.dirname(source), unquote(parsed.path)))
            else:
                return value
            if target.startswith("skills/") and target not in files:
                raise ValueError("skill guidance links to a missing bundled skill: " + target)
            if target == "docs" or target.startswith("docs/"):
                if target not in files and not any(name.startswith(target.rstrip("/") + "/") for name in files):
                    raise ValueError("skill guidance links to missing release documentation: " + target)
                output = "skills/" + skill + "/references/" + target
            elif target.startswith("skills/") and (skill not in OPERATIONAL_SKILLS or any(
                    target.startswith("skills/" + name + "/") for name in OPERATIONAL_SKILLS)):
                output = target
            else:
                # Pin source references and plugin-only skills (onboarding, the
                # review health check), which operational installs omit.
                path = "/FireController-FireDevOps/FireController/blob/" + link_revision + "/" + quote(target, safe="/")
                return urlunsplit(("https", "github.com", path, parsed.query, parsed.fragment))
            relative = posixpath.relpath(output, posixpath.dirname(destination))
            return urlunsplit(("", "", quote(relative, safe="/"), parsed.query, parsed.fragment))

        def replace(match):
            raw = match.group(2)
            angled = raw.startswith("<") and raw.endswith(">")
            changed = link(raw[1:-1] if angled else raw)
            return match.group(1) + ("<" + changed + ">" if angled else changed)

        def code_spans(text):
            # Pair only whole backtick runs of the same length within a paragraph.
            # Backslashes escape an opener's first backtick, but not a closer.
            runs = list(re.finditer(r"`+|\r?\n[ \t]*\r?\n", text))
            next_by_length, closers = {}, {}
            for index in range(len(runs) - 1, -1, -1):
                run = runs[index]
                if run[0][0] != "`":
                    next_by_length.clear()
                    continue
                left = run.start()
                while left > 0 and text[left - 1] == "\\":
                    left -= 1
                length = len(run[0])
                opener_length = length - ((run.start() - left) % 2)
                if opener_length and opener_length in next_by_length:
                    closers[index] = next_by_length[opener_length]
                next_by_length[length] = index
            index = 0
            while index < len(runs):
                closer = closers.get(index)
                if closer is None:
                    index += 1
                else:
                    yield runs[index].start(), runs[closer].end()
                    index = closer + 1

        def rewrite_prose(lines):
            def rewrite_links(pattern, text):
                spans = iter(code_spans(text))
                span = next(spans, None)

                def replace_prose(match):
                    nonlocal span
                    position = match.start(2)
                    while span is not None and position >= span[1]:
                        span = next(spans, None)
                    if span is not None and position >= span[0]:
                        return match[0]
                    return replace(match)

                return re.sub(pattern, replace_prose, text)

            text = rewrite_links(r"(\]\(\s*)(<[^>\n]+>|[^\s)]+)", "".join(lines))
            # Footnote markers are labels, not link reference definitions.
            return rewrite_links(r"(?m)^(\s{0,3}\[(?!\^)[^]\n]+\]:\s*)(<[^>\n]+>|\S+)", text)

        result, prose, fence = [], [], None
        for line in body.decode("utf-8").splitlines(keepends=True):
            match = re.fullmatch(r" {0,3}(`{3,}|~{3,})(.*)", line.rstrip("\r\n"))
            if fence is not None:
                result.append(line)
                if (match and match[1][0] == fence[0] and len(match[1]) >= len(fence)
                        and not match[2].strip(" \t")):
                    fence = None
            elif match and (match[1][0] != "`" or "`" not in match[2]):
                result.append(rewrite_prose(prose))
                prose.clear()
                fence = match[1]
                result.append(line)
            else:
                prose.append(line)
        result.append(rewrite_prose(prose))
        return "".join(result).encode("utf-8")

    for skill in skills:
        for source, body in files.items():
            if source.startswith("skills/" + skill + "/") and source.endswith(".md"):
                result[source] = rewrite(body, source, source, skill)
            if source.startswith("docs/"):
                destination = "skills/" + skill + "/references/" + source
                if destination in files:
                    raise ValueError("generated skill documentation conflicts with a maintained file")
                result[destination] = rewrite(body, source, destination, skill) if source.endswith(".md") else body
    return result


def build_settings(metadata, keys, ambiguous_message):
    """Read selected exact Go build settings, rejecting ambiguous keys."""
    settings = {}
    for line in metadata.splitlines():
        if not line.startswith("\tbuild\t"):
            continue
        key, separator, value = line.removeprefix("\tbuild\t").partition("=")
        if key in keys:
            if key in settings or not separator:
                raise ValueError(ambiguous_message)
            settings[key] = value
    return settings


def build_target(metadata):
    """Read the target from Go build settings without executing the binary."""
    target = build_settings(metadata, ("GOOS", "GOARCH"), "binary has ambiguous Go build target")
    return target.get("GOOS"), target.get("GOARCH")


def qualified_native_binaries(binary_dir, suffix, revision, expected_target, names=RELEASE_BINARIES):
    """Qualify a private copy of exactly the bytes retained for the archive."""
    binaries = {}
    with tempfile.TemporaryDirectory(prefix=".fc-client-build-") as temporary:
        for name in names:
            filename = name + suffix
            body = (Path(binary_dir) / filename).read_bytes()
            snapshot = Path(temporary) / filename
            snapshot.write_bytes(body)
            metadata = subprocess.check_output([os.environ.get("FC_BUNDLE_GO", "go"), "version", "-m", str(snapshot)], text=True)
            vcs_error = "binary does not identify a clean build of the selected revision: " + name
            vcs = build_settings(metadata, ("vcs.revision", "vcs.modified"), vcs_error)
            if vcs.get("vcs.revision") != revision or vcs.get("vcs.modified") != "false":
                raise ValueError(vcs_error)
            if build_target(metadata) != expected_target:
                raise ValueError("binary does not identify the selected Go build target: " + name)
            binaries[filename] = body
            snapshot.unlink()
    return binaries


def package(binary_dir, platform, destination, revision, names=RELEASE_BINARIES, extra=()):
    root = Path(__file__).resolve().parents[2]
    if not re.fullmatch(r"[0-9a-f]{40}", revision):
        raise ValueError("revision must be a full Git commit")
    if not re.fullmatch(r"(linux|darwin|windows)-(amd64|arm64)", platform):
        raise ValueError("unsupported platform")
    actual = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=root, text=True, env=git_repository_env()).strip()
    if actual != revision:
        raise ValueError("package revision does not match this checkout")
    expected_target = tuple(platform.split("-"))
    suffix = ".exe" if expected_target[0] == "windows" else ""
    binaries = qualified_native_binaries(binary_dir, suffix, revision, expected_target, names)
    public = subprocess.check_output(["git", "-c", "core.autocrlf=false", "-c", "core.eol=lf", "archive", revision, "LICENSE", "NOTICE", "docs", "skills", *extra], cwd=root, env=git_repository_env())
    destination = Path(destination)
    destination.mkdir(parents=True, exist_ok=True)
    archive = destination / ("firecontroller-" + platform + ".tar.gz")
    metadata = {
        "source_revision": revision,
        "platform": platform,
        "binary_sha256": {name: hashlib.sha256(body).hexdigest() for name, body in binaries.items()},
    }
    # Stage both files in the destination filesystem. The archive is the
    # completion marker; its checksum is already available when it appears.
    checksum_path = archive.with_name(archive.name + ".sha256")
    with tempfile.TemporaryDirectory(prefix=".fc-client-", dir=destination) as temporary:
        staged = Path(temporary) / archive.name
        with tarfile.open(staged, "x:gz") as out:
            for name, body in binaries.items():
                info = tarfile.TarInfo("bin/" + name)
                info.mode, info.size = 0o755, len(body)
                out.addfile(info, io.BytesIO(body))
            body = (json.dumps(metadata, indent=2) + "\n").encode()
            info = tarfile.TarInfo("source.json")
            info.mode, info.size = 0o644, len(body)
            out.addfile(info, io.BytesIO(body))
            with tarfile.open(fileobj=io.BytesIO(public)) as source:
                files = {}
                for info in source:
                    if not (info.isdir() or info.isfile()):
                        raise ValueError("public guidance contains a non-regular member")
                    if info.isfile():
                        files[info.name] = source.extractfile(info).read()
                generated = installed_skill_guidance(files, revision)
                for name, body in generated.items():
                    info = source.getmember(name) if name in files else tarfile.TarInfo(name)
                    if name not in files:
                        info.mode = 0o644
                    info.size = len(body)
                    out.addfile(info, io.BytesIO(body))
        checksum = hashlib.sha256(staged.read_bytes()).hexdigest()
        staged_checksum = Path(temporary) / checksum_path.name
        staged_checksum.write_text(checksum + "  " + archive.name + "\n", encoding="ascii")
        publish_release_pair(staged, archive, staged_checksum, checksum_path)
    print(archive)
    return checksum


def build_server_bundles(revision, output, platforms):
    """Build what the service image carries: one bundle for each platform and a manifest."""
    root = Path(__file__).resolve().parents[2]
    output = Path(output)
    if output.exists():
        raise FileExistsError(output)
    with tempfile.TemporaryDirectory(prefix=".fc-server-archives-") as staging:
        stage = Path(staging)
        bundles = []
        for platform in platforms:
            system, _, machine = platform.partition("-")
            if system not in ("linux", "darwin"):
                raise ValueError("the clients on this platform cannot update themselves: " + platform)
            with tempfile.TemporaryDirectory(prefix=".fc-server-bundle-") as binaries:
                env = {**git_repository_env(), "CGO_ENABLED": "0", "GOOS": system, "GOARCH": machine}
                for name, source in SERVER_BUNDLE_BINARIES.items():
                    subprocess.run([os.environ.get("FC_BUNDLE_GO", "go"), "build", "-trimpath", "-ldflags", "-s -w", "-o", str(Path(binaries) / name), source],
                                   cwd=root, env=env, check=True)
                checksum = package(binaries, platform, stage, revision, tuple(SERVER_BUNDLE_BINARIES), SERVER_BUNDLE_FILES)
            archive = stage / f"firecontroller-{platform}.tar.gz"
            archive.with_name(archive.name + ".sha256").unlink()  # the manifest has it
            bundles.append({"platform": platform, "sha256": checksum, "bytes": archive.stat().st_size})
        # Last: a folder without it offers nothing.
        (stage / "manifest.json").write_text(json.dumps({"source_revision": revision, "bundles": bundles}, indent=2) + "\n")
        output.mkdir(parents=True)
        for bundle in bundles:
            archive = stage / ("firecontroller-" + bundle["platform"] + ".tar.gz")
            shutil.copyfile(archive, output / archive.name)
        shutil.copyfile(stage / "manifest.json", output / "manifest.json")


def _fsync_staged_file(path):
    # The completed private stage is writable by its publisher. Reopen only
    # to flush the closed writer's bytes, never to regenerate the content.
    with path.open("r+b") as stream:
        os.fsync(stream.fileno())


def _fsync_publication_directory(directory):
    # Standard Python has no portable directory fsync on Windows. Preserve
    # its no-clobber publication contract without claiming crash durability.
    if os.name != "posix":
        return
    fd = os.open(directory, os.O_RDONLY | getattr(os, "O_DIRECTORY", 0))
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def publish_release_pair(staged, archive, staged_checksum, checksum_path):
    if os.path.lexists(archive):
        raise FileExistsError(archive)
    _fsync_staged_file(staged)
    _fsync_staged_file(staged_checksum)
    staged_stat = staged.stat()
    checksum_stat = staged_checksum.stat()
    try:
        os.link(staged_checksum, checksum_path)
        _fsync_publication_directory(checksum_path.parent)
        os.link(staged, archive)
        _fsync_publication_directory(archive.parent)
    except BaseException:
        # An interrupted link may have committed. In that case the archive
        # is the completion marker and its checksum must stay available.
        try:
            committed = os.path.samestat(staged_stat, archive.lstat())
        except FileNotFoundError:
            committed = False
        except OSError:
            committed = True  # Uncertain custody: preserve the checksum.
        if not committed:
            # Do not remove another operation's file if the name changed.
            try:
                if os.path.samestat(checksum_stat, checksum_path.lstat()):
                    checksum_path.unlink()
            except OSError:
                pass
        raise


def release_skill_files(archive, checksum, revision):
    """Read only the two operational skills from the exact verified bundle."""
    if not re.fullmatch(r"[0-9a-f]{64}", checksum) or not re.fullmatch(r"[0-9a-f]{40}", revision):
        raise ValueError("provide the exact archive SHA-256 and full source revision")
    files = {}
    seen = set()
    source = None
    verified = Path(archive).read_bytes()
    if hashlib.sha256(verified).hexdigest() != checksum:
        raise ValueError("client archive SHA-256 mismatch")
    with tarfile.open(fileobj=io.BytesIO(verified), mode="r|gz") as bundle:
        for member in bundle:
            if member.name == "source.json":
                if source is not None or not member.isfile():
                    raise ValueError("invalid client bundle source manifest")
                source = json.load(bundle.extractfile(member))
                if not isinstance(source, dict) or source.get("source_revision") != revision:
                    raise ValueError("client bundle source revision mismatch")
                continue
            parts = PurePosixPath(member.name).parts
            if len(parts) < 2 or parts[0] != "skills" or parts[1] not in OPERATIONAL_SKILLS:
                continue
            if (len(parts) < 3 or not member.isfile() or member.name != "/".join(parts)
                    or any(part.endswith((".", " ")) or re.search(r'[\\:<>|?*"]', part) for part in parts)):
                raise ValueError("unexpected member in client skill: " + member.name)
            key = member.name.casefold()
            if key in seen:
                raise ValueError("duplicate member in client skill: " + member.name)
            seen.add(key)
            files[Path(*parts[1:])] = bundle.extractfile(member).read()
    if source is None:
        raise ValueError("client bundle source manifest is missing")
    for relative in files:
        if any(parent.as_posix().casefold() in seen
               for parent in (Path("skills") / relative).parents):
            raise ValueError("a skill file is also a directory: " + str(relative))
    for skill in OPERATIONAL_SKILLS:
        if Path(skill, "SKILL.md") not in files:
            raise ValueError("client bundle skill is missing: " + skill)
    return files


def path_kind(path):
    try:
        info = path.lstat()
    except FileNotFoundError:
        return "missing"
    if stat.S_ISLNK(info.st_mode):
        return "link"
    if getattr(info, "st_file_attributes", 0) & getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0):
        return "special"
    if stat.S_ISDIR(info.st_mode):
        return "directory"
    if stat.S_ISREG(info.st_mode):
        return "file"
    return "special"


def check_parents(root, relative):
    directory = root
    for component in relative.parent.parts:
        directory /= component
        if path_kind(directory) not in {"missing", "directory"}:
            raise ValueError("skill destination crosses a non-directory or link: " + str(directory))


def generation_matches(generation, revision):
    manifest = generation / "source.json"
    if path_kind(manifest) != "file":
        return False
    source = json.loads(manifest.read_text(encoding="utf-8"))
    return isinstance(source, dict) and source.get("source_revision") == revision


def skill_link_target(entry):
    target = os.path.abspath(entry.parent / entry.readlink())
    if os.name == "nt":
        # readlink can return the Windows extended-length substitution path.
        if target.startswith("\\\\?\\UNC\\"):
            target = "\\\\" + target[8:]
        elif target.startswith("\\\\?\\"):
            target = target[4:]
    return Path(target)


def existing_managed_link(entry, current, *, target=None):
    """Accept only the selected current link or its positively identified predecessor."""
    if target is None:
        target = skill_link_target(entry)
    if target == current / "skills" / entry.name:
        return True
    generation = target.parent.parent
    return (
        target == generation / "skills" / entry.name
        and generation.parent == current.parent
        and re.fullmatch(r"[0-9a-f]{40}", generation.name) is not None
        and path_kind(generation) == "directory"
        and path_kind(generation / "skills") == "directory"
        and path_kind(target) == "directory"
        and generation_matches(generation, generation.name)
    )


def require_owned_copy_path(path, info, file_type):
    if not file_type(info.st_mode):
        raise ValueError("destination has an unsupported type: " + str(path))
    if info.st_uid != os.geteuid() or info.st_mode & (stat.S_IWGRP | stat.S_IWOTH):
        raise ValueError("destination is not exclusively writable by the selected owner: " + str(path))


def check_copy_directories(root, relative, *, create=False):
    """Check the selected root and installed ancestors before examining a candidate."""
    require_owned_copy_path(root, root.lstat(), stat.S_ISDIR)
    directory = root
    for component in relative.parts:
        directory /= component
        try:
            info = directory.lstat()
        except FileNotFoundError:
            if not create:
                return
            directory.mkdir(mode=0o700, exist_ok=True)
            info = directory.lstat()
        require_owned_copy_path(directory, info, stat.S_ISDIR)


def copy_destination_matches(path, body):
    """Return False for a missing destination, never for an unverified occupant."""
    try:
        expected = path.lstat()
    except FileNotFoundError:
        return False
    require_owned_copy_path(path, expected, stat.S_ISREG)
    with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), "rb") as stream:
        opened = os.fstat(stream.fileno())
        require_owned_copy_path(path, opened, stat.S_ISREG)
        if (opened.st_dev, opened.st_ino) != (expected.st_dev, expected.st_ino):
            raise ValueError("destination changed during verification: " + str(path))
        if stream.read(len(body) + 1) != body:
            raise ValueError("differing file has no verified predecessor: " + str(path))
    return True


def install_copied_skills(root, layout, files, *, apply):
    if not sys.platform.startswith("linux") or not hasattr(os, "O_NOFOLLOW"):
        raise ValueError("copy mode is not supported on this platform yet: destination ACLs "
                         "have not been verified. Use managed mode with --managed-current.")
    # Linux directory flock needs no lock file, follows the selected scope inode,
    # and is released by close even when preflight, publication or rollback fails.
    import fcntl

    expected = root.lstat()
    require_owned_copy_path(root, expected, stat.S_ISDIR)
    fd = os.open(root, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC)
    try:
        opened = os.fstat(fd)
        require_owned_copy_path(root, opened, stat.S_ISDIR)
        if not os.path.samestat(expected, opened):
            raise ValueError("selected scope changed while opening its lock: " + str(root))
        fcntl.flock(fd, fcntl.LOCK_EX)
        current = root.lstat()
        require_owned_copy_path(root, current, stat.S_ISDIR)
        if not os.path.samestat(opened, current):
            raise ValueError("selected scope changed while waiting for its lock: " + str(root))
        return install_copied_skills_locked(root, layout, files, apply=apply)
    finally:
        os.close(fd)


def install_copied_skills_locked(root, layout, files, *, apply):
    # There is no verified earlier copy release yet. Preflight every skill before
    # touching any destination, and never infer file provenance from a manifest name.
    actions = []
    blocked = {}
    for relative, body in sorted(files.items()):
        target = layout / relative
        path = root / target
        try:
            check_copy_directories(root, target.parent)
            if not copy_destination_matches(path, body):
                actions.append((path, body))
        except (OSError, ValueError) as error:
            blocked.setdefault(relative.parts[0], []).append(f"{path}: {error}")
    if blocked:
        details = "; ".join(f"{skill} not upgraded: " + "; ".join(reasons)
                            for skill, reasons in sorted(blocked.items()))
        raise ValueError(details)

    for path, _ in actions:
        if path.name == "SKILL.md":
            print(f"copy {path}")
    if not apply:
        return len(actions)

    published = []
    try:
        # Recheck reused members as well as missing paths before publishing any file.
        missing = {path for path, _ in actions}
        for relative, body in sorted(files.items()):
            target = layout / relative
            path = root / target
            check_copy_directories(root, target.parent)
            matches = copy_destination_matches(path, body)
            if matches != (path not in missing):
                raise ValueError("destination changed after planning: " + str(path))
        for path, body in actions:
            check_copy_directories(root, path.relative_to(root).parent, create=True)
            with tempfile.TemporaryDirectory(prefix=".firecontroller-skill-", dir=path.parent) as work:
                replacement = Path(work) / path.name
                replacement.write_bytes(body)
                replacement.chmod(0o600)
                info = replacement.lstat()
                # Link only to an absent name; never replace even if the scope changed.
                # Record the candidate before linking: an interrupted link may have committed.
                published.append((path, info.st_dev, info.st_ino))
                os.link(replacement, path)
    except BaseException:
        # Leave pre-existing and unrelated files alone if an apply does not finish.
        for path, device, inode in reversed(published):
            try:
                check_copy_directories(root, path.relative_to(root).parent)
                current = path.lstat()
                if (current.st_dev, current.st_ino) == (device, inode):
                    path.unlink()
            except (OSError, ValueError):
                # Preserve the original failure and leave any unverified path alone.
                pass
        raise
    return len(actions)


def install_skills(archive, checksum, revision, client, scope_root, *, managed_current=None, apply=False):
    files = release_skill_files(archive, checksum, revision)
    root = Path(scope_root).resolve(strict=True)
    if not root.is_dir():
        raise ValueError("the selected client scope root must be a directory")
    layout = SKILL_ROOTS[client]
    destination = root / layout

    if managed_current is None:
        changes = install_copied_skills(root, layout, files, apply=apply)
    else:
        current = Path(os.path.abspath(managed_current))
        generation = current.resolve(strict=True)
        if not generation_matches(generation, revision):
            raise ValueError("managed current path does not select the requested source revision")
        for relative, body in files.items():
            relative = Path("skills") / relative
            check_parents(generation, relative)
            installed = generation / relative
            if path_kind(installed) != "file" or installed.read_bytes() != body:
                raise ValueError("managed generation differs from the verified bundle: " + str(relative))

        actions = []
        for skill in OPERATIONAL_SKILLS:
            entry = destination / skill
            check_parents(root, layout / skill)
            kind = path_kind(entry)
            target = current / "skills" / skill
            if kind == "link":
                previous_target = skill_link_target(entry)
                if not existing_managed_link(entry, current, target=previous_target):
                    raise ValueError("managed skill destination is occupied: " + str(entry))
                if previous_target != target:
                    actions.append((entry, target, previous_target))
            elif kind == "missing":
                actions.append((entry, target, None))
            else:
                raise ValueError("managed skill destination is occupied: " + str(entry))

        for path, target, previous_target in actions:
            print(f"link {path}")
            if not apply:
                continue
            check_parents(root, path.relative_to(root))
            path.parent.mkdir(parents=True, exist_ok=True)
            if current.resolve(strict=True) != generation:
                raise ValueError("managed current generation changed during installation")
            if previous_target is None:
                path.symlink_to(target, target_is_directory=True)
                continue
            with tempfile.TemporaryDirectory(prefix=".firecontroller-skill-", dir=path.parent) as work:
                replacement = Path(work) / path.name
                replacement.symlink_to(target, target_is_directory=True)
                if current.resolve(strict=True) != generation:
                    raise ValueError("managed current generation changed during installation")
                if (path_kind(path) != "link"
                        or skill_link_target(path) != previous_target
                        or not existing_managed_link(path, current, target=previous_target)):
                    raise ValueError("managed skill destination changed: " + str(path))
                os.replace(replacement, path)
        if current.resolve(strict=True) != generation:
            raise ValueError("managed current generation changed during installation")
        changes = len(actions)
    print(f"{'installed' if apply else 'planned'} {changes} changes for {revision} in {destination}")


PLUGIN = "firecontroller"
PLUGIN_SKILLS = OPERATIONAL_SKILLS + ("firecontroller-onboard", "firecontroller-review-health-check")


def plugin_files(revision, *, root=None, published_source=None, _comparison_content=False):
    """Build the Claude Code / Codex plugin marketplace tree for one exact revision.

    Returns {relative path: bytes}. The skills are the same release-matched,
    self-contained copies the client bundle installs, so their doc links work
    without the repository. Complete history keeps the commit count stable
    for a revision and increasing along its descendants.
    """
    root = Path(root or Path(__file__).resolve().parents[2])
    if _comparison_content and published_source is None:
        raise ValueError("comparison content requires a published source")
    label = published_source or revision
    if not all(re.fullmatch(r"[0-9a-f]{40}", sha) for sha in (revision, label)):
        raise ValueError("revision must be a full Git commit")
    shallow = subprocess.check_output(
        ["git", "rev-parse", "--is-shallow-repository"],
        cwd=root, text=True, env=git_repository_env(),
    ).strip()
    if shallow != "false":
        raise ValueError("plugin version requires a complete, non-shallow Git checkout")
    # A comparison build uses today's content with the previous release's labels.
    public = subprocess.check_output(["git", "-c", "core.autocrlf=false", "-c", "core.eol=lf", "archive", revision, "LICENSE", "NOTICE", "docs", "skills", ".markdownlint-cli2.jsonc"], cwd=root, env=git_repository_env())
    count = subprocess.check_output(["git", "rev-list", "--count", label], cwd=root, text=True, env=git_repository_env()).strip()
    files = {}
    with tarfile.open(fileobj=io.BytesIO(public)) as source:
        for info in source:
            if info.isfile():
                files[info.name] = source.extractfile(info).read()
    generated = installed_skill_guidance(files, revision, published_source=label)
    plugin = "plugins/" + PLUGIN + "/"
    result = {}
    for name, body in generated.items():
        parts = name.split("/")
        if len(parts) > 2 and parts[0] == "skills" and parts[1] in PLUGIN_SKILLS:
            result[plugin + name] = body
    for skill in PLUGIN_SKILLS:
        if plugin + "skills/" + skill + "/SKILL.md" not in result:
            raise ValueError("plugin skill is missing: " + skill)
    # The marketplace branch is checked in its own worktree by the push hook.
    result[".markdownlint-cli2.jsonc"] = files[".markdownlint-cli2.jsonc"]
    result[plugin + "LICENSE"] = files["LICENSE"]
    result[plugin + "NOTICE"] = files["NOTICE"]
    version = "0.1." + count
    description = "Skills for working with a FireController instance: jobs, messages, notes and PR reviews."
    author = {"name": "FireController", "url": REPOSITORY}
    manifest = {"name": PLUGIN, "version": version, "description": description, "author": author,
                "homepage": REPOSITORY, "repository": REPOSITORY, "license": "Apache-2.0",
                "keywords": ["firecontroller", "agents", "jobs", "code-review"]}
    codex = dict(manifest, skills="./skills/", interface={
        "displayName": "FireController", "shortDescription": "Jobs, messages and PR reviews",
        "longDescription": description, "developerName": "FireController", "category": "Developer Tools",
        "capabilities": ["Interactive", "Write"], "websiteURL": REPOSITORY})
    entry = {"name": PLUGIN, "description": description, "version": version}
    def dump(value):
        return (json.dumps(value, indent=2) + "\n").encode()
    result[plugin + ".claude-plugin/plugin.json"] = dump(manifest)
    result[plugin + ".codex-plugin/plugin.json"] = dump(codex)
    result[".claude-plugin/marketplace.json"] = dump({
        "name": PLUGIN, "owner": author, "plugins": [dict(entry, source="./plugins/" + PLUGIN)]})
    result[".agents/plugins/marketplace.json"] = dump({
        "name": PLUGIN, "interface": {"displayName": "FireController"}, "plugins": [{
            "name": PLUGIN, "source": {"source": "local", "path": "./plugins/" + PLUGIN},
            "policy": {"installation": "AVAILABLE", "authentication": "ON_INSTALL"},
            "category": "Developer Tools"}]})
    # Only the in-memory comparison reproduces the old labels. Any
    # comparison artifact written for inspection identifies its actual source.
    receipt_revision = label if _comparison_content else revision
    provenance = {"source_revision": receipt_revision, "version": version}
    comparison = ""
    if published_source is not None and not _comparison_content:
        provenance.update(comparison_only=True, comparison_label_revision=label)
        comparison = (
            "\nComparison only: release labels and reference links use " + label
            + ". The source revision above identifies the archived content. Do not publish this artifact.\n"
        )
    result["source.json"] = dump(provenance)
    result["README.md"] = ("# FireController plugin\n\nGenerated from FireController " + receipt_revision +
                           " by tools/release/package-clients.py build-plugin. Do not edit; see "
                           "[installing the plugin](" + REPOSITORY + "/blob/" + label + "/docs/plugin.md).\n"
                           + comparison).encode()
    return result


def plugin_tree_matches(revision, published_source, expected_tree, *, root=None):
    """Compare the exact generated files without writing an unmarked artifact."""
    if published_source is None or not re.fullmatch(r"[0-9a-f]{40}", expected_tree):
        raise ValueError("tree comparison requires a published source and full tree SHA")
    root = Path(root or Path(__file__).resolve().parents[2])
    files = plugin_files(revision, published_source=published_source, root=root,
                         _comparison_content=True)
    env = git_repository_env()
    tree = subprocess.check_output(["git", "ls-tree", "-rtz", expected_tree], cwd=root, env=env)
    expected = {}
    expected_dirs = set()
    for entry in tree.split(b"\0"):
        if not entry:
            continue
        metadata, name = entry.split(b"\t", 1)
        mode, kind, oid = metadata.split()
        if mode == b"040000" and kind == b"tree":
            expected_dirs.add(name)
            continue
        if mode != b"100644" or kind != b"blob":
            return False
        expected[name] = oid
    actual_dirs = {parent.as_posix().encode() for name in files for parent in PurePosixPath(name).parents
                   if parent.as_posix() != "."}
    if expected.keys() != {name.encode() for name in files} or expected_dirs != actual_dirs:
        return False
    for name, body in files.items():
        oid = subprocess.check_output(["git", "hash-object", "--stdin"], input=body, cwd=root, env=env).strip()
        if expected[name.encode()] != oid:
            return False
    return True


def require_plugin_directory(path, *, private=False):
    if path_kind(path) != "directory":
        raise ValueError("plugin output crosses a non-directory or link: " + str(path))
    if os.name == "posix":
        info = path.lstat()
        if private:
            if info.st_uid != os.geteuid() or info.st_mode & 0o077:
                raise ValueError("plugin output is not owner-private: " + str(path))
        elif info.st_uid not in (0, os.geteuid()) or (
                info.st_mode & (stat.S_IWGRP | stat.S_IWOTH) and not info.st_mode & stat.S_ISVTX):
            raise ValueError("plugin output crosses an untrusted directory: " + str(path))


def create_plugin_output(output):
    # Do not resolve links or change the meaning of a parent traversal.
    if ".." in output.parts:
        raise ValueError("plugin output must not traverse parent directories")
    output = output.absolute()
    for directory in reversed(output.parents):
        if path_kind(directory) == "missing":
            directory.mkdir(mode=0o700)
            require_plugin_directory(directory, private=True)
        else:
            require_plugin_directory(directory)
    output.mkdir(mode=0o700)
    return output


def write_plugin_file(path, body):
    with os.fdopen(os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL |
                           getattr(os, "O_BINARY", 0), 0o600), "wb") as stream:
        stream.write(body)


def build_plugin(revision, output, *, published_source=None, root=None):
    """Create a private plugin tree at a new path without replacing existing files."""
    files = plugin_files(revision, published_source=published_source, root=root)
    output = create_plugin_output(Path(output))
    created = output.lstat()
    try:
        require_plugin_directory(output, private=True)
        for name, body in files.items():
            path = output / name
            directory = output
            for component in Path(name).parent.parts:
                directory /= component
                if path_kind(directory) == "missing":
                    directory.mkdir(mode=0o700)
                require_plugin_directory(directory, private=True)
            write_plugin_file(path, body)
    except BaseException:
        # Only discard this invocation's incomplete output, not a replaced path.
        try:
            if os.path.samestat(created, output.lstat()):
                shutil.rmtree(output)
        except OSError:
            pass  # Preserve the original failure.
        raise
    print(f"plugin {json.loads(files['source.json'])['version']} for {revision} in {output}")


def account_plugin_archive(revision, base_manifest, output, *, published_source=None, compare_sha256=None):
    """Write an update archive that adds the skills to an existing account plugin.

    The account plugin (for example a Codex/ChatGPT App-backed plugin that
    already carries the MCP connector) keeps its name, app and interface from
    base_manifest, its current `.codex-plugin/plugin.json`. The archive adds a
    portable root manifest, the same metadata synchronized into the legacy
    manifest, and the release-matched skills. Plugin Creator's update tool
    overlays these files on the current release and retains omitted app files
    and assets. This is not a complete ZIP for dashboard submission.
    """
    if compare_sha256 is not None:
        if output is not None or published_source is None or not re.fullmatch(r"[0-9a-f]{64}", compare_sha256):
            raise ValueError("archive comparison requires a published source and SHA-256, with no output")
    elif output is None:
        raise ValueError("archive output is required")
    base = json.loads(Path(base_manifest).read_text(encoding="utf-8"))
    if not isinstance(base, dict) or not isinstance(base.get("name"), str):
        raise ValueError("base manifest must be a plugin.json object with a name")
    name = base["name"]
    # Match the name rule of the portable manifest schema emitted below.
    if len(name) > 64 or not re.fullmatch(r"(?!.*(?:--|\.\.))[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?", name):
        raise ValueError("existing account plugin name does not satisfy Agent Plugins 1.0.0")
    # Plugin Creator writes "./skills" without the slash: the same folder.
    if "skills" in base and base["skills"] not in ("./skills/", "./skills"):
        raise ValueError("account overlay cannot preserve a non-default skills path")
    if "mcpServers" in base:
        raise ValueError("account overlay cannot preserve legacy mcpServers in portable mcp.json")
    files = plugin_files(revision, published_source=published_source)
    count = json.loads(files["source.json"])["version"].rsplit(".", 1)[1]
    base_version = base.get("version") or "1.0.0"
    core = re.split(r"[-+]", base_version, maxsplit=1)[0] if isinstance(base_version, str) else ""
    match = re.fullmatch(r"(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)", core)
    if not match:
        raise ValueError("base manifest version must have a semantic version core")
    major, minor, base_patch = match.groups()
    if int(count) < int(base_patch):
        raise ValueError("source commit count would lower the account plugin version")
    version = "%s.%s.%s" % (major, minor, count)
    extensions = base.get("extensions", {})
    if not isinstance(extensions, dict) or not isinstance(extensions.get("com.openai", {}), dict):
        raise ValueError("base manifest extensions.com.openai must be an object")
    existing = extensions.get("com.openai", {})
    # One list for the fields supported in both layouts. Do not promote
    # arbitrary legacy extension data into the authoritative portable object.
    shared = (
        ("apps", "app metadata"),
        ("onboardingSkill", "onboarding skill"),
        ("hooks", "hooks"),
        ("requires_local_executor", "requires_local_executor"),
        ("id", "id"),
        ("publicationPolicy", "publicationPolicy"),
        ("interface", "interface metadata"),
    )
    openai = {}
    for key, label in shared:
        if key in base:
            openai[key] = base[key]
        if key in existing:
            if key in openai:
                top, nested = openai[key], existing[key]
                # Retain the existing per-field equality contract.
                if key == "publicationPolicy":
                    conflict = json.dumps(top, sort_keys=True) != json.dumps(nested, sort_keys=True)
                elif key in ("hooks", "requires_local_executor", "id"):
                    conflict = type(top) is not type(nested) or top != nested
                else:
                    conflict = top != nested
                if conflict:
                    raise ValueError("account plugin " + label + " conflicts between manifest layouts")
            openai[key] = existing[key]
    # These are supported only in the portable extension; other unknown
    # metadata remains in the unchanged compatibility manifest.
    for key in ("review", "publication"):
        if key in existing:
            openai[key] = existing[key]
    root = {"$schema": "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json"}
    for key in ("name", "description", "author", "homepage", "repository", "license", "keywords"):
        if key in base:
            root[key] = base[key]
    root["version"] = version
    if openai:
        root["extensions"] = {"com.openai": openai}
    legacy = dict(base, version=version, skills="./skills/")
    members = {"plugin.json": root, ".codex-plugin/plugin.json": legacy}
    prefix = "plugins/" + PLUGIN + "/skills/"
    legal_prefix = "licenses/" + PLUGIN + "/"
    legal_files = {legal_prefix + name: files["plugins/" + PLUGIN + "/" + name]
                   for name in ("LICENSE", "NOTICE")}
    output = Path(output) if output is not None else None
    with tempfile.TemporaryDirectory(dir=output.parent if output is not None else None, prefix=".fc-plugin-") as stage:
        pending = Path(stage) / "archive"
        with pending.open("xb") as stream, gzip.GzipFile(filename="", fileobj=stream, mode="wb", mtime=0) as compressed, \
                tarfile.open(fileobj=compressed, mode="w") as out:
            for name, body in sorted(members.items()):
                data = (json.dumps(body, indent=2, sort_keys=True) + "\n").encode()
                info = tarfile.TarInfo(name)
                info.mode, info.size = 0o644, len(data)
                out.addfile(info, io.BytesIO(data))
            payload = {"skills/" + name[len(prefix):]: body
                       for name, body in files.items() if name.startswith(prefix)}
            payload.update(legal_files)
            if published_source is not None and compare_sha256 is None:
                payload["source.json"] = files["source.json"]
            for name, body in sorted(payload.items()):
                info = tarfile.TarInfo(name)
                info.mode, info.size = 0o644, len(body)
                out.addfile(info, io.BytesIO(body))
        if compare_sha256 is not None:
            return hashlib.sha256(pending.read_bytes()).hexdigest() == compare_sha256
        _fsync_staged_file(pending)
        os.link(pending, output)
        _fsync_publication_directory(output.parent)
    print(json.dumps({"archive": str(output), "name": base["name"], "version": version, "source_revision": revision}))


def build_plugin_command(arguments):
    parser = argparse.ArgumentParser(
        prog="package-clients.py build-plugin",
        description="Write the Claude Code / Codex plugin marketplace for one revision in a new output directory.",
    )
    parser.add_argument("--source", required=True, help="full source revision")
    parser.add_argument("--published-source", help="reuse the previous release labels for a payload comparison")
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--output", type=Path)
    mode.add_argument("--compare-tree", help="compare release-labelled content to a Git tree without writing output")
    parsed = parser.parse_args(arguments)
    try:
        if parsed.compare_tree is not None:
            if not plugin_tree_matches(parsed.source, parsed.published_source, parsed.compare_tree):
                parser.exit(2, "plugin tree differs\n")
        else:
            build_plugin(parsed.source, parsed.output, published_source=parsed.published_source)
    except (OSError, ValueError, subprocess.CalledProcessError, tarfile.TarError) as error:
        parser.exit(1, f"build-plugin: {error}\n")


def server_bundles_command(arguments):
    parser = argparse.ArgumentParser(
        prog="package-clients.py build-server-bundles",
        description="Build the client bundles and manifest a service image offers, in a new output directory.",
    )
    parser.add_argument("--source", required=True, help="full source revision")
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--platforms", nargs="+", default=SERVER_BUNDLE_PLATFORMS, help="default: %(default)s")
    parsed = parser.parse_args(arguments)
    try:
        build_server_bundles(parsed.source, parsed.output, parsed.platforms)
    except (OSError, ValueError, subprocess.CalledProcessError, tarfile.TarError) as error:
        parser.exit(1, f"build-server-bundles: {error}\n")


def install_skill_command(arguments):
    parser = argparse.ArgumentParser(
        prog="package-clients.py install-skills",
        description="Install the operational skills from one verified client bundle.",
    )
    parser.add_argument("--archive", type=Path, required=True)
    parser.add_argument("--sha256", required=True)
    parser.add_argument("--source", required=True)
    parser.add_argument("--client", choices=SKILL_ROOTS, required=True)
    parser.add_argument("--scope-root", type=Path, required=True, help="explicit user home or repository root")
    parser.add_argument("--managed-current", type=Path, help="existing active generation pointer for managed links")
    parser.add_argument("--apply", action="store_true", help="apply changes after checking all destinations (default is dry run)")
    parsed = parser.parse_args(arguments)
    try:
        install_skills(parsed.archive, parsed.sha256, parsed.source, parsed.client, parsed.scope_root,
                       managed_current=parsed.managed_current, apply=parsed.apply)
    except (OSError, ValueError, tarfile.TarError) as error:
        parser.exit(1, f"install-skills: {error}\n")


if __name__ == "__main__":
    if sys.argv[1:2] == ["install-skills"]:
        install_skill_command(sys.argv[2:])
    elif sys.argv[1:2] == ["build-server-bundles"]:
        server_bundles_command(sys.argv[2:])
    elif sys.argv[1:2] == ["build-plugin"]:
        build_plugin_command(sys.argv[2:])
    elif sys.argv[1:2] == ["account-plugin-archive"]:
        parser = argparse.ArgumentParser(prog="package-clients.py account-plugin-archive",
                                         description="Write an update archive adding the skills to an existing account plugin.")
        parser.add_argument("--source", required=True)
        parser.add_argument("--published-source", help="reuse the previous release labels for a payload comparison")
        parser.add_argument("--base-manifest", type=Path, required=True, help="the account plugin's current .codex-plugin/plugin.json")
        mode = parser.add_mutually_exclusive_group(required=True)
        mode.add_argument("--output", type=Path)
        mode.add_argument("--compare-sha256", help="compare release-labelled archive hash without writing output")
        parsed = parser.parse_args(sys.argv[2:])
        try:
            if parsed.compare_sha256 is not None:
                if not account_plugin_archive(parsed.source, parsed.base_manifest, None,
                                              published_source=parsed.published_source, compare_sha256=parsed.compare_sha256):
                    parser.exit(2, "account plugin archive differs\n")
            else:
                account_plugin_archive(parsed.source, parsed.base_manifest, parsed.output, published_source=parsed.published_source)
        except (OSError, ValueError, subprocess.CalledProcessError, tarfile.TarError) as error:
            parser.exit(1, f"account-plugin-archive: {error}\n")
    elif len(sys.argv) == 5:
        package(*sys.argv[1:])
    else:
        raise SystemExit("usage: package-clients.py BIN_DIR PLATFORM OUTPUT_DIR REVISION or package-clients.py install-skills --help")
