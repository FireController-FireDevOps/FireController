import concurrent.futures
import contextlib
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile
import threading
import unittest
from unittest.mock import patch
from urllib.parse import unquote, urlsplit

spec = importlib.util.spec_from_file_location("package_clients", Path(__file__).with_name("package-clients.py"))
clients = importlib.util.module_from_spec(spec)
spec.loader.exec_module(clients)


def temporary_git_env():
    env = clients.git_repository_env()
    for key in tuple(env):
        if key in ("GIT_CONFIG", "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS", "GIT_TEMPLATE_DIR") or key.startswith(
                ("GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_")):
            env.pop(key)
    # The temporary fixture needs no installed configuration, hooks or templates.
    env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
    return env


def mkdir_private_fixture(path, *, parents=False):
    # pathlib only applies its mode argument to the final component.
    previous = os.umask(0o077)
    try:
        path.mkdir(parents=parents)
    finally:
        os.umask(previous)


class InstalledGuidanceTests(unittest.TestCase):
    def test_routes_relative_and_moving_links_without_changing_prose_or_history(self):
        revision = "a" * 40
        historical = clients.REPOSITORY + "/blob/" + "b" * 40 + "/docs/history.md"
        usage_skill = (Path(__file__).resolve().parents[2] / "skills/firecontroller-use/SKILL.md").read_bytes()
        opening = b"<!-- BEGIN MCP SERVER INSTRUCTIONS -->"
        closing = b"<!-- END MCP SERVER INSTRUCTIONS -->"
        files = {
            # The stack does not yet link the account reset guide. Exercise
            # rewriting that destination alongside this checkout's actual links.
            "skills/firecontroller-use/SKILL.md": usage_skill + b"\n[Resets](../../docs/computer-health.md#expected-resets)\n",
            "skills/firecontroller-use/mcp_guidance.go": b"build input",
            "skills/firecontroller-use/references/jobs.md": b"",
            "skills/firecontroller-use/references/coordination.md": b"",
            "skills/firecontroller-use/references/editorial.md": b"",
            "skills/firecontroller-reviews/SKILL.md": b"[schedule](../../docs/review-scheduling.md#control) [ops](references/operations.md)\n",
            "skills/firecontroller-reviews/references/operations.md": ("[current](" + clients.REPOSITORY + "/blob/main/docs/review-scheduling.md#control) [old](" + historical + ")\n").encode(),
            "docs/review-scheduling.md": b"# Control\n[details](more.md) [worker](../skills/firecontroller-use/SKILL.md) [source](../internal/example.go)\n",
            "docs/plugin.md": b"# Plugin\n",
            "docs/computer-health.md": b"## Expected resets\n",
            "docs/more.md": b"# Details\n[json](source-inventory.json)\n",
            "docs/source-inventory.json": b"{}\n",
        }
        original = dict(files)
        generated = clients.installed_skill_guidance(files, revision)
        self.assertEqual(files, original)
        self.assertNotIn("skills/firecontroller-use/mcp_guidance.go", generated)
        installed = generated["skills/firecontroller-use/SKILL.md"]
        self.assertEqual(installed.split(opening)[1].split(closing)[0], usage_skill.split(opening)[1].split(closing)[0])
        self.assertIn(b"../firecontroller-reviews/SKILL.md", installed)
        self.assertIn(b"references/docs/plugin.md", installed)
        self.assertEqual(generated["skills/firecontroller-use/references/docs/plugin.md"], b"# Plugin\n")
        self.assertIn(b"references/docs/computer-health.md#expected-resets", installed)
        self.assertEqual(generated["skills/firecontroller-use/references/docs/computer-health.md"], b"## Expected resets\n")
        self.assertIn(b"references/docs/review-scheduling.md#control", generated["skills/firecontroller-reviews/SKILL.md"])
        operations = generated["skills/firecontroller-reviews/references/operations.md"].decode()
        self.assertIn("docs/review-scheduling.md#control", operations)
        self.assertIn(historical, operations)
        document = generated["skills/firecontroller-reviews/references/docs/review-scheduling.md"].decode()
        self.assertIn("../../../firecontroller-use/SKILL.md", document)
        self.assertIn("/blob/" + revision + "/internal/example.go", document)
        self.assertEqual(generated["skills/firecontroller-reviews/references/docs/source-inventory.json"], b"{}\n")
        self.assertEqual({p for p in generated if p.endswith("/SKILL.md")}, {p for p in original if p.endswith("/SKILL.md")})

    def test_keeps_footnotes_and_fenced_code_literal_but_rewrites_real_prose_links(self):
        literal = (
            b"[^1]: See the design note.\n"
            b"  ````markdown\n"
            b"[example]: missing-reference.md\n"
            b"```\n"
            b"[example](../../docs/missing-inline.md)\n"
            b"~~~~\n"
            b"  `````\n"
            b"~~~text\n"
            b"[example]: missing-reference.md\n"
            b"~~~ not a closer\n"
            b"[example](../../docs/missing-inline.md)\n"
            b"~~~\n"
        )
        guide = b"[guide]: ../../docs/guide.md#heading\n"
        footnote = b"[^note]: See the [guide](../../docs/guide.md#heading).\n"
        files = {"skills/test/SKILL.md": literal + guide + footnote, "docs/guide.md": b"# Heading\n"}
        generated = clients.installed_skill_guidance(files, "a" * 40)
        self.assertEqual(generated["skills/test/SKILL.md"], literal
                         + b"[guide]: references/docs/guide.md#heading\n"
                         + b"[^note]: See the [guide](references/docs/guide.md#heading).\n")

    def test_keeps_inline_code_literal_without_hiding_actual_links(self):
        examples = [
            (b"Example `[demo](../../docs/example.md)` and [guide](../../docs/guide.md).\n",
             b"Example `[demo](../../docs/example.md)` and [guide](references/docs/guide.md).\n"),
            (b"Example ``[demo](../../docs/example.md) ` and ``` still code``.\n",
             b"Example ``[demo](../../docs/example.md) ` and ``` still code``.\n"),
            (b"Example ``\n[demo]: ../../docs/example.md\nend``.\n[guide]: ../../docs/guide.md\n",
             b"Example ``\n[demo]: ../../docs/example.md\nend``.\n[guide]: references/docs/guide.md\n"),
            (b"Escaped \\` [guide](../../docs/guide.md) ` remains unmatched.\n",
             b"Escaped \\` [guide](references/docs/guide.md) ` remains unmatched.\n"),
            (b"Unmatched `` [guide](../../docs/guide.md) `.\n",
             b"Unmatched `` [guide](references/docs/guide.md) `.\n"),
            (b"Example `[demo](../../docs/example.md) before a backslash\\` and [guide](../../docs/guide.md).\n",
             b"Example `[demo](../../docs/example.md) before a backslash\\` and [guide](references/docs/guide.md).\n"),
            (b"Unmatched ` [guide](../../docs/guide.md).\n\nSeparate paragraph `.\n",
             b"Unmatched ` [guide](references/docs/guide.md).\n\nSeparate paragraph `.\n"),
            (b"[Use `guide`](../../docs/guide.md)\n",
             b"[Use `guide`](references/docs/guide.md)\n"),
        ]
        for body, expected in examples:
            with self.subTest(body=body):
                files = {"skills/test/SKILL.md": body, "docs/guide.md": b"# Guide\n"}
                generated = clients.installed_skill_guidance(files, "a" * 40)
                self.assertEqual(generated["skills/test/SKILL.md"], expected)

    def test_missing_docs_and_generated_namespace_collision_refuse_packaging(self):
        for files in [
            {"skills/test/SKILL.md": b"[missing](../../docs/missing.md)"},
            {"skills/test/SKILL.md": b"", "docs/guide.md": b"# Guide", "skills/test/references/docs/guide.md": b"maintained duplicate"},
        ]:
            with self.subTest(files=list(files)), self.assertRaises(ValueError):
                clients.installed_skill_guidance(files, "a" * 40)

    def test_release_pair_flushes_private_stages_and_orders_durable_publication(self):
        from types import SimpleNamespace

        for fail, platform, expected in (
            (None, "posix", {"archive", "checksum"}),
            ("stage fsync", "posix", set()),
            ("checksum directory fsync", "posix", set()),
            ("archive link committed", "posix", {"archive", "checksum"}),
            ("archive directory fsync", "posix", {"archive", "checksum"}),
            (None, "nt", {"archive", "checksum"}),
        ):
            with self.subTest(fail=fail, platform=platform):
                events = []
                records = {"stage": SimpleNamespace(st_dev=1, st_ino=1),
                           "stage-checksum": SimpleNamespace(st_dev=1, st_ino=2)}

                class MemoryPath:
                    parent = "destination"

                    def __init__(self, name):
                        self.name = name

                    def stat(self):
                        try:
                            return records[self.name]
                        except KeyError:
                            raise FileNotFoundError(self.name) from None

                    lstat = stat

                    def open(self, mode):
                        if mode != "r+b":
                            raise AssertionError("read/write handle required for portable file fsync")
                        return contextlib.nullcontext(SimpleNamespace(fileno=lambda: self.name))

                    def unlink(self):
                        events.append(("unlink", self.name))
                        del records[self.name]

                def sync(fd):
                    if fd == "directory":
                        phase = "archive" if "archive" in records else "checksum"
                        events.append(("directory fsync", phase))
                        if fail == phase + " directory fsync":
                            raise OSError(fail)
                    else:
                        events.append(("stage fsync", fd))
                        if fail == "stage fsync":
                            raise OSError(fail)

                def link(source, target):
                    events.append(("link", target.name))
                    if target.name in records:
                        raise FileExistsError(target.name)
                    records[target.name] = records[source.name]
                    if fail == "archive link committed" and target.name == "archive":
                        raise OSError(fail)

                fake_os = SimpleNamespace(
                    name=platform, fsync=sync, link=link,
                    open=lambda path, flags: "directory", close=lambda fd: None,
                    O_RDONLY=0, O_DIRECTORY=1,
                    path=SimpleNamespace(lexists=lambda path: path.name in records,
                                         samestat=os.path.samestat),
                )
                args = tuple(MemoryPath(name) for name in
                             ("stage", "archive", "stage-checksum", "checksum"))
                with patch.object(clients, "os", fake_os):
                    if fail is None:
                        clients.publish_release_pair(*args)
                    else:
                        with self.assertRaisesRegex(OSError, fail):
                            clients.publish_release_pair(*args)
                self.assertEqual(set(records) - {"stage", "stage-checksum"}, expected)
                if fail is None:
                    order = [("stage fsync", "stage"), ("stage fsync", "stage-checksum"),
                             ("link", "checksum")]
                    if platform == "posix":
                        order.append(("directory fsync", "checksum"))
                    order.append(("link", "archive"))
                    if platform == "posix":
                        order.append(("directory fsync", "archive"))
                    self.assertEqual(events, order)
                elif fail == "stage fsync":
                    self.assertEqual(events, [("stage fsync", "stage")])
                elif fail == "checksum directory fsync":
                    self.assertEqual(events[-1], ("unlink", "checksum"))
                    self.assertNotIn(("link", "archive"), events)
                if "archive" in records:
                    self.assertIs(records["archive"], records["stage"])
                    self.assertIs(records["checksum"], records["stage-checksum"])

    def test_archive_link_commit_keeps_the_matching_checksum_on_interruption(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            staged = root / "staged.tar.gz"
            archive = root / "release.tar.gz"
            staged_checksum = root / "staged.sha256"
            checksum_path = root / "release.sha256"
            body = b"synthetic release bytes"
            digest = hashlib.sha256(body).hexdigest()
            checksum = f"{digest}  {archive.name}\n"
            staged.write_bytes(body)
            staged_checksum.write_text(checksum, encoding="ascii")
            link = clients.os.link

            def link_then_interrupt(source, target):
                link(source, target)
                if target == archive:
                    raise RuntimeError("synthetic interruption after completed link")

            with patch.object(clients.os, "link", side_effect=link_then_interrupt):
                with self.assertRaisesRegex(RuntimeError, "synthetic interruption"):
                    clients.publish_release_pair(staged, archive, staged_checksum, checksum_path)
            self.assertEqual(archive.read_bytes(), body)
            self.assertEqual(checksum_path.read_text(encoding="ascii"), checksum)

    def test_checksum_link_interruption_can_be_retried(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            staged = root / "staged.tar.gz"
            archive = root / "release.tar.gz"
            staged_checksum = root / "staged.sha256"
            checksum_path = root / "release.sha256"
            staged.write_bytes(b"synthetic release bytes")
            staged_checksum.write_text("matching checksum", encoding="ascii")
            link = clients.os.link

            def link_then_interrupt(source, target):
                link(source, target)
                if target == checksum_path:
                    raise KeyboardInterrupt

            with patch.object(clients.os, "link", side_effect=link_then_interrupt):
                with self.assertRaises(KeyboardInterrupt):
                    clients.publish_release_pair(staged, archive, staged_checksum, checksum_path)
            self.assertFalse(archive.exists())
            self.assertFalse(checksum_path.exists())

            checksum_path.write_text("another publisher", encoding="ascii")
            with self.assertRaises(FileExistsError):
                clients.publish_release_pair(staged, archive, staged_checksum, checksum_path)
            self.assertEqual(checksum_path.read_text(encoding="ascii"), "another publisher")
            checksum_path.unlink()
            clients.publish_release_pair(staged, archive, staged_checksum, checksum_path)
            self.assertEqual(archive.read_bytes(), staged.read_bytes())
            self.assertEqual(checksum_path.read_bytes(), staged_checksum.read_bytes())

    def test_real_release_archive_temp_install_link_closure_and_custom_metadata(self):
        root = Path(__file__).resolve().parents[2]
        revision = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=root, text=True, env=clients.git_repository_env()).strip()
        check_output = subprocess.check_output

        qualified = {}

        def build_metadata(command, **kwargs):
            if command[:3] == ["go", "version", "-m"]:
                snapshot = Path(command[3])
                self.assertNotEqual(snapshot.parent, binaries)
                qualified[snapshot.name] = snapshot.read_bytes()
                return "\tbuild\tGOOS=linux\n\tbuild\tGOARCH=amd64\n\tbuild\tvcs.revision=" + revision + "\n\tbuild\tvcs.modified=false\n"
            return check_output(command, **kwargs)

        with tempfile.TemporaryDirectory(prefix="fc guidance with spaces ") as temporary:
            temporary = Path(temporary)
            binaries = temporary / "bin"
            binaries.mkdir()
            for name in ("fc", "fcd", "fcmcp"):
                (binaries / name).write_bytes(f"synthetic tested binary: {name}".encode())
            # Only binary build metadata is synthetic. Git archive, packaging,
            # extraction and the installer merge are real.
            with patch.object(clients.subprocess, "check_output", side_effect=build_metadata), contextlib.redirect_stdout(io.StringIO()):
                clients.package(binaries, "linux-amd64", temporary / "out", revision)
            package = temporary / "release"
            bundle = temporary / "out/firecontroller-linux-amd64.tar.gz"
            original = bundle.read_bytes()
            checksum_path = bundle.with_name(bundle.name + ".sha256")
            old_checksum = checksum_path.read_bytes()
            package_args = (binaries, "linux-amd64", bundle.parent, revision)
            with patch.object(clients.subprocess, "check_output", side_effect=build_metadata):
                with self.assertRaises(FileExistsError):
                    clients.package(*package_args)
                with patch.object(clients.tarfile.TarFile, "addfile", side_effect=OSError("synthetic writer failure")):
                    with self.assertRaisesRegex(OSError, "synthetic writer failure"):
                        clients.package(binaries, "linux-amd64", temporary / "failed", revision)
                occupied = temporary / "occupied"
                occupied.mkdir()
                blocked_bundle = occupied / bundle.name
                blocked_checksum = occupied / checksum_path.name
                blocked_checksum.mkdir()
                with self.assertRaises(FileExistsError):
                    clients.package(binaries, "linux-amd64", occupied, revision)
                self.assertFalse(blocked_bundle.exists())
                self.assertTrue(blocked_checksum.is_dir())
                blocked_checksum.rmdir()
                real_link = clients.os.link

                def fail_archive_link(source, target):
                    if target == blocked_bundle:
                        raise OSError("synthetic second-link failure")
                    real_link(source, target)

                with patch.object(clients.os, "link", side_effect=fail_archive_link):
                    with self.assertRaisesRegex(OSError, "synthetic second-link failure"):
                        clients.package(binaries, "linux-amd64", occupied, revision)
                self.assertEqual(list(occupied.iterdir()), [])
                with contextlib.redirect_stdout(io.StringIO()):
                    clients.package(binaries, "linux-amd64", occupied, revision)
                self.assertEqual(
                    blocked_checksum.read_text(),
                    hashlib.sha256(blocked_bundle.read_bytes()).hexdigest() + "  " + bundle.name + "\n",
                )
            self.assertEqual(bundle.read_bytes(), original)
            self.assertEqual(checksum_path.read_bytes(), old_checksum)
            self.assertEqual(set(bundle.parent.iterdir()), {bundle, checksum_path})
            self.assertEqual(list((temporary / "failed").iterdir()), [])
            checksum = hashlib.sha256(bundle.read_bytes()).hexdigest()
            with tarfile.open(bundle) as archive:
                archive.extractall(package, filter="data")
            self.assertEqual(json.loads((package / "source.json").read_text())["source_revision"], revision)
            self.assertEqual(set(qualified), {"fc", "fcd", "fcmcp"})
            source = json.loads((package / "source.json").read_text())
            for name, body in qualified.items():
                self.assertEqual((package / "bin" / name).read_bytes(), body)
                self.assertEqual(source["binary_sha256"][name], hashlib.sha256(body).hexdigest())
            if sys.platform.startswith("linux"):
                for client, layout in clients.SKILL_ROOTS.items():
                    with self.subTest(client=client):
                        self.verify_installed_guidance(package, bundle, checksum, revision, client, temporary, layout)

    def verify_installed_guidance(self, package, bundle, checksum, revision, client, scope, layout):
        installed = scope / layout
        custom = installed / "firecontroller-reviews/references/host-local.md"
        mkdir_private_fixture(custom.parent, parents=True)
        custom.write_text("Custom host instructions.\n")
        custom.chmod(0o600)
        metadata = installed / "firecontroller-reviews/agents/openai.yaml"
        mkdir_private_fixture(metadata.parent)
        metadata.write_text("custom: preserve\n")
        metadata.chmod(0o600)
        existing_skill = installed / "firecontroller-reviews/SKILL.md"
        existing_skill.write_bytes((package / "skills/firecontroller-reviews/SKILL.md").read_bytes())
        existing_skill.chmod(0o600)
        with contextlib.redirect_stdout(io.StringIO()) as plan:
            clients.install_skills(bundle, checksum, revision, client, scope)
        self.assertIn("planned", plan.getvalue())
        self.assertEqual(existing_skill.read_bytes(), (package / "skills/firecontroller-reviews/SKILL.md").read_bytes())
        self.assertFalse((installed / "firecontroller-use").exists())
        with contextlib.redirect_stdout(io.StringIO()):
            clients.install_skills(bundle, checksum, revision, client, scope, apply=True)
        with contextlib.redirect_stdout(io.StringIO()) as replay:
            clients.install_skills(bundle, checksum, revision, client, scope, apply=True)
        self.assertIn("installed 0 changes", replay.getvalue())
        self.assertFalse((installed / "firecontroller-onboard").exists())
        self.assertEqual(custom.read_text(), "Custom host instructions.\n")
        self.assertEqual(metadata.read_text(), "custom: preserve\n")
        self.assertFalse((installed.parent / "docs").exists())
        for name in ("firecontroller-use", "firecontroller-reviews"):
            manifest = Path(name) / "SKILL.md"
            self.assertEqual((installed / manifest).read_bytes(), (package / "skills" / manifest).read_bytes())
        linked = 0
        for source in installed.rglob("*.md"):
            for destination in re.findall(r"\]\(([^\s)]+)", source.read_text()):
                destination = destination.strip("<>")
                parsed = urlsplit(destination)
                if parsed.scheme or parsed.netloc:
                    self.assertFalse(destination.startswith(clients.REPOSITORY + "/blob/main/"))
                    continue
                target = (source.parent / unquote(parsed.path)).resolve() if parsed.path else source
                self.assertTrue(target.is_relative_to(installed.resolve()), (source, destination))
                self.assertTrue(target.exists(), (source, destination))
                linked += 1
        self.assertGreater(linked, 100)
        scheduling = installed / "firecontroller-reviews/references/docs/review-scheduling.md"
        self.assertTrue(scheduling.is_file())
        # Generated documentation differs only in link destinations.
        normalize = lambda body: re.sub(r"(?<=\]\()[^\s)]+", "LINK", body)
        self.assertEqual(normalize(scheduling.read_text()), normalize((package / "docs/review-scheduling.md").read_text()))


class BundleTargetTests(unittest.TestCase):
    def test_non_native_targets_are_read_as_go_build_settings(self):
        for target in (("darwin", "arm64"), ("windows", "amd64"), ("linux", "arm64")):
            with self.subTest(target=target):
                self.assertEqual(clients.build_target(
                    'fixture: go1.27.5\n\tbuild\t-ldflags="-s -w"\n'
                    f"\tbuild\tGOOS={target[0]}\n\tbuild\tGOARCH={target[1]}\n"), target)

    def test_invalid_vcs_settings_never_reach_archive_or_output_creation(self):
        revision = "a" * 40
        target = "\tbuild\tGOOS=linux\n\tbuild\tGOARCH=amd64\n"
        valid_revision = f"\tbuild\tvcs.revision={revision}\n"
        valid_modified = "\tbuild\tvcs.modified=false\n"
        wrong_revision = "\tbuild\tvcs.revision=" + "b" * 40 + "\n"
        dirty = "\tbuild\tvcs.modified=true\n"
        spoof_revision = f"\tbuild\t-ldflags=-X=main.v=vcs.revision={revision}\n"
        spoof_modified = "\tbuild\t-gcflags=-trimpath=vcs.modified=false\n"
        for settings in (
            spoof_revision + valid_modified,
            valid_revision + spoof_modified,
            spoof_revision + spoof_modified,
            wrong_revision + valid_modified + spoof_revision,
            valid_revision + dirty + spoof_modified,
            valid_revision + valid_revision + valid_modified,
            valid_revision + wrong_revision + valid_modified,
            valid_revision + valid_modified + valid_modified,
            valid_revision + valid_modified + dirty,
            f"\tpath\tvcs.revision={revision}\n" + valid_modified,
            "\tbuild\tvcs.revision\n" + spoof_revision + valid_modified,
        ):
            with self.subTest(settings=settings), tempfile.TemporaryDirectory() as temp:
                destination = Path(temp) / "out"
                binaries = Path(temp) / "bin"
                binaries.mkdir()
                (binaries / "fc").write_bytes(b"synthetic binary")
                with patch.object(clients.subprocess, "check_output", side_effect=[revision, target + settings]) as run:
                    with self.assertRaisesRegex(ValueError, "clean build of the selected revision"):
                        clients.package(binaries, "linux-amd64", destination, revision)
                self.assertEqual(run.call_count, 2)
                self.assertFalse(destination.exists())

    def test_inaccurate_target_never_reaches_archive_or_output_creation(self):
        revision = "a" * 40
        for settings in (
            "\tbuild\tGOOS=linux\n\tbuild\tGOARCH=arm64\n",
            "\tbuild\tGOOS=windows\n\tbuild\tGOARCH=amd64\n",
            "\tpath\tGOOS=linux\n\tmod\tGOARCH=amd64\n",
            "\tbuild\tGOOS=linux\n\tbuild\tGOOS=linux\n\tbuild\tGOARCH=amd64\n",
        ):
            with self.subTest(settings=settings), tempfile.TemporaryDirectory() as temp:
                destination = Path(temp) / "out"
                binaries = Path(temp) / "bin"
                binaries.mkdir()
                (binaries / "fc").write_bytes(b"synthetic binary")
                metadata = f"\tbuild\tvcs.revision={revision}\n\tbuild\tvcs.modified=false\n" + settings
                with patch.object(clients.subprocess, "check_output", side_effect=[revision, metadata]) as run:
                    with self.assertRaisesRegex(ValueError, "build target"):
                        clients.package(binaries, "linux-amd64", destination, revision)
                self.assertEqual(run.call_count, 2)
                self.assertFalse(destination.exists())


class ServerBundleTests(unittest.TestCase):
    @unittest.skipUnless(sys.platform.startswith("linux"), "Linux wake installer")
    def test_install_relative_wake_binary_and_report_status_failure(self):
        installer = Path(__file__).resolve().parents[1] / "wake" / "install.sh"
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            home = root / "Test User %h"
            manager = root / "systemctl"
            manager.write_text('#!/bin/sh\ncase "$*" in *status*) exit 3;; esac\nexit 0\n')
            manager.chmod(0o755)
            binary = root / "test helper"
            binary.write_text('#!/bin/sh\nprintf "%s\\n" "$@" > "$HOME/verified"\n')
            result = subprocess.run(["sh", str(installer), "./test helper"], cwd=root, capture_output=True,
                                    env={"PATH": str(root) + os.pathsep + os.defpath, "HOME": str(home),
                                         "FC_WAKE_PROFILE_FILE": "manager profiles.json", "FC_WAKE_PROFILE": "manager %h"})
            self.assertEqual(result.returncode, 3, result.stderr)
            self.assertEqual((home / ".local/lib/firecontroller/wake/fc-wake").read_bytes(), binary.read_bytes())
            unit = (home / ".config/systemd/user/fc-wake.service").read_text()
            quoted = str(home).replace("%", "%%")
            self.assertIn('Environment="PATH=', unit)
            self.assertIn(f'{quoted}/.local/bin:', unit)
            self.assertEqual((home / "verified").read_text().splitlines(), [
                "-profile-file", str(root / "manager profiles.json"), "-profile", "manager %h", "-verify"])
            self.assertIn(f'ExecStart=:"{quoted}/.local/lib/firecontroller/wake/fc-wake" '
                          f'-profile-file "{root}/manager profiles.json" -profile "manager %%h"', unit)

    def test_manifest_describes_every_archive_and_leaves_nothing_else(self):
        root = Path(__file__).resolve().parents[2]
        revision = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=root, text=True,
                                           env=clients.git_repository_env()).strip()
        real_run, real_check_output = subprocess.run, subprocess.check_output
        built = []

        def compile_client(command, **kwargs):
            if command[:2] != ["/sdk/bin/go1.27.5", "build"]:
                return real_run(command, **kwargs)
            self.assertFalse(output.exists(), "published before all platforms were built")
            binary = Path(command[command.index("-o") + 1])
            target = kwargs["env"]["GOOS"] + "-" + kwargs["env"]["GOARCH"]
            built.append((target, binary.name))
            binary.write_text(f"{target}/{binary.name}", encoding="ascii")
            return subprocess.CompletedProcess(command, 0)

        def build_metadata(command, **kwargs):
            if command[:3] != ["/sdk/bin/go1.27.5", "version", "-m"]:
                return real_check_output(command, **kwargs)
            target, _ = Path(command[3]).read_text(encoding="ascii").split("/")
            system, machine = target.split("-")
            return (f"\tbuild\tGOOS={system}\n\tbuild\tGOARCH={machine}\n"
                    f"\tbuild\tvcs.revision={revision}\n\tbuild\tvcs.modified=false\n")

        platforms = ("linux-arm64", "darwin-arm64")
        names = ("fc", "fcmcp", "fc-wake")
        with tempfile.TemporaryDirectory() as temp, \
                patch.object(clients.subprocess, "run", side_effect=compile_client), \
                patch.object(clients.subprocess, "check_output", side_effect=build_metadata), \
                contextlib.redirect_stdout(io.StringIO()):
            output = Path(temp) / "out"
            with patch.dict(os.environ, FC_BUNDLE_GO="/sdk/bin/go1.27.5"):
                clients.build_server_bundles(revision, output, platforms)
            manifest = json.loads((output / "manifest.json").read_text())
            self.assertEqual({path.name for path in output.iterdir()}, {
                "manifest.json", "firecontroller-linux-arm64.tar.gz", "firecontroller-darwin-arm64.tar.gz"})
            expected_bundles = []
            for platform in platforms:
                artifact = output / f"firecontroller-{platform}.tar.gz"
                body = artifact.read_bytes()
                expected_bundles.append({"platform": platform, "sha256": hashlib.sha256(body).hexdigest(),
                                         "bytes": len(body)})
                with tarfile.open(artifact) as archive:
                    self.assertTrue(archive.getmember("tools/wake/install.sh").isfile())
                    self.assertEqual(archive.extractfile("tools/wake/install.sh").read(),
                                     (root / "tools/wake/install.sh").read_bytes())
                    for name in names:
                        self.assertTrue(archive.getmember("bin/" + name).isfile())
                        self.assertEqual(archive.extractfile("bin/" + name).read(),
                                         f"{platform}/{name}".encode("ascii"))
            self.assertEqual(manifest["source_revision"], revision)
            self.assertEqual(manifest["bundles"], expected_bundles)
            with self.assertRaisesRegex(ValueError, "windows-amd64"):
                clients.build_server_bundles(revision, Path(temp) / "windows", ["windows-amd64"])
        self.assertEqual(built, [(platform, name) for platform in platforms for name in names])


