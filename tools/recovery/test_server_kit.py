import errno
import io
import json
import os
import stat
import sys
import tarfile
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).parent))
import server_kit

FAKE_KUBECTL = '''#!%s
import json, sys
if "deployments," in " ".join(sys.argv):
    print(json.dumps({"items": [
        {"kind": "Secret", "type": "Opaque", "metadata": {"name": "keys"}},
        {"kind": "Secret", "type": "kubernetes.io/tls", "metadata": {"name": "certificate"}},
        {"kind": "Deployment", "spec": {"template": {"spec": {"volumes": [{"hostPath": {"path": p}} for p in %r]}}}}]}))
elif "certificates.cert-manager.io" in sys.argv:
    print(json.dumps({"items": []}))
else:
    sys.exit("no such kind")
'''


class ServerKit(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.top = Path(temporary.name).resolve()
        self.root, self.units, self.login = self.top / "root", self.top / "units", self.top / "login"
        self.offsite_root = self.top / "offsite"
        for path, body in {
            self.root / "data/firecontroller.sqlite": "records",
            self.root / "operator-hosted-v1/merge-gate.pem": "key",
            self.root / "operator-offsite-v1/releases/abc/fcd": "program",
            self.root / "operator-hosted-v1/big": "x" * (server_kit.MAX_FILE + 1),
            self.units / "firecontroller-restore-proof.service": "unit",
            self.units / "firecontroller-batch.service.d/60.conf": "drop-in",
            self.units / "other.service": "not ours",
            self.login / "auth.json": "login",
            self.top / "instance": "instance_1",
        }.items():
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(body)
        kubectl = self.top / "kubectl"
        kubectl.write_text(FAKE_KUBECTL % (sys.executable, [str(self.root / "data"), str(self.root / "operator-hosted-v1"), str(self.login)]))
        kubectl.chmod(0o700)
        self.settings = {"data_root": str(self.root), "kubectl": [str(kubectl)], "namespace": "fc", "instance_file": str(self.top / "instance")}

    def collect(self):
        body = io.BytesIO()
        server_kit.collect(self.settings, body, self.units, self.top / "host-settings", self.offsite_root)
        path = self.top / "kit.tar.gz"
        path.write_bytes(body.getvalue())
        return path

    def test_unmounted_host_settings_are_in_the_private_kit_once(self):
        config = self.top / "host-settings"
        config.mkdir()
        batch = config / "offsite-batch.json"
        batch.write_text('{"configs":["/example"]}')
        self.settings["instance_file"] = str(batch)
        other = config / "offsite-local.json"
        other.write_text("{}")
        path = self.collect()
        with tarfile.open(path) as archive:
            for item in (batch, other):
                name = "files" + str(item)
                self.assertEqual(archive.getnames().count(name), 1)
                self.assertEqual(archive.extractfile(name).read(), item.read_bytes())

    def test_kit_collects_only_explicit_private_offsite_credentials(self):
        config = self.top / "host-settings"
        config.mkdir()
        credentials = self.offsite_root / "rclone-configs"
        self.offsite_root.mkdir(mode=0o700)
        credentials.mkdir(mode=0o700)
        standalone = self.offsite_root / "rclone.conf"
        selected = credentials / "onedrive.conf"
        unlisted = credentials / "unlisted.conf"
        for path in (standalone, selected, unlisted):
            path.write_text("synthetic " + path.name)
            path.chmod(0o600)

        def write(path, value):
            path.write_text(json.dumps({"version": 1, **value}))
        write(config / "offsite.json", {"rclone_config": str(standalone)})
        write(config / "offsite-onedrive.json", {"rclone_config": str(selected)})
        write(config / "offsite-unused.json", {"rclone_config": str(unlisted)})
        write(config / "batch.json", {"configs": [str(config / "offsite-onedrive.json")]})
        path = self.collect()
        kit = server_kit.read_kit(path)
        with tarfile.open(path) as archive:
            for credential in (standalone, selected):
                member = archive.getmember("files" + str(credential))
                self.assertEqual(member.mode, 0o600)
                self.assertEqual(archive.extractfile(member).read(), credential.read_bytes())
                self.assertEqual(kit["saved"].count(str(credential)), 1)
            for directory in (self.offsite_root, credentials):
                self.assertEqual(archive.getmember("files" + str(directory)).mode, 0o700)
                self.assertIn(str(directory), kit["directories"])
            self.assertNotIn("files" + str(unlisted), archive.getnames())

    def test_kit_reports_invalid_or_unreadable_offsite_references_without_following(self):
        config = self.top / "host-settings"
        config.mkdir()
        self.offsite_root.mkdir(mode=0o700)
        outside = self.top / "outside"
        outside.mkdir(mode=0o700)
        victim = outside / "victim.conf"
        victim.write_text("synthetic outside")
        victim.chmod(0o600)
        credentials = self.offsite_root / "rclone-configs"
        credentials.mkdir(mode=0o700)
        missing = credentials / "missing.conf"
        linked = credentials / "linked.conf"
        linked.symlink_to(victim)
        permissive = credentials / "permissive.conf"
        permissive.write_text("synthetic nonprivate")
        permissive.chmod(0o644)
        oversized = credentials / "oversized.conf"
        oversized.write_bytes(b"x" * (server_kit.MAX_FILE + 1))
        oversized.chmod(0o600)
        aliased = credentials / "aliased.conf"
        os.link(victim, aliased)
        def write(path, value):
            path.write_text(json.dumps({"version": 1, **value}))
        members = []
        for i, path in enumerate((missing, linked, permissive, victim, oversized, aliased)):
            destination = config / ("offsite-%d.json" % i)
            write(destination, {"rclone_config": str(path)})
            members.append(str(destination))
        missing_config = config / "missing.json"
        members.append(str(missing_config))
        # A destination outside host_config must not be followed.
        outside_config = outside / "outside.json"
        write(outside_config, {"rclone_config": str(victim)})
        members.append(str(outside_config))
        write(config / "offsite-batch.json", {"configs": members})
        path = self.collect()
        skipped = "\n".join(server_kit.read_kit(path)["skipped"])
        for path_value in (missing, linked, permissive, missing_config, oversized, aliased):
            self.assertIn(str(path_value), skipped)
        self.assertIn("rclone_config outside documented", skipped)
        self.assertIn("destination configuration outside documented", skipped)
        with tarfile.open(path) as archive:
            for path_value in (missing, linked, permissive, victim, oversized, aliased):
                self.assertNotIn("files" + str(path_value), archive.getnames())

    def test_kit_never_follows_a_credential_parent_symlink(self):
        config = self.top / "host-settings"
        config.mkdir()
        self.offsite_root.mkdir(mode=0o700)
        outside = self.top / "outside"
        outside.mkdir(mode=0o700)
        victim = outside / "onedrive.conf"
        victim.write_text("synthetic outside")
        victim.chmod(0o600)
        credentials = self.offsite_root / "rclone-configs"
        credentials.symlink_to(outside, target_is_directory=True)
        destination = config / "offsite.json"
        path = credentials / "onedrive.conf"
        destination.write_text(json.dumps({"version": 1, "rclone_config": str(path)}))
        kit_path = self.collect()
        self.assertIn(str(path), "\n".join(server_kit.read_kit(kit_path)["skipped"]))
        with tarfile.open(kit_path) as archive:
            self.assertNotIn("files" + str(path), archive.getnames())
            self.assertNotIn("files" + str(victim), archive.getnames())

    def test_linked_host_settings_are_reported_without_following_the_link(self):
        outside = self.top / "elsewhere"
        outside.mkdir()
        (outside / "unrelated").write_text("outside host settings")
        config = self.top / "host-settings"
        config.symlink_to(outside, target_is_directory=True)
        path = self.collect()
        self.assertIn(str(config), "\n".join(server_kit.read_kit(path)["skipped"]))
        with tarfile.open(path) as archive:
            self.assertFalse(any(n.endswith("/unrelated") for n in archive.getnames()))

    def test_saves_the_set_up_and_names_what_it_leaves_out(self):
        path = self.collect()
        kit = server_kit.read_kit(path)
        self.assertEqual({Path(p).name for p in kit["saved"]}, {"merge-gate.pem", "firecontroller-restore-proof.service", "60.conf", "auth.json", "instance"})
        skipped = "\n".join(kit["skipped"])
        for expected in ("releases: folder skipped", "big: 1 MB file skipped", "clusterissuers.cert-manager.io: not on this server"):
            self.assertIn(expected, skipped)
        with tarfile.open(path) as archive:
            items = json.load(archive.extractfile("kubernetes/objects.json"))["items"]
            self.assertEqual([i.get("type") for i in items if i["kind"] == "Secret"], ["Opaque"])
            self.assertFalse([n for n in archive.getnames() if "firecontroller.sqlite" in n])

    def test_directory_symlinks_are_saved_without_traversing_their_targets(self):
        operator = self.root / "operator-hosted-v1"
        outside = self.top / "outside"
        outside.mkdir()
        (outside / "not-in-kit").write_text("outside configuration")
        linked = operator / "config-link"
        skipped_link = operator / "cache"
        file_link = operator / "file-link"
        dangling_link = operator / "dangling-link"
        linked.symlink_to(outside, target_is_directory=True)
        skipped_link.symlink_to(outside, target_is_directory=True)
        file_link.symlink_to("merge-gate.pem")
        dangling_link.symlink_to("missing")
        path = self.collect()
        kit = server_kit.read_kit(path)
        for link in (linked, file_link, dangling_link):
            self.assertIn(str(link), kit["saved"])
        self.assertNotIn(str(skipped_link), kit["saved"])
        self.assertIn(str(skipped_link) + ": folder skipped", kit["skipped"])
        with tarfile.open(path) as archive:
            for link in (linked, file_link, dangling_link):
                member = archive.getmember("files" + str(link))
                self.assertTrue(member.issym())
                self.assertEqual(member.linkname, os.readlink(link))
            self.assertNotIn("files" + str(skipped_link), archive.getnames())
            self.assertFalse(any("not-in-kit" in name for name in archive.getnames()))

    def test_linked_operator_and_mounted_folders_report_unsaved_targets(self):
        outside = self.top / "outside"
        outside.mkdir()
        (outside / "not-in-kit").write_text("synthetic private target")
        operator = self.root / "operator-linked"
        mounted = self.top / "mounted-link"
        for link in (operator, mounted):
            link.symlink_to(outside, target_is_directory=True)
        kubectl = Path(self.settings["kubectl"][0])
        kubectl.write_text(FAKE_KUBECTL % (sys.executable, [str(self.login), str(mounted)]))

        path = self.collect()
        kit = server_kit.read_kit(path)
        for link in (operator, mounted):
            self.assertTrue(any(line.startswith(str(link) + ":") and "target contents not saved" in line
                                for line in kit["skipped"]), kit["skipped"])
        with tarfile.open(path) as archive:
            self.assertNotIn("files" + str(operator), archive.getnames())
            self.assertTrue(archive.getmember("files" + str(mounted)).issym())
            self.assertFalse(any("not-in-kit" in name for name in archive.getnames()))

    def test_regular_file_read_failure_or_shrink_leaves_a_valid_kit(self):
        class FailedRead:
            def __init__(self, stream):
                self.stream = stream

            def __getattr__(self, name):
                return getattr(self.stream, name)

            def __enter__(self):
                return self

            def __exit__(self, *args):
                self.stream.close()

            def read(self, *args):
                raise OSError(errno.EIO, "synthetic read failure")

        original_open = tarfile.bltn_open
        original_fdopen = os.fdopen
        victim = self.root / "operator-hosted-v1/early-settings"
        for kind in ("shrink", "read-error"):
            with self.subTest(kind=kind):
                victim.write_bytes(b"x" * 8192)
                victim_info = victim.stat()

                def interfere(stream):
                    if kind == "shrink":
                        victim.write_bytes(b"x")
                        return stream
                    return FailedRead(stream)

                # Inject the same failure into the old path-based tar copy and
                # the descriptor-based capture. Only the new collector can
                # report it before writing the member header.
                def open_file(name, *args, **kwargs):
                    stream = original_open(name, *args, **kwargs)
                    return interfere(stream) if str(name) == str(victim) else stream

                def open_descriptor(fd, *args, **kwargs):
                    stream = original_fdopen(fd, *args, **kwargs)
                    return interfere(stream) if os.path.samestat(os.fstat(fd), victim_info) else stream

                with patch("tarfile.bltn_open", open_file), patch("os.fdopen", open_descriptor):
                    path = self.collect()
                kit = server_kit.read_kit(path)
                self.assertTrue(any(line.startswith(str(victim) + ": unreadable") for line in kit["skipped"]))
                self.assertNotIn(str(victim), kit["saved"])
                with tarfile.open(path) as archive:
                    self.assertNotIn("files" + str(victim), archive.getnames())
                    self.assertEqual(archive.extractfile("files" + str(self.login / "auth.json")).read(), b"login")
                    self.assertEqual(archive.extractfile("files" + str(self.top / "instance")).read(), b"instance_1")

    def test_regular_member_never_follows_a_link_substituted_at_open(self):
        victim = self.root / "operator-hosted-v1/early-settings"
        victim.write_bytes(b"inside")
        outside = self.top / "outside-secret"
        outside.write_bytes(b"beyond")
        original_open = tarfile.bltn_open
        original_os_open = os.open

        def replace():
            victim.unlink()
            victim.symlink_to(outside)

        def open_file(name, *args, **kwargs):
            if str(name) == str(victim):
                replace()
            return original_open(name, *args, **kwargs)

        def open_descriptor(name, *args, **kwargs):
            parent = kwargs.get("dir_fd")
            if (str(name) == str(victim) or
                    (str(name) == victim.name and parent is not None
                     and os.path.samestat(os.fstat(parent), victim.parent.stat()))):
                replace()
            return original_os_open(name, *args, **kwargs)

        with patch("tarfile.bltn_open", open_file), patch("os.open", open_descriptor):
            path = self.collect()
        kit = server_kit.read_kit(path)
        self.assertNotIn(str(victim), kit["saved"])
        self.assertTrue(any(line.startswith(str(victim) + ": unreadable") for line in kit["skipped"]))
        with tarfile.open(path) as archive:
            self.assertNotIn("files" + str(victim), archive.getnames())
            self.assertNotIn("files" + str(outside), archive.getnames())
            self.assertEqual(archive.extractfile("files" + str(self.top / "instance")).read(), b"instance_1")

    def test_regular_member_preserves_metadata_and_hardlinks(self):
        original = self.root / "operator-hosted-v1/a-settings"
        original.write_bytes(b"synthetic configuration")
        original.chmod(0o640)
        os.utime(original, (1700000000, 1700000000))
        linked = original.with_name("b-hardlink")
        os.link(original, linked)
        with tarfile.open(self.collect()) as archive:
            member = archive.getmember("files" + str(original))
            self.assertEqual((member.mode, member.uid, member.gid, member.mtime),
                             (0o640, original.stat().st_uid, original.stat().st_gid, 1700000000))
            alias = archive.getmember("files" + str(linked))
            self.assertTrue(alias.islnk())
            self.assertEqual(alias.linkname, member.name)
            self.assertEqual(archive.extractfile(alias).read(), original.read_bytes())

    def test_directory_scan_error_is_listed_in_the_kit(self):
        scan = os.scandir

        def deny_login(path):
            if (path == str(self.login) or
                    (isinstance(path, int) and os.path.samestat(os.fstat(path), self.login.stat()))):
                raise PermissionError(13, "Permission denied", str(self.login))
            return scan(path)

        with patch("os.scandir", deny_login):
            kit = server_kit.read_kit(self.collect())
        self.assertIn(str(self.login) + ": unreadable folder", kit["skipped"])
        self.assertNotIn(str(self.login / "auth.json"), kit["saved"])
        self.assertIn(str(self.root / "operator-hosted-v1/merge-gate.pem"), kit["saved"])

    def run_main(self, *, truncate=False):
        ssh = self.top / "bin/ssh"
        ssh.parent.mkdir()
        # Keep the transmitted program and its serialized settings, but
        # never give a local collector the real host's default paths.
        host_config = self.top / "host-settings"
        host_config.mkdir()
        self.offsite_root.mkdir(mode=0o700)
        credential = self.offsite_root / "rclone.conf"
        credential.write_text("fixture")
        credential.chmod(0o600)
        (host_config / "offsite.json").write_text(json.dumps({"version": 1, "rclone_config": str(credential)}))
        roots = (self.units, host_config, self.offsite_root)
        arguments = ", ".join(f"Path({str(path)!r})" for path in roots)
        ssh.write_text(f"""#!{sys.executable} -I
import subprocess, sys
program = sys.stdin.buffer.read()
suffix = b", sys.stdout.buffer)\\n"
if not program.endswith(suffix):
    sys.exit("unexpected remote collector invocation")
program = program[:-len(suffix)] + b", sys.stdout.buffer, " + {arguments.encode()!r} + b")\\n"
result = subprocess.run([sys.executable, "-I", "-"], input=program, stdout=subprocess.PIPE, check=True)
sys.stdout.buffer.write(result.stdout[:200] if {truncate} else result.stdout)
""")
        ssh.chmod(0o700)
        config = self.top / "deploy.json"
        config.write_text(json.dumps({**self.settings, "host": "root@server", "url": "https://example.com"}))
        old = os.environ["PATH"]
        self.addCleanup(os.environ.__setitem__, "PATH", old)
        os.environ["PATH"] = str(ssh.parent) + os.pathsep + old
        out = io.StringIO()
        with redirect_stdout(out), redirect_stderr(out):
            code = server_kit.main(["--settings", str(config), "--output-dir", str(self.top / "kits")])
        return code, out.getvalue(), list((self.top / "kits").iterdir())

    def test_the_program_sent_over_ssh_runs_and_the_kit_is_private(self):
        code, out, kits = self.run_main()
        self.assertEqual(code, 0, out)
        self.assertEqual(len(kits), 1)
        self.assertEqual(stat.S_IMODE(kits[0].stat().st_mode), 0o600)
        self.assertIn("merge-gate.pem", " ".join(server_kit.read_kit(kits[0])["saved"]))
        with tarfile.open(kits[0]) as archive:
            names = archive.getnames()
            for path in (self.units / "firecontroller-restore-proof.service",
                         self.top / "host-settings/offsite.json", self.offsite_root / "rclone.conf"):
                self.assertIn("files" + str(path), names)
            for name in names:
                if name.startswith("files/"):
                    self.assertTrue(Path(name[len("files"):]).is_relative_to(self.top), name)

    def test_a_kit_cut_short_is_not_kept(self):
        code, out, kits = self.run_main(truncate=True)
        self.assertEqual((code, kits), (1, []), out)
        self.assertIn("No kit was saved", out)


if __name__ == "__main__":
    unittest.main()