class AccountArchivePublicationTests(unittest.TestCase):
    def test_write_failure_leaves_no_output_and_allows_retry(self):
        with tempfile.TemporaryDirectory() as root:
            base = Path(root, "base.json")
            base.write_text('{"name":"fixture","version":"1.0.0"}')
            output = Path(root, "update.tar.gz")
            files = {"plugins/firecontroller/LICENSE": b"fixture license",
                     "plugins/firecontroller/NOTICE": b"fixture attribution",
                     "source.json": b'{"version":"0.1.1"}'}
            with patch.object(clients, "plugin_files", return_value=files), contextlib.redirect_stdout(io.StringIO()):
                with patch.object(tarfile.TarFile, "addfile", side_effect=OSError("fixture write failure")):
                    with self.assertRaisesRegex(OSError, "fixture write failure"):
                        clients.account_plugin_archive("a" * 40, base, output)
                self.assertEqual(list(Path(root).iterdir()), [base])
                clients.account_plugin_archive("a" * 40, base, output)
                completed = output.read_bytes()
                with self.assertRaises(FileExistsError):
                    clients.account_plugin_archive("a" * 40, base, output)
                self.assertEqual(output.read_bytes(), completed)
            with tarfile.open(output, "r:gz") as archive:
                self.assertIn("plugin.json", archive.getnames())


    def test_account_archive_flushes_stage_before_link_and_reports_directory_failure(self):
        files = {"plugins/firecontroller/LICENSE": b"fixture license",
                 "plugins/firecontroller/NOTICE": b"fixture attribution",
                 "source.json": b'{"version":"0.1.1"}'}
        for fail in (None, "stage", "directory"):
            with self.subTest(fail=fail), tempfile.TemporaryDirectory() as root:
                base = Path(root, "base.json")
                base.write_text('{"name":"fixture","version":"1.0.0"}')
                output = Path(root, "update.tar.gz")
                events = []
                link = clients.os.link

                def sync_file(path):
                    events.append("stage")
                    self.assertFalse(output.exists())
                    with tarfile.open(path, "r:gz") as archive:
                        self.assertIn("plugin.json", archive.getnames())
                    if fail == "stage":
                        raise OSError("stage sync")

                def publish(source, target):
                    events.append("link")
                    link(source, target)

                def sync_directory(path):
                    events.append("directory")
                    self.assertEqual(path, output.parent)
                    self.assertTrue(output.exists())
                    if fail == "directory":
                        raise OSError("directory sync")

                with (
                    patch.object(clients, "plugin_files", return_value=files),
                    patch.object(clients, "_fsync_staged_file", side_effect=sync_file),
                    patch.object(clients.os, "link", side_effect=publish),
                    patch.object(clients, "_fsync_publication_directory", side_effect=sync_directory),
                    contextlib.redirect_stdout(io.StringIO()),
                ):
                    if fail is None:
                        clients.account_plugin_archive("a" * 40, base, output)
                    else:
                        with self.assertRaisesRegex(OSError, fail + " sync"):
                            clients.account_plugin_archive("a" * 40, base, output)
                self.assertEqual(events, ["stage"] if fail == "stage" else ["stage", "link", "directory"])
                self.assertEqual(output.exists(), fail != "stage")
                if output.exists():
                    with tarfile.open(output, "r:gz") as archive:
                        self.assertIn("plugin.json", archive.getnames())


class AccountOverlayPortableContractTests(unittest.TestCase):
    def test_invalid_portable_names_refuse_before_packaging(self):
        for name in ("", "my_plugin", "My-plugin", "my--plugin", "my..plugin", "-plugin", "plugin.", "a" * 65):
            with self.subTest(name=name), patch.object(clients, "Path") as path, \
                    patch.object(clients, "plugin_files") as package:
                path.return_value.read_text.return_value = json.dumps({"name": name})
                with self.assertRaisesRegex(ValueError, "existing account plugin name does not satisfy Agent Plugins"):
                    clients.account_plugin_archive("a" * 40, "fixture.json", "unused")
                package.assert_not_called()

    def test_valid_names_continue_unchanged(self):
        for base in ({"name": "p"}, {"name": "existing.plugin-1"}, {"name": "a" * 64}):
            with self.subTest(base=base), patch.object(clients, "Path") as path, \
                    patch.object(clients, "plugin_files", side_effect=RuntimeError("packaging reached")) as package:
                path.return_value.read_text.return_value = json.dumps(base)
                with self.assertRaisesRegex(RuntimeError, "packaging reached"):
                    clients.account_plugin_archive("a" * 40, "fixture.json", "unused")
                package.assert_called_once_with("a" * 40, published_source=None)


class OfflinePluginOutputTests(unittest.TestCase):
    def test_plugin_rejects_a_locally_shallow_checkout_before_archiving(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            source = root / "source"
            shallow = root / "shallow"
            env = temporary_git_env()
            subprocess.run(["git", "init", "-q", "--object-format=sha1", "--template=", source], check=True, env=env)
            for message in ("first", "second"):
                subprocess.run(
                    ["git", "-C", source, "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
                     "-c", "commit.gpgsign=false",
                     "commit", "-qm", message, "--allow-empty"],
                    check=True, env=env,
                )
            subprocess.run(["git", "clone", "-q", "--depth=1", source.as_uri(), shallow], check=True, env=env)
            revision = subprocess.check_output(["git", "-C", shallow, "rev-parse", "HEAD"], text=True, env=env).strip()
            with self.assertRaisesRegex(ValueError, "requires a complete, non-shallow Git checkout"):
                clients.plugin_files(revision, root=shallow)

    def test_builds_both_marketplaces_at_exact_fixture_head_without_replacing_output(self):
        root = Path(__file__).resolve().parents[2]
        git_env = clients.git_repository_env()
        tracked = ("LICENSE", "NOTICE", "docs", "skills", ".markdownlint-cli2.jsonc")
        # The comparison checkout can be shallow; this archive reads only
        # its committed tree. The new repository has complete fixture history.
        archived = subprocess.check_output(["git", "archive", "HEAD", *tracked], cwd=root, env=git_env)
        with tempfile.TemporaryDirectory() as tmp, contextlib.redirect_stdout(io.StringIO()):
            fixture = Path(tmp) / "source"
            fixture.mkdir()
            with tarfile.open(fileobj=io.BytesIO(archived)) as archive:
                archive.extractall(fixture, filter="data")
            subprocess.run(["git", "init", "-q", "--object-format=sha1", "--template=", fixture], check=True, env=git_env)
            subprocess.run(["git", "add", "-f", "--", *tracked], cwd=fixture, check=True, env=git_env)
            subprocess.run(
                ["git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
                 "-c", "commit.gpgSign=false", "-c", "core.hooksPath=" + str(Path(tmp) / "no-hooks"),
                 "commit", "-qm", "tracked packaging fixture"],
                cwd=fixture, check=True, env=git_env,
            )
            revision = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=fixture, text=True, env=git_env).strip()
            output = Path(tmp).resolve() / "marketplace"
            clients.build_plugin(revision, output, root=fixture)
            self.assertEqual(json.loads((output / "source.json").read_text()),
                             {"source_revision": revision, "version": "0.1.1"})
            for path in (".agents/plugins/marketplace.json", ".claude-plugin/marketplace.json",
                         "plugins/firecontroller/.codex-plugin/plugin.json",
                         "plugins/firecontroller/.claude-plugin/plugin.json"):
                self.assertTrue((output / path).is_file(), path)
            packaged_readme = output / "README.md"
            self.assertIn("/blob/" + revision + "/docs/plugin.md", packaged_readme.read_text())
            original_notice = subprocess.check_output(["git", "show", revision + ":NOTICE"], cwd=fixture, env=git_env)
            self.assertEqual((output / "plugins/firecontroller/NOTICE").read_bytes(), original_notice)
            marker = output / "unrelated.txt"
            marker.write_text("keep this")
            with self.assertRaises(FileExistsError):
                clients.build_plugin(revision, output, root=fixture)
            self.assertEqual(marker.read_text(), "keep this")

    def test_failed_plugin_output_is_removed_and_can_be_retried(self):
        files = {"one.txt": b"one", "nested/two.txt": b"two",
                 "source.json": b'{"version":"0.1.1"}'}
        original_write = clients.write_plugin_file

        def fail_after_write(path, body):
            result = original_write(path, body)
            if path.name == "two.txt":
                raise OSError("simulated full disk")
            return result

        with tempfile.TemporaryDirectory() as temporary, contextlib.redirect_stdout(io.StringIO()):
            output = Path(temporary).resolve() / "marketplace"
            with patch.object(clients, "plugin_files", return_value=files):
                with patch.object(clients, "write_plugin_file", fail_after_write):
                    with self.assertRaisesRegex(OSError, "simulated full disk"):
                        clients.build_plugin("a" * 40, output)
                self.assertFalse(output.exists())
                clients.build_plugin("a" * 40, output)
                self.assertEqual((output / "nested/two.txt").read_bytes(), b"two")
                with self.assertRaises(FileExistsError):
                    clients.build_plugin("a" * 40, output)
                self.assertEqual((output / "one.txt").read_bytes(), b"one")

    @unittest.skipUnless(os.name == "posix", "POSIX mode and symlink fixture")
    def test_marketplace_output_is_private_under_permissive_umask(self):
        files = {"nested/two.txt": b"two", "source.json": b'{"version":"0.1.1"}'}
        with tempfile.TemporaryDirectory() as temporary, contextlib.redirect_stdout(io.StringIO()):
            root = Path(temporary).resolve()
            unsafe = root / "unsafe"
            unsafe.mkdir(mode=0o700)
            unsafe.chmod(0o770)
            alias = root / "alias"
            alias.symlink_to(unsafe, target_is_directory=True)
            with patch.object(clients, "plugin_files", return_value=files):
                for parent in (unsafe, alias):
                    with self.subTest(parent=parent):
                        with self.assertRaises(ValueError):
                            clients.build_plugin("a" * 40, parent / "marketplace")
                        self.assertFalse((parent / "marketplace").exists())
                previous = os.umask(0o002)
                try:
                    output = root / "new-parent" / "marketplace"
                    clients.build_plugin("a" * 40, output)
                finally:
                    os.umask(previous)
                for directory in (output.parent, output, output / "nested"):
                    self.assertEqual(directory.stat().st_mode & 0o777, 0o700)
                for path in (output / "source.json", output / "nested/two.txt"):
                    self.assertEqual(path.stat().st_mode & 0o777, 0o600)
                self.assertEqual((output / "nested/two.txt").read_bytes(), b"two")

    def test_marketplace_comparison_keeps_actual_archive_source(self):
        root = Path(__file__).resolve().parents[2]
        env = clients.git_repository_env()
        tracked = ("LICENSE", "NOTICE", "docs", "skills", ".markdownlint-cli2.jsonc")
        archived = subprocess.check_output(["git", "archive", "HEAD", *tracked], cwd=root, env=env)
        with tempfile.TemporaryDirectory() as tmp:
            fixture = Path(tmp) / "source"
            fixture.mkdir()
            with tarfile.open(fileobj=io.BytesIO(archived)) as archive:
                archive.extractall(fixture, filter="data")
            env = temporary_git_env()
            subprocess.run(["git", "init", "-q", "--object-format=sha1", "--template=", fixture], check=True, env=env)
            git = ["git", "-C", str(fixture), "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
                   "-c", "commit.gpgSign=false", "-c", "core.hooksPath=" + str(Path(tmp) / "no-hooks")]
            subprocess.run(git + ["add", "-f", "--", *tracked], check=True, env=env)
            subprocess.run(git + ["commit", "-qm", "published fixture"], check=True, env=env)
            label = subprocess.check_output(git + ["rev-parse", "HEAD"], text=True, env=env).strip()
            notice = fixture / "NOTICE"
            candidate_notice = notice.read_bytes() + b"\nCandidate fixture.\n"
            notice.write_bytes(candidate_notice)
            subprocess.run(git + ["add", "-f", "--", "NOTICE"], check=True, env=env)
            subprocess.run(git + ["commit", "-qm", "candidate fixture"], check=True, env=env)
            revision = subprocess.check_output(git + ["rev-parse", "HEAD"], text=True, env=env).strip()
            # A checkout set to rewrite line endings still packs the committed bytes.
            subprocess.run(git + ["config", "--local", "core.autocrlf", "true"], check=True, env=env)
            files = clients.plugin_files(revision, root=fixture, published_source=label)
        self.assertNotEqual(revision, label)
        self.assertEqual(files["plugins/firecontroller/NOTICE"], candidate_notice)
        marker = json.loads(files["source.json"])
        self.assertEqual(marker["source_revision"], revision)
        self.assertEqual(marker["comparison_label_revision"], label)
        self.assertTrue(marker["comparison_only"])
        readme = files["README.md"].decode()
        self.assertIn("Generated from FireController " + revision, readme)
        self.assertIn("/blob/" + label + "/docs/plugin.md", readme)
        self.assertIn("Comparison only", readme)

    def test_tree_comparison_requires_exact_file_names_content_and_modes(self):
        revision = "a" * 40
        label = "b" * 40
        tree = "c" * 40
        oid = b"d" * 40
        with patch.object(clients, "plugin_files", return_value={"README.md": b"payload"}), \
                patch.object(clients.subprocess, "check_output") as command:
            command.side_effect = [b"100644 blob " + oid + b"\tREADME.md\0", oid + b"\n"]
            self.assertTrue(clients.plugin_tree_matches(revision, label, tree))
            for entry in (b"100755 blob " + oid + b"\tREADME.md\0",
                          b"100644 blob " + oid + b"\tother.md\0",
                          b"040000 tree " + oid + b"\tempty\0", b""):
                command.side_effect = [entry]
                self.assertFalse(clients.plugin_tree_matches(revision, label, tree))
            command.side_effect = [b"100644 blob " + oid + b"\tREADME.md\0", b"e" * 40 + b"\n"]
            self.assertFalse(clients.plugin_tree_matches(revision, label, tree))

    @unittest.skipUnless(os.name == "posix", "POSIX C locale required")
    def test_account_overlay_reads_utf8_manifest_under_c_locale(self):
        script = """
import ast
import codecs
import json
import locale
from pathlib import Path
import re
import sys

assert codecs.lookup(locale.getpreferredencoding(False)).name == "ascii"
source, manifest = map(Path, sys.argv[1:])
tree = ast.parse(source.read_text(encoding="utf-8"))

class ReachedPackaging(Exception):
    pass

def stop_before_packaging(*args, **kwargs):
    raise ReachedPackaging

scope = dict(Path=Path, json=json, re=re, plugin_files=stop_before_packaging)
entry = next(node for node in tree.body if isinstance(node, ast.FunctionDef)
             and node.name == "account_plugin_archive")
exec(compile(ast.Module(body=[entry], type_ignores=[]), str(source), "exec"), scope)
try:
    scope["account_plugin_archive"]("a" * 40, manifest, manifest.with_suffix(".tar.gz"))
except ReachedPackaging:
    pass
else:
    raise AssertionError("expected to stop before packaging")
"""
        with tempfile.TemporaryDirectory() as temp:
            manifest = Path(temp) / "plugin.json"
            manifest.write_text(
                json.dumps({"name": "synthetic", "description": "caf\u00e9"}, ensure_ascii=False),
                encoding="utf-8",
            )
            env = dict(os.environ, LC_ALL="C", PYTHONUTF8="0", PYTHONCOERCECLOCALE="0")
            subprocess.run(
                [sys.executable, "-c", script, str(Path(clients.__file__)), str(manifest)],
                check=True, env=env, capture_output=True,
            )

    def test_account_overlay_refuses_non_default_skills_before_packaging(self):
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp) / "base.json"
            output = Path(tmp) / "overlay.tar.gz"
            for skills in ("./workflows/", "/opt/synthetic/skills/", "../skills/", "./skills/../skills/", "skills/", None):
                with self.subTest(skills=skills):
                    base.write_text(json.dumps({"name": "synthetic", "skills": skills}))
                    with patch.object(clients, "plugin_files") as package:
                        with self.assertRaisesRegex(ValueError, "cannot preserve a non-default skills path"):
                            clients.account_plugin_archive("a" * 40, base, output)
                    package.assert_not_called()
                    self.assertFalse(output.exists())

    def test_account_overlay_accepts_default_skills_without_trailing_slash(self):
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp) / "base.json"
            base.write_text(json.dumps({"name": "synthetic", "skills": "./skills"}))
            with patch.object(clients, "plugin_files", side_effect=RuntimeError("packaged")) as package:
                with self.assertRaisesRegex(RuntimeError, "packaged"):
                    clients.account_plugin_archive("a" * 40, base, Path(tmp) / "overlay.tar.gz")
            package.assert_called_once()

    def test_account_overlay_refuses_legacy_mcp_servers_before_packaging(self):
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp) / "base.json"
            output = Path(tmp) / "overlay.tar.gz"
            for mcp_servers in ("./.mcp.json", {"example": {}}, {}, None):
                with self.subTest(mcp_servers=mcp_servers):
                    base.write_text(json.dumps({"name": "synthetic", "mcpServers": mcp_servers}))
                    with patch.object(clients, "plugin_files") as package:
                        with self.assertRaisesRegex(ValueError, "cannot preserve legacy mcpServers"):
                            clients.account_plugin_archive("a" * 40, base, output)
                    package.assert_not_called()
                    self.assertFalse(output.exists())

    def test_account_overlay_refuses_to_truncate_existing_file(self):
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp) / "base.json"
            base.write_text('{"name":"synthetic","version":"1.2.3"}')
            output = Path(tmp) / "overlay.tar.gz"
            output.write_bytes(b"existing owner file")
            synthetic_plugin = {"plugins/firecontroller/LICENSE": b"fixture license",
                           "plugins/firecontroller/NOTICE": b"fixture attribution",
                           "source.json": b'{"version":"0.1.42"}'}
            with patch.object(clients, "plugin_files", return_value=synthetic_plugin):
                with self.assertRaises(FileExistsError):
                    clients.account_plugin_archive("a" * 40, base, output)
            self.assertEqual(output.read_bytes(), b"existing owner file")


    def test_account_overlay_preserves_agreed_interface_without_selecting_conflicts(self):
        interface = {"displayName": "Synthetic"}
        payload = {"plugins/firecontroller/LICENSE": b"fixture license",
                   "plugins/firecontroller/NOTICE": b"fixture attribution",
                   "source.json": b'{"version":"0.1.42"}'}
        with tempfile.TemporaryDirectory() as tmp, patch.object(clients, "plugin_files", return_value=payload):
            base = Path(tmp) / "base.json"
            for label, top in (("nested", None), ("matching", interface), ("conflict", {"displayName": "Other"})):
                with self.subTest(layout=label):
                    manifest = {"name": "synthetic", "version": "1.2.3",
                                "extensions": {"com.openai": {"interface": interface}}}
                    if top is not None:
                        manifest["interface"] = top
                    base.write_text(json.dumps(manifest))
                    output = Path(tmp) / (label + ".tar.gz")
                    if label == "conflict":
                        with self.assertRaisesRegex(ValueError, "interface metadata conflicts"):
                            clients.account_plugin_archive("a" * 40, base, output)
                        self.assertFalse(output.exists())
                        continue
                    with contextlib.redirect_stdout(io.StringIO()):
                        clients.account_plugin_archive("a" * 40, base, output)
                    with tarfile.open(output) as archive:
                        root = json.load(archive.extractfile("plugin.json"))
                        legacy = json.load(archive.extractfile(".codex-plugin/plugin.json"))
                    self.assertEqual(root["extensions"]["com.openai"]["interface"], interface)
                    self.assertEqual(legacy["extensions"], manifest["extensions"])
                    self.assertEqual(legacy.get("interface"), top)

    def test_account_overlay_never_selects_between_conflicting_onboarding_guides(self):
        guide = "./skills/firecontroller-onboard/SKILL.md"
        other = "./skills/firecontroller-use/SKILL.md"
        payload = {"plugins/firecontroller/LICENSE": b"fixture license",
                   "plugins/firecontroller/NOTICE": b"fixture attribution",
                   "source.json": b'{"version":"0.1.42"}',
                   "plugins/firecontroller/skills/firecontroller-onboard/SKILL.md": b"synthetic guide"}
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp) / "base.json"
            for index, (top, nested) in enumerate(((guide, None), (None, guide), (guide, guide), (other, guide))):
                with self.subTest(top=top, nested=nested):
                    original = {"name": "synthetic"}
                    if top is not None:
                        original["onboardingSkill"] = top
                    if nested is not None:
                        original["extensions"] = {"com.openai": {"onboardingSkill": nested}}
                    base.write_text(json.dumps(original))
                    output = Path(tmp) / f"guide-{index}.tar.gz"
                    with patch.object(clients, "plugin_files", return_value=payload), contextlib.redirect_stdout(io.StringIO()):
                        if top == other:
                            with self.assertRaisesRegex(ValueError, "onboarding skill conflicts"):
                                clients.account_plugin_archive("a" * 40, base, output)
                            self.assertFalse(output.exists())
                            continue
                        clients.account_plugin_archive("a" * 40, base, output)
                    with tarfile.open(output) as archive:
                        root = json.load(archive.extractfile("plugin.json"))
                        legacy = json.load(archive.extractfile(".codex-plugin/plugin.json"))
                    self.assertEqual(root["extensions"]["com.openai"]["onboardingSkill"], guide)
                    self.assertEqual(legacy.get("onboardingSkill"), top)
                    self.assertEqual(legacy.get("extensions"), original.get("extensions"))

    def test_account_overlay_retains_supported_nested_openai_metadata(self):
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp) / "base.json"
            nested = {
                "onboardingSkill": "./skills/firecontroller-onboard/SKILL.md",
                "review": {"test_cases": {"positive": [{"description": "synthetic"}]}},
                "publication": {"release_notes": "synthetic update"},
                "publicationPolicy": {"fixtureAudience": "example"},
                "hooks": [],
                "requires_local_executor": True,
                "unrecognized": {"fixture": "legacy only"},
            }
            existing = {
                "name": "synthetic", "version": "1.2.3", "apps": "./.app.json",
                "interface": {"displayName": "Synthetic"},
                "extensions": {"com.openai": nested},
            }
            base.write_text(json.dumps(existing))
            output = Path(tmp) / "overlay.tar.gz"
            payload = {"plugins/firecontroller/LICENSE": b"fixture license",
                           "plugins/firecontroller/NOTICE": b"fixture attribution",
                           "source.json": b'{"version":"0.1.42"}',
                       "plugins/firecontroller/skills/firecontroller-onboard/SKILL.md": b"synthetic skill"}
            with patch.object(clients, "plugin_files", return_value=payload), contextlib.redirect_stdout(io.StringIO()):
                clients.account_plugin_archive("a" * 40, base, output)
            with tarfile.open(output) as archive:
                root = json.load(archive.extractfile("plugin.json"))
                legacy = json.load(archive.extractfile(".codex-plugin/plugin.json"))
                self.assertEqual(root["extensions"]["com.openai"], {
                    "apps": existing["apps"], "interface": existing["interface"],
                    **{key: nested[key] for key in ("onboardingSkill", "review", "publication", "publicationPolicy",
                                                   "hooks", "requires_local_executor")},
                })
                self.assertEqual(legacy["extensions"], existing["extensions"])
                self.assertNotIn("publicationPolicy", legacy)
                self.assertEqual(
                    set(archive.getnames()),
                    {"plugin.json", ".codex-plugin/plugin.json", "skills/firecontroller-onboard/SKILL.md",
                     "licenses/firecontroller/LICENSE", "licenses/firecontroller/NOTICE"},
                )
                self.assertEqual(archive.extractfile("licenses/firecontroller/LICENSE").read(), b"fixture license")
                self.assertEqual(archive.extractfile("licenses/firecontroller/NOTICE").read(), b"fixture attribution")

    def test_account_overlay_shared_metadata_layout_matrix(self):
        payload = {"plugins/firecontroller/LICENSE": b"fixture license",
                   "plugins/firecontroller/NOTICE": b"fixture attribution",
                   "source.json": b'{"version":"0.1.42"}'}
        fields = (
            ("apps", "./.app.json", "./other.app.json", "app metadata"),
            ("hooks", ["./hooks/one.json"], [], "hooks"),
            ("requires_local_executor", True, False, "requires_local_executor"),
            ("publicationPolicy", {"fixture": True}, {"fixture": 1}, "publicationPolicy"),
            ("id", "assigned-id", "other-id", "id"),
            ("onboardingSkill", "./skills/firecontroller-onboard/SKILL.md", "./other/SKILL.md", "onboarding skill"),
            ("interface", {"displayName": "Synthetic"}, {"displayName": "Other"}, "interface metadata"),
        )
        with tempfile.TemporaryDirectory() as tmp, contextlib.redirect_stdout(io.StringIO()):
            base = Path(tmp) / "base.json"
            for key, value, other, label in fields:
                for layout in ("legacy", "nested", "matching", "conflicting"):
                    with self.subTest(key=key, layout=layout):
                        supplied = {"name": "synthetic", "version": "1.2.3"}
                        if layout != "nested":
                            supplied[key] = value
                        if layout != "legacy":
                            supplied["extensions"] = {"com.openai": {key: other if layout == "conflicting" else value}}
                        base.write_text(json.dumps(supplied))
                        output = Path(tmp) / f"{key}-{layout}.tar.gz"
                        with patch.object(clients, "plugin_files", return_value=payload):
                            if layout == "conflicting":
                                with self.assertRaisesRegex(ValueError, label + " conflicts between manifest layouts"):
                                    clients.account_plugin_archive("a" * 40, base, output)
                                self.assertFalse(output.exists())
                                continue
                            clients.account_plugin_archive("a" * 40, base, output)
                        with tarfile.open(output) as archive:
                            root = json.load(archive.extractfile("plugin.json"))
                            legacy = json.load(archive.extractfile(".codex-plugin/plugin.json"))
                        self.assertEqual(root["extensions"]["com.openai"], {key: value})
                        self.assertEqual(legacy, dict(supplied, version="1.2.42", skills="./skills/"))


    def test_account_overlay_rejects_conflicting_hook_or_executor_declarations(self):
        payload = {"plugins/firecontroller/LICENSE": b"fixture license",
                   "plugins/firecontroller/NOTICE": b"fixture attribution",
                   "source.json": b'{"version":"0.1.42"}'}
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp) / "base.json"
            output = Path(tmp) / "overlay.tar.gz"
            for key, top, nested in (
                ("hooks", ["./hooks/existing.json"], []),
                ("requires_local_executor", False, True),
                ("requires_local_executor", True, False),
            ):
                with self.subTest(key=key, top=top, nested=nested):
                    base.write_text(json.dumps({
                        "name": "synthetic", "version": "1.2.3", key: top,
                        "extensions": {"com.openai": {key: nested}},
                    }))
                    with patch.object(clients, "plugin_files", return_value=payload):
                        with self.assertRaisesRegex(ValueError, key + " conflicts between manifest layouts"):
                            clients.account_plugin_archive("a" * 40, base, output)
                    self.assertFalse(output.exists())

    def test_account_overlay_preserves_matching_publication_policy_and_refuses_conflict(self):
        payload = {"plugins/firecontroller/LICENSE": b"fixture license",
                   "plugins/firecontroller/NOTICE": b"fixture attribution",
                   "source.json": b'{"version":"0.1.42"}'}
        policy = {"fixtureAudience": "example", "fixtureSetting": True}
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp) / "base.json"
            for index, nested in enumerate((
                {"fixtureSetting": True, "fixtureAudience": "example"},
                {"fixtureSetting": True, "fixtureAudience": "other-example"},
                {"fixtureSetting": 1, "fixtureAudience": "example"},
            )):
                with self.subTest(nested=nested):
                    original = {
                        "name": "synthetic", "version": "1.2.3", "publicationPolicy": policy,
                        "extensions": {"com.openai": {"publicationPolicy": nested}},
                    }
                    base.write_text(json.dumps(original))
                    output = Path(tmp) / f"overlay-{index}.tar.gz"
                    with patch.object(clients, "plugin_files", return_value=payload), contextlib.redirect_stdout(io.StringIO()):
                        if index:
                            with self.assertRaisesRegex(ValueError, "publicationPolicy conflicts between manifest layouts"):
                                clients.account_plugin_archive("a" * 40, base, output)
                            self.assertFalse(output.exists())
                            continue
                        clients.account_plugin_archive("a" * 40, base, output)
                    with tarfile.open(output) as archive:
                        root = json.load(archive.extractfile("plugin.json"))
                        legacy = json.load(archive.extractfile(".codex-plugin/plugin.json"))
                    self.assertEqual(root["extensions"]["com.openai"]["publicationPolicy"], policy)
                    self.assertEqual(legacy["publicationPolicy"], policy)
                    self.assertEqual(legacy["extensions"], original["extensions"])

    def test_account_overlay_retains_supplied_nested_app_and_refuses_ambiguity(self):
        payload = {"plugins/firecontroller/LICENSE": b"fixture license",
                   "plugins/firecontroller/NOTICE": b"fixture attribution",
                   "source.json": b'{"version":"0.1.42"}'}
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp) / "base.json"
            app = "./.app.json"
            for index, legacy_app in enumerate((None, app, "./other.app.json")):
                with self.subTest(legacy_app=legacy_app):
                    supplied = {"name": "synthetic", "extensions": {"com.openai": {"apps": app}}}
                    if legacy_app is not None:
                        supplied["apps"] = legacy_app
                    base.write_text(json.dumps(supplied))
                    output = Path(tmp) / f"overlay-{index}.tar.gz"
                    with patch.object(clients, "plugin_files", return_value=payload), contextlib.redirect_stdout(io.StringIO()):
                        if legacy_app == "./other.app.json":
                            with self.assertRaisesRegex(ValueError, "app metadata conflicts"):
                                clients.account_plugin_archive("a" * 40, base, output)
                            self.assertFalse(output.exists())
                            continue
                        clients.account_plugin_archive("a" * 40, base, output)
                    with tarfile.open(output) as archive:
                        root = json.load(archive.extractfile("plugin.json"))
                        legacy = json.load(archive.extractfile(".codex-plugin/plugin.json"))
                        self.assertEqual(root["extensions"]["com.openai"]["apps"], app)
                        self.assertEqual(legacy["extensions"], supplied["extensions"])
                        self.assertEqual(legacy.get("apps"), legacy_app)
                        self.assertNotIn(".app.json", archive.getnames())

    def test_account_overlay_preserves_assigned_id_and_refuses_ambiguity(self):
        payload = {"plugins/firecontroller/LICENSE": b"fixture license",
                   "plugins/firecontroller/NOTICE": b"fixture attribution",
                   "source.json": b'{"version":"0.1.42"}'}
        assigned = "assigned-plugin-id"
        cases = (
            ({"extensions": {"com.openai": {"id": assigned}}}, True),
            ({"id": assigned, "extensions": {"com.openai": {"id": assigned}}}, True),
            ({"id": assigned}, True),
            ({"id": "different", "extensions": {"com.openai": {"id": assigned}}}, False),
            ({"id": None, "extensions": {"com.openai": {"id": assigned}}}, False),
        )
        with tempfile.TemporaryDirectory() as tmp, contextlib.redirect_stdout(io.StringIO()):
            base = Path(tmp) / "base.json"
            for index, (identity, valid) in enumerate(cases):
                with self.subTest(identity=identity):
                    supplied = {"name": "synthetic", **identity}
                    base.write_text(json.dumps(supplied))
                    output = Path(tmp) / f"overlay-{index}.tar.gz"
                    with patch.object(clients, "plugin_files", return_value=payload):
                        if not valid:
                            with self.assertRaisesRegex(ValueError, "account plugin id conflicts"):
                                clients.account_plugin_archive("a" * 40, base, output)
                            self.assertFalse(output.exists())
                            continue
                        clients.account_plugin_archive("a" * 40, base, output)
                    with tarfile.open(output) as archive:
                        root = json.load(archive.extractfile("plugin.json"))
                        legacy = json.load(archive.extractfile(".codex-plugin/plugin.json"))
                    self.assertEqual(root["extensions"]["com.openai"]["id"], assigned)
                    self.assertEqual(legacy.get("id"), supplied.get("id"))
                    self.assertEqual(legacy.get("extensions"), supplied.get("extensions"))


    def test_account_overlay_preserves_onboarding_and_app_metadata(self):
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp) / "base.json"
            existing = {
                "name": "synthetic",
                "version": "1.2.3",
                "apps": "./.app.json",
                "interface": {"icon": "./assets/icon.png"},
                "onboardingSkill": "./skills/firecontroller-onboard/SKILL.md",
            }
            base.write_text(json.dumps(existing))
            output = Path(tmp) / "overlay.tar.gz"
            payload = {"plugins/firecontroller/LICENSE": b"fixture license",
                           "plugins/firecontroller/NOTICE": b"fixture attribution",
                           "source.json": b'{"version":"0.1.42"}',
                       "plugins/firecontroller/skills/firecontroller-onboard/SKILL.md": b"synthetic skill"}
            with patch.object(clients, "plugin_files", return_value=payload), contextlib.redirect_stdout(io.StringIO()):
                clients.account_plugin_archive("a" * 40, base, output)
            with tarfile.open(output) as archive:
                root = json.load(archive.extractfile("plugin.json"))
                legacy = json.load(archive.extractfile(".codex-plugin/plugin.json"))
                for key in ("apps", "interface", "onboardingSkill"):
                    self.assertEqual(root["extensions"]["com.openai"][key], existing[key])
                    self.assertEqual(legacy[key], existing[key])
                self.assertEqual(
                    set(archive.getnames()),
                    {"plugin.json", ".codex-plugin/plugin.json", "skills/firecontroller-onboard/SKILL.md",
                     "licenses/firecontroller/LICENSE", "licenses/firecontroller/NOTICE"},
                )
                self.assertEqual(archive.extractfile("licenses/firecontroller/LICENSE").read(), b"fixture license")
                self.assertEqual(archive.extractfile("licenses/firecontroller/NOTICE").read(), b"fixture attribution")

    def test_account_compare_only_retains_archive_inventory_without_writing_output(self):
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp) / "base.json"
            base.write_text(json.dumps({"name": "synthetic"}))
            output = Path(tmp) / "archive.tar.gz"
            synthetic_plugin = {"plugins/firecontroller/LICENSE": b"fixture license",
                                "plugins/firecontroller/NOTICE": b"fixture attribution",
                                "source.json": b'{"version":"0.1.42","comparison_only":true}'}
            with patch.object(clients, "plugin_files", return_value=synthetic_plugin), contextlib.redirect_stdout(io.StringIO()):
                clients.account_plugin_archive("a" * 40, base, output)
                digest = hashlib.sha256(output.read_bytes()).hexdigest()
                files = set(Path(tmp).iterdir())
                self.assertTrue(clients.account_plugin_archive("b" * 40, base, None, published_source="a" * 40,
                                                               compare_sha256=digest))
                self.assertFalse(clients.account_plugin_archive("b" * 40, base, None, published_source="a" * 40,
                                                                compare_sha256="0" * 64))
                self.assertEqual(set(Path(tmp).iterdir()), files)
                with self.assertRaisesRegex(ValueError, "with no output"):
                    clients.account_plugin_archive("b" * 40, base, output, published_source="a" * 40,
                                                   compare_sha256=digest)

    def test_account_overlay_preserves_labels_and_refuses_version_regression(self):
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp) / "base.json"
            synthetic_plugin = {"plugins/firecontroller/LICENSE": b"fixture license",
                           "plugins/firecontroller/NOTICE": b"fixture attribution",
                           "source.json": json.dumps({
                               "version": "0.1.42", "source_revision": "a" * 40,
                               "comparison_only": True, "comparison_label_revision": "b" * 40,
                           }).encode()}
            with patch.object(clients, "plugin_files", return_value=synthetic_plugin), contextlib.redirect_stdout(io.StringIO()):
                for index, base_version, expected in (
                        (0, None, "1.0.42"), (1, "1.2.3", "1.2.42"),
                        (2, "1.2.42", "1.2.42"), (3, "1.2.42-rc.1+metadata", "1.2.42"),
                        (4, "1.2.500", None)):
                    with self.subTest(base_version=base_version):
                        manifest = {"name": "synthetic"}
                        if base_version is not None:
                            manifest["version"] = base_version
                        base.write_text(json.dumps(manifest))
                        output = Path(tmp) / f"overlay-{index}.tar.gz"
                        if expected is None:
                            with self.assertRaisesRegex(ValueError, "would lower"):
                                clients.account_plugin_archive("a" * 40, base, output)
                            self.assertFalse(output.exists())
                            continue
                        clients.account_plugin_archive("a" * 40, base, output, published_source="b" * 40)
                        with tarfile.open(output) as archive:
                            marker = json.load(archive.extractfile("source.json"))
                            self.assertEqual(marker["source_revision"], "a" * 40)
                            self.assertEqual(marker["comparison_label_revision"], "b" * 40)
                            self.assertTrue(marker["comparison_only"])
                            for path in ("plugin.json", ".codex-plugin/plugin.json"):
                                self.assertEqual(json.load(archive.extractfile(path))["version"], expected)


class InstallSkillBoundaryTests(unittest.TestCase):
    revision = "a" * 40
    predecessor = "b" * 40

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        self.bundle = self.root / "current.tar.gz"
        self.files = {
            "source.json": json.dumps({"source_revision": self.revision}).encode(),
            "skills/firecontroller-use/SKILL.md": b"---\nname: firecontroller-use\n---\nCurrent.\n",
            "skills/firecontroller-reviews/SKILL.md": b"---\nname: firecontroller-reviews\n---\nCurrent.\n",
        }
        self.write_bundle()
        self.installed = self.root / ".claude/skills"

    def write_bundle(self):
        with tarfile.open(self.bundle, "w:gz") as archive:
            for name, data in self.files.items():
                member = tarfile.TarInfo(name)
                member.size = len(data)
                archive.addfile(member, io.BytesIO(data))
        self.checksum = hashlib.sha256(self.bundle.read_bytes()).hexdigest()

    def install(self, **options):
        with contextlib.redirect_stdout(io.StringIO()):
            clients.install_skills(self.bundle, options.pop("checksum", self.checksum),
                                   options.pop("revision", self.revision), "claude-code",
                                   self.root, **options)

    def test_copy_is_unavailable_without_platform_permission_verification(self):
        with patch.object(clients.sys, "platform", "win32"):
            with self.assertRaisesRegex(ValueError, r"copy mode is not supported.*--managed-current"):
                self.install(apply=True)
        self.assertFalse(self.installed.exists())

    @unittest.skipUnless(sys.platform.startswith("linux"), "verified copy permissions are Linux-only")
    def test_interrupted_copy_rolls_back_new_links_even_after_link_commits(self):
        reference = "skills/firecontroller-use/references/operations.md"
        self.files[reference] = b"Packaged instructions."
        self.write_bundle()
        existing = self.installed / "firecontroller-reviews/SKILL.md"
        mkdir_private_fixture(existing.parent, parents=True)
        existing.write_bytes(self.files["skills/firecontroller-reviews/SKILL.md"])
        existing.chmod(0o600)
        original_link = os.link

        def interrupt_after_link(source, target):
            original_link(source, target)
            if Path(target).name == "operations.md":
                raise KeyboardInterrupt()

        with patch.object(clients.os, "link", side_effect=interrupt_after_link):
            with self.assertRaises(KeyboardInterrupt):
                self.install(apply=True)
        self.assertEqual(existing.read_bytes(), self.files["skills/firecontroller-reviews/SKILL.md"])
        self.assertFalse((self.installed / "firecontroller-use/SKILL.md").exists())
        self.assertFalse((self.installed / "firecontroller-use/references/operations.md").exists())
        self.install(apply=True)
        self.assertEqual((self.installed / "firecontroller-use/references/operations.md").read_bytes(),
                         self.files[reference])

    @unittest.skipUnless(sys.platform.startswith("linux"), "verified copy permissions are Linux-only")
    def test_copy_installers_serialize_preflight_through_failed_apply_rollback(self):
        import fcntl

        files = clients.release_skill_files(self.bundle, self.checksum, self.revision)
        layout = clients.SKILL_ROOTS["claude-code"]
        first_linked = threading.Event()
        second_waiting = threading.Event()
        release_first = threading.Event()
        original_lock = fcntl.flock
        original_link = os.link
        original_match = clients.copy_destination_matches
        second_matches = []

        def observe_lock(fd, operation):
            if threading.current_thread().name.startswith("second-install"):
                second_waiting.set()
            return original_lock(fd, operation)

        def observe_match(path, body):
            if threading.current_thread().name.startswith("second-install"):
                second_matches.append(path)
            return original_match(path, body)

        def fail_first_after_publish(source, target):
            original_link(source, target)
            if threading.current_thread().name.startswith("first-install"):
                first_linked.set()
                if not release_first.wait(5):
                    raise AssertionError("test did not release first installer")
                raise OSError("synthetic first installer failure")

        def install():
            return clients.install_copied_skills(self.root, layout, files, apply=True)

        with (patch.object(fcntl, "flock", side_effect=observe_lock),
              patch.object(clients.os, "link", side_effect=fail_first_after_publish),
              patch.object(clients, "copy_destination_matches", side_effect=observe_match),
              concurrent.futures.ThreadPoolExecutor(max_workers=1, thread_name_prefix="first-install") as first,
              concurrent.futures.ThreadPoolExecutor(max_workers=1, thread_name_prefix="second-install") as second):
            failed = first.submit(install)
            try:
                self.assertTrue(first_linked.wait(5))
                succeeded = second.submit(install)
                self.assertTrue(second_waiting.wait(5))
                # The held descriptor locks the root itself, not a replaceable lock file.
                probe = os.open(self.root, os.O_RDONLY | os.O_DIRECTORY)
                try:
                    with self.assertRaises(BlockingIOError):
                        original_lock(probe, fcntl.LOCK_EX | fcntl.LOCK_NB)
                finally:
                    os.close(probe)
                self.assertEqual(second_matches, [])
            finally:
                release_first.set()
            with self.assertRaisesRegex(OSError, "synthetic first installer failure"):
                failed.result(timeout=5)
            self.assertEqual(succeeded.result(timeout=5), len(files))

        for relative, body in files.items():
            self.assertEqual((self.installed / relative).read_bytes(), body)
        self.assertEqual(install(), 0)

    @unittest.skipUnless(sys.platform.startswith("linux"), "verified copy permissions are Linux-only")
    def test_differing_local_files_preserve_entire_scope_and_report_all_paths(self):
        manifest_name = "firecontroller-use/SKILL.md"
        local_name = "firecontroller-use/references/operations.md"
        carry_name = "firecontroller-use/references/recovery.md"
        added_name = "firecontroller-use/references/new.md"
        self.files["skills/" + local_name] = b"Original guidance.\n"
        self.files["skills/" + carry_name] = b"Unchanged guidance.\n"
        self.write_bundle()
        self.install(apply=True)
        local_note = self.installed / "firecontroller-use/references/local.txt"
        local_note.write_bytes(b"Local note.\n")

        def snapshot():
            return {p.relative_to(self.installed): p.read_bytes()
                    for p in self.installed.rglob("*") if p.is_file()}

        before = snapshot()
        self.files["skills/" + manifest_name] += b"New release guidance.\n"
        self.files["skills/" + local_name] = b"New release operations.\n"
        self.files["skills/" + added_name] = b"New companion.\n"
        self.write_bundle()
        for apply in (False, True):
            with self.subTest(apply=apply):
                with self.assertRaisesRegex(ValueError, "firecontroller-use not upgraded") as refused:
                    self.install(apply=apply)
                for name in (manifest_name, local_name):
                    self.assertIn(str(self.installed / name), str(refused.exception))
                self.assertEqual(snapshot(), before)
                self.assertFalse((self.installed / added_name).exists())

    @unittest.skipUnless(sys.platform.startswith("linux"), "verified copy permissions are Linux-only")
    def test_wrong_or_ambiguous_identity_does_not_allow_replacement(self):
        existing = self.installed / "firecontroller-use/SKILL.md"
        mkdir_private_fixture(existing.parent, parents=True)
        for name in ('"other-skill"', "firecontroller-use\nname: other-skill"):
            with self.subTest(name=name):
                original = f"---\nname: {name}\n---\nKeep this.\n"
                existing.write_text(original)
                existing.chmod(0o600)
                with self.assertRaisesRegex(ValueError, "not upgraded"):
                    self.install(apply=True)
                self.assertEqual(existing.read_text(), original)

    def test_refuses_unverified_bundles_and_skill_path_conflicts_before_writing(self):
        for options, reason in (
            ({"checksum": "0" * 64}, "SHA-256 mismatch"),
            ({"revision": "0" * 40}, "source revision mismatch"),
        ):
            with self.subTest(options=options), self.assertRaisesRegex(ValueError, reason):
                self.install(apply=True, **options)
            self.assertFalse(self.installed.exists())

        self.files["skills/firecontroller-use/../foreign"] = b"invalid"
        self.write_bundle()
        with self.assertRaisesRegex(ValueError, "unexpected member"):
            self.install(apply=True)
        self.assertFalse(self.installed.exists())

    @unittest.skipUnless(sys.platform.startswith("linux"), "verified copy permissions are Linux-only")
    def test_preserves_unrelated_skill_collision_and_first_skill(self):
        review = self.installed / "firecontroller-reviews/SKILL.md"
        mkdir_private_fixture(review.parent, parents=True)
        review.write_text("---\nname: other-skill\n---\nLocal.\n")
        review.chmod(0o600)
        with self.assertRaisesRegex(ValueError, "not upgraded"):
            self.install(apply=True)
        self.assertIn("Local.", review.read_text())
        self.assertFalse((self.installed / "firecontroller-use").exists())

    @unittest.skipUnless(sys.platform.startswith("linux"), "verified copy permissions are Linux-only")
    def test_preserves_unowned_file_at_a_package_path(self):
        relative = "firecontroller-reviews/references/operations.md"
        self.files["skills/" + relative] = b"Packaged instructions."
        self.write_bundle()
        local = self.installed / relative
        mkdir_private_fixture(local.parent, parents=True)
        local.write_bytes(b"Local instructions.")
        local.chmod(0o600)
        with self.assertRaisesRegex(ValueError, "no verified predecessor"):
            self.install(apply=True)
        self.assertEqual(local.read_bytes(), b"Local instructions.")
        self.assertFalse((self.installed / "firecontroller-use").exists())

    @unittest.skipUnless(__import__("os").name == "posix", "POSIX symlink fixture")
    def test_only_managed_links_are_replaced_and_current_generation_is_verified(self):
        generation = self.root / "releases" / self.revision
        for name, body in self.files.items():
            path = generation / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(body)
        current = generation.parent / "current"
        current.symlink_to(generation)
        previous = generation.parent / self.predecessor
        old_usage = previous / "skills/firecontroller-use"
        old_usage.mkdir(parents=True)
        (previous / "source.json").write_text(json.dumps({"source_revision": self.predecessor}))
        (old_usage / "SKILL.md").write_text("Prior release.\n")

        self.installed.mkdir(parents=True)
        usage = self.installed / "firecontroller-use"
        review = self.installed / "firecontroller-reviews"
        usage.symlink_to(old_usage)
        foreign = self.root / "unrelated"
        foreign.mkdir()
        review.symlink_to(foreign)

        with self.assertRaisesRegex(ValueError, "occupied"):
            self.install(apply=True, managed_current=current)
        self.assertEqual(usage.readlink(), old_usage)
        self.assertEqual(review.readlink(), foreign)
        self.assertEqual(list(foreign.iterdir()), [])

        review.unlink()
        review.symlink_to(current / "skills/firecontroller-reviews")
        review_stat = review.lstat()
        self.install(managed_current=current)
        self.assertEqual(usage.readlink(), old_usage)
        self.install(apply=True, managed_current=current)
        self.assertEqual(usage.readlink(), current / "skills/firecontroller-use")
        self.assertEqual(usage.resolve(), generation / "skills/firecontroller-use")
        installed_review_stat = review.lstat()
        self.assertEqual(
            (installed_review_stat.st_dev, installed_review_stat.st_ino),
            (review_stat.st_dev, review_stat.st_ino),
        )
        self.assertEqual(review.readlink(), current / "skills/firecontroller-reviews")
        self.assertEqual((old_usage / "SKILL.md").read_text(), "Prior release.\n")
        self.assertEqual((usage / "SKILL.md").read_bytes(), self.files["skills/firecontroller-use/SKILL.md"])

        (generation / "skills/firecontroller-use/SKILL.md").write_text("Local modification.\n")
        with self.assertRaisesRegex(ValueError, "differs from the verified bundle"):
            self.install(apply=True, managed_current=current)
        self.assertEqual((usage / "SKILL.md").read_text(), "Local modification.\n")


    @unittest.skipUnless(os.name == "posix", "POSIX symlink fixture")
    def test_managed_install_creates_then_updates_verified_predecessor(self):
        generation = self.root / "releases" / self.revision
        for name, body in self.files.items():
            path = generation / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(body)
        current = generation.parent / "current"
        current.symlink_to(generation, target_is_directory=True)

        self.install(managed_current=current)
        self.assertFalse(self.installed.exists())
        self.install(apply=True, managed_current=current)
        usage = self.installed / "firecontroller-use"
        review = self.installed / "firecontroller-reviews"
        self.assertEqual(usage.readlink(), current / "skills/firecontroller-use")
        self.assertEqual(review.readlink(), current / "skills/firecontroller-reviews")
        review_stat = review.lstat()

        previous = generation.parent / self.predecessor
        old_usage = previous / "skills/firecontroller-use"
        old_usage.mkdir(parents=True)
        (previous / "source.json").write_text(
            json.dumps({"source_revision": self.predecessor}), encoding="utf-8",
        )
        (old_usage / "SKILL.md").write_text("Prior release.\n", encoding="utf-8")
        usage.unlink()
        usage.symlink_to(old_usage, target_is_directory=True)
        self.install(apply=True, managed_current=current)
        self.assertEqual(usage.readlink(), current / "skills/firecontroller-use")
        self.assertEqual((usage / "SKILL.md").read_bytes(),
                         self.files["skills/firecontroller-use/SKILL.md"])
        self.assertEqual((old_usage / "SKILL.md").read_text(encoding="utf-8"), "Prior release.\n")
        after = review.lstat()
        self.assertEqual((after.st_dev, after.st_ino), (review_stat.st_dev, review_stat.st_ino))
        self.assertEqual(review.readlink(), current / "skills/firecontroller-reviews")


class GitEnvironmentTests(unittest.TestCase):
    def test_plugin_git_subprocesses_disable_object_replacement(self):
        revision = "a" * 40
        archive = io.BytesIO()
        with tarfile.open(fileobj=archive, mode="w"):
            pass
        with (
            patch.dict(os.environ, {"GIT_NO_REPLACE_OBJECTS": "0"}),
            patch.object(subprocess, "check_output", side_effect=["false", archive.getvalue(), "1"]) as git,
            patch.object(clients, "installed_skill_guidance", side_effect=ValueError("fixture boundary")),
        ):
            with self.assertRaisesRegex(ValueError, "fixture boundary"):
                clients.plugin_files(revision, root=Path("."))
        commands = [call.args[0] for call in git.call_args_list]
        self.assertEqual([commands[0][1], commands[1][5], commands[2][1]], ["rev-parse", "archive", "rev-list"])
        self.assertTrue(all(call.kwargs["env"]["GIT_NO_REPLACE_OBJECTS"] == "1" for call in git.call_args_list))

    def test_git_environment_does_not_retarget_checkout_or_fixture(self):
        keys = ("GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
                "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_SHALLOW_FILE", "GIT_GRAFT_FILE", "GIT_NAMESPACE",
                "GIT_IMPLICIT_WORK_TREE", "GIT_PREFIX", "GIT_REPLACE_REF_BASE")
        environment = dict.fromkeys(keys, "synthetic")
        environment.update(PATH="/inert/bin", GIT_CONFIG_COUNT="1", GIT_NO_REPLACE_OBJECTS="0",
                           GIT_CONFIG_KEY_0="core.test", GIT_CONFIG_VALUE_0="inert")
        with patch.dict(os.environ, environment, clear=True):
            regular = clients.git_repository_env()
            temporary = temporary_git_env()
            self.assertEqual(dict(os.environ), environment)
        for result in (regular, temporary):
            self.assertTrue(result.keys().isdisjoint(keys))
            self.assertEqual(result["PATH"], "/inert/bin")
            self.assertEqual(result["GIT_NO_REPLACE_OBJECTS"], "1")
        self.assertEqual(regular["GIT_CONFIG_COUNT"], "1")
        self.assertNotIn("GIT_CONFIG_COUNT", temporary)
        self.assertNotIn("GIT_CONFIG_KEY_0", temporary)
        self.assertNotIn("GIT_CONFIG_VALUE_0", temporary)
        self.assertEqual(temporary["GIT_CONFIG_GLOBAL"], os.devnull)
        self.assertEqual(temporary["GIT_CONFIG_NOSYSTEM"], "1")

if __name__ == "__main__":
    unittest.main()
