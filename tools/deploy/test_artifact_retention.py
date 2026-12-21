from contextlib import nullcontext
import errno
import io
import hashlib
import fcntl
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from artifact_test_fixtures import captured_report, temporary_root

UNFILTERED_PROC_MOUNT = b"1 0 0:1 / /proc rw - proc proc rw\n"

spec = importlib.util.spec_from_file_location("retention", Path(__file__).with_name("artifact_retention.py"))
r = importlib.util.module_from_spec(spec)
spec.loader.exec_module(r)


def fixture_attestation(receipt, manifest, lease):
    # Builds synthetic receipt fixtures only. Real operators must take the
    # digest from the separate exit-zero producer output.
    witness = r.receipt_witness_path(receipt)
    return r.publication_attestation(receipt, receipt.read_bytes(), receipt.stat(),
                                    witness.read_bytes(), witness.stat(),
                                    hashlib.sha256(manifest.read_bytes()).hexdigest(), lease.stat())


class RetentionReportFailureTests(unittest.TestCase):
    def test_undelivered_report_uses_only_stderr_and_does_not_retry(self):
        args = ["collector", "--root", "/synthetic/work", "--manifest", "/synthetic/enrollment",
                "--lock-file", "/synthetic/lease", "--current-revision", "current",
                "--verified-rollback-revision", "rollback"]
        for apply, stderr_state in ((False, "ready"), (True, "ready"),
                                    (True, "closed"), (True, "missing")):
            with self.subTest(apply=apply, stderr=stderr_state):
                stdout = io.StringIO()
                stderr = io.StringIO() if stderr_state == "ready" else (
                    Mock(write=Mock(side_effect=OSError("private stderr error")))
                    if stderr_state == "closed" else None)
                result = {"files": [], "removal_failed": False}
                with (patch.object(r.sys, "argv", args + (["--apply"] if apply else [])),
                      patch.object(r.sys, "stdout", stdout), patch.object(r.sys, "stderr", stderr),
                      patch.object(r, "require_entrypoint_stdio"),
                      patch.object(r, "open_lease", return_value=nullcontext("mock lease")),
                      patch.object(r.fcntl, "flock"),
                      patch.object(r, "collect_locked", return_value=result) as collect,
                      patch.object(r, "write_report", side_effect=OSError("private report error")) as report,
                      self.assertRaises(SystemExit) as stopped):
                    r.main()
                self.assertEqual(stopped.exception.code, 1)
                self.assertEqual(stdout.getvalue(), "")
                collect.assert_called_once()
                report.assert_called_once_with(result)
                if stderr_state == "ready":
                    message = stderr.getvalue()
                    self.assertIn("could not deliver its JSON report", message)
                    self.assertEqual("Inspect the original enrollment" in message, apply)
                    self.assertNotIn("private", message)
                    self.assertEqual(len(message.splitlines()), 1)
                elif stderr_state == "closed":
                    stderr.write.assert_called_once()


class LeaseValidationCleanupTests(unittest.TestCase):
    def test_open_lease_cleans_up_failed_validation_and_preserves_original(self):
        import stat
        from types import SimpleNamespace
        from unittest.mock import Mock, patch

        info = SimpleNamespace(st_mode=stat.S_IFREG | 0o600, st_uid=42, st_dev=1, st_ino=2)
        for original in (OSError("validation refused"), KeyboardInterrupt()):
            for close_error in (None, OSError("close failed")):
                with self.subTest(original=type(original), close_error=close_error):
                    path = Mock()
                    path.resolve.return_value = path
                    path.lstat.return_value = info
                    lease = Mock()
                    lease.close.side_effect = close_error
                    fake_os = Mock(O_RDWR=os.O_RDWR, O_NOFOLLOW=os.O_NOFOLLOW, O_NONBLOCK=os.O_NONBLOCK)
                    fake_os.geteuid.return_value = 42
                    fake_os.open.return_value = 7
                    fake_os.fdopen.return_value = lease
                    with (patch.object(r, "Path", return_value=path),
                          patch.object(r, "os", fake_os),
                          patch.object(r, "validate_lease", side_effect=original),
                          self.assertRaises(type(original)) as raised):
                        r.open_lease("/fake/lease")
                    self.assertIs(raised.exception, original)
                    lease.close.assert_called_once_with()
                    fake_os.close.assert_not_called()


class RetentionTests(unittest.TestCase):
    def setUp(self):
        self.root = temporary_root(self)
        (self.root / "old").write_bytes(b"reproducible")
        (self.root / "safe").write_bytes(b"reproducible")
        self.entry = dict(path="old", recovery_path="safe", revision="3" * 40,
                          sha256=hashlib.sha256(b"reproducible").hexdigest(),
                          kind="build", terminal=True, expires_at=10)

    def test_lease_rehomes_low_descriptor_without_reopening(self):
        from unittest.mock import patch

        path = self.root / "private.lease"
        path.touch(mode=0o600)
        original = os.open(path, os.O_RDWR)
        self.addCleanup(os.close, original)
        native_fcntl = fcntl.fcntl
        with (patch.object(r.os, "open", return_value=0) as open_file,
              patch.object(r.os, "close") as close_low,
              patch.object(r.fcntl, "fcntl", side_effect=lambda fd, op, minimum:
                           native_fcntl(original, op, minimum)) as duplicate,
              r.open_lease(path) as lease):
            self.assertGreaterEqual(lease.fileno(), 3)
            self.assertTrue(os.path.samestat(os.fstat(original), os.fstat(lease.fileno())))
        self.assertEqual(open_file.call_count, 1)
        duplicate.assert_called_once_with(0, fcntl.F_DUPFD_CLOEXEC, 3)
        close_low.assert_called_once_with(0)

    def test_digest_releases_raw_descriptor_when_verification_refuses(self):
        from unittest.mock import patch

        path = self.root / "old"
        expected = path.stat()
        with (patch.object(r.os, "open", return_value=123),
              patch.object(r.os, "fstat", return_value=self.root.stat()),
              patch.object(r.os, "close") as close_raw,
              self.assertRaisesRegex(r.Refuse, "regular file")):
            r.digest(path, expected)
        close_raw.assert_called_once_with(123)

    def run_gc(self, **kwargs):
        return r.run(self.root, {"version": 1, "artifacts": [self.entry]},
                     "1" * 40, "2" * 40, kwargs.pop("references", []), now=20, **kwargs)

    def test_dry_run_preserves_both_copies(self):
        self.assertEqual(self.run_gc()["files"][0]["state"], "eligible")
        self.assertTrue((self.root / "old").exists())
        self.assertTrue((self.root / "safe").exists())

    def test_dry_run_rechecks_source_path_after_recovery_digest(self):
        from unittest.mock import patch

        source = self.root / "old"
        native_lstat, native_digest = Path.lstat, r.digest
        for replacement in ("different_inode", "missing"):
            with self.subTest(replacement=replacement):
                recovery_hashed = False

                def digest(path, *args, **kwargs):
                    nonlocal recovery_hashed
                    result = native_digest(path, *args, **kwargs)
                    recovery_hashed |= path == self.root / "safe"
                    return result

                def lstat(path):
                    if path == source and recovery_hashed:
                        if replacement == "missing":
                            raise FileNotFoundError(path)
                        return native_lstat(self.root / "safe")
                    return native_lstat(path)

                with patch.object(r, "digest", digest), patch.object(Path, "lstat", lstat):
                    row = self.run_gc()["files"][0]
                self.assertTrue(recovery_hashed)
                self.assertEqual(row["state"], "retained")
                self.assertEqual(row["reason"], "changed_during_verification")
                self.assertTrue(source.exists())

    def test_apply_removes_only_verified_duplicate_and_replays(self):
        self.assertEqual(self.run_gc(apply=True)["files"][0]["state"], "removed")
        self.assertEqual((self.root / "safe").read_bytes(), b"reproducible")
        self.assertEqual(self.run_gc(apply=True)["files"][0]["reason"], "already_absent")

    def test_apply_syncs_verified_recovery_and_directory_before_deletion(self):
        from unittest.mock import patch
        outer = self.root / "backups"
        recovery = outer / "recovery"
        recovery.mkdir(parents=True)
        safe = recovery / "safe"
        (self.root / "safe").rename(safe)
        self.entry["recovery_path"] = "backups/recovery/safe"
        source = self.root / "old"
        events = []
        fsync, unlink = os.fsync, Path.unlink

        def remember_sync(fd):
            fsync(fd)
            info = os.fstat(fd)
            events.append(("sync", info.st_dev, info.st_ino))

        def remember_unlink(path):
            events.append(("unlink", path))
            unlink(path)

        with patch.object(r.os, "fsync", side_effect=remember_sync), \
                patch.object(Path, "unlink", remember_unlink):
            self.assertEqual(self.run_gc()["files"][0]["state"], "eligible")
            self.assertEqual(events, [])
            self.assertEqual(self.run_gc(apply=True)["files"][0]["state"], "removed")
        required = [
            ("sync", safe.stat().st_dev, safe.stat().st_ino),
            ("sync", recovery.stat().st_dev, recovery.stat().st_ino),
            ("sync", outer.stat().st_dev, outer.stat().st_ino),
            ("sync", self.root.stat().st_dev, self.root.stat().st_ino),
        ]
        unlink_index = events.index(("unlink", source))
        for barrier in required:
            self.assertIn(barrier, events[:unlink_index])
        self.assertEqual(safe.read_bytes(), b"reproducible")

    def test_apply_does_not_credit_unlink_if_source_parent_sync_fails(self):
        root = Path("/fixture")
        first, second = root / "first", root / "second"
        safe_first, safe_second = root / "safe-first", root / "safe-second"
        properties = dict(st_dev=1, st_mode=0o100600, st_size=1, st_mtime_ns=2,
                          st_ctime_ns=3, st_nlink=1, st_blocks=1)
        paths = {path.name: (path, SimpleNamespace(st_ino=i, **properties))
                 for i, path in enumerate((first, second, safe_first, safe_second), 1)}
        parent_info = SimpleNamespace(st_dev=1, st_ino=42)
        rows = [dict(path=source.name, recovery_path=safe.name, kind="build",
                     terminal=True, expires_at=0, sha256="digest")
                for source, safe in ((first, safe_first), (second, safe_second))]
        for failed in (False, True):
            events = []
            def sync(fd):
                events.append(("sync", fd))
                if failed:
                    raise OSError(errno.EIO, "fixture")
            def lookup(path):
                return parent_info if path == root else paths[path.name][1]
            with (self.subTest(failed=failed),
                  patch.object(Path, "is_dir", return_value=True),
                  patch.object(Path, "resolve", return_value=root),
                  patch.object(Path, "lstat", lookup),
                  patch.object(Path, "unlink", lambda path: events.append(("unlink", path))),
                  patch.object(r, "regular", side_effect=lambda _, name: paths[name]),
                  patch.object(r, "validated_entries", return_value=rows),
                  patch.object(r, "digest", side_effect=lambda _, info, **_kw: ("digest", info)),
                  patch.object(r.os, "open", return_value=17) as opened,
                  patch.object(r.os, "fstat", return_value=parent_info),
                  patch.object(r.os, "close") as closed,
                  patch.object(r.os, "fsync", side_effect=sync),
                  patch.object(r.os, "statvfs", return_value=SimpleNamespace(f_bavail=9, f_frsize=512))):
                result = r.run(root, {}, "1" * 40, "2" * 40, [], now=20, apply=True)
            flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
            self.assertTrue(all(call.args == (root, flags) for call in opened.call_args_list))
            self.assertEqual(closed.call_count, 1 if failed else 2)
            self.assertEqual(events, [("unlink", first), ("sync", 17)] +
                             ([] if failed else [("unlink", second), ("sync", 17)]))
            self.assertEqual(result["removed_attributed_allocated_bytes"], 0 if failed else 1024)
            if failed:
                self.assertTrue(result["removal_failed"])
                self.assertEqual(result["files"], [
                    dict(path="first", state="failed", reason="unlinked_removal_durability_unconfirmed"),
                    dict(path="second", state="retained", reason="not_attempted_after_failure"),
                ])
            else:
                self.assertEqual([row["state"] for row in result["files"]], ["removed", "removed"])

    def test_recovery_sync_failure_for_later_pair_removes_nothing(self):
        from unittest.mock import patch
        later = self.root / "later"
        later.write_bytes(b"reproducible")
        outer = self.root / "new"
        recovery = outer / "separate"
        recovery.mkdir(parents=True)
        safe = recovery / "recovery"
        safe.write_bytes(b"reproducible")
        rows = [self.entry, dict(self.entry, path="later", recovery_path="new/separate/recovery")]
        fsync = os.fsync
        for failing in (safe, recovery, outer):
            with self.subTest(failing=failing):
                target = failing.stat()
                def fail_sync(fd):
                    if os.path.samestat(os.fstat(fd), target):
                        raise OSError("fixture sync failure")
                    fsync(fd)
                with patch.object(r.os, "fsync", side_effect=fail_sync), \
                        self.assertRaisesRegex(r.Refuse, "cannot verify durable recovery copy"):
                    r.run(self.root, {"version": 1, "artifacts": rows},
                          "1" * 40, "2" * 40, [], now=20, apply=True)
                for name in ("old", "safe", "later", "new/separate/recovery"):
                    self.assertEqual((self.root / name).read_bytes(), b"reproducible")

    def test_apply_reports_partial_removal_and_stops(self):
        from unittest.mock import patch

        rows = [self.entry]
        for name in ("later", "untouched"):
            (self.root / name).write_bytes(b"reproducible")
            rows.append(dict(self.entry, path=name))
        old = self.root / "old"
        allocated = old.stat().st_blocks * 512
        unlink = Path.unlink

        def unlink_selected(path):
            if path.name == "later":
                raise PermissionError("filesystem refused")
            return unlink(path)

        with patch.object(Path, "unlink", unlink_selected):
            result = r.run(self.root, {"version": 1, "artifacts": rows},
                           "1" * 40, "2" * 40, [], now=20, apply=True)
        self.assertFalse(old.exists())
        self.assertTrue((self.root / "later").exists())
        self.assertTrue((self.root / "untouched").exists())
        self.assertTrue(result["removal_failed"])
        self.assertEqual(result["removed_attributed_allocated_bytes"], allocated)
        self.assertEqual([row["state"] for row in result["files"]], ["removed", "failed", "retained"])
        self.assertEqual(result["files"][1]["reason"], "removal_failed")
        self.assertEqual(result["files"][2]["reason"], "not_attempted_after_failure")

        lease = self.root / "lease"
        lease.touch(mode=0o600)
        args = ["retention", "--root", str(self.root), "--manifest", str(self.root / "manifest"),
                "--lock-file", str(lease), "--current-revision", "1" * 40,
                "--verified-rollback-revision", "2" * 40, "--apply"]
        with captured_report() as output, \
                patch.object(sys, "argv", args), patch.object(r, "collect_locked", return_value=result):
            with self.assertRaises(SystemExit) as stopped:
                r.main()
            output.seek(0)
            self.assertEqual(json.load(output), result)
        self.assertEqual(stopped.exception.code, 1)

    def test_apply_cli_reports_dispositions_when_headroom_unavailable(self):
        from unittest.mock import patch

        rows = [self.entry]
        for name in ("later", "untouched"):
            (self.root / name).write_bytes(b"reproducible")
            rows.append(dict(self.entry, path=name))
        old = self.root / "old"
        allocated = old.stat().st_blocks * 512
        manifest = self.root / "manifest.json"
        receipt = self.root / "receipt.json"
        lease = self.root / "operator.lock"
        lease.touch(mode=0o600)
        inode = lease.stat()
        raw = json.dumps({"version": 1, "artifacts": rows, "workflow_receipt": receipt.name}).encode()
        manifest.write_bytes(raw)
        receipt.write_text(json.dumps({
            "state": "terminal", "manifest_sha256": hashlib.sha256(raw).hexdigest(),
            "root": str(self.root), "lock_identity": [inode.st_dev, inode.st_ino],
            "identity_version": 1,
            "artifact_identities": [r.artifact_identity((self.root / row["path"]).stat()) for row in rows],
        }))
        receipt.chmod(0o600)
        witness = r.receipt_witness_path(receipt)
        witness.write_text(json.dumps(r.receipt_witness(receipt.read_bytes(), receipt.stat())))
        witness.chmod(0o600)
        args = ["retention", "--root", str(self.root), "--manifest", str(manifest),
                "--lock-file", str(lease), "--current-revision", "1" * 40,
                "--verified-rollback-revision", "2" * 40, "--apply",
                "--publication-attestation", fixture_attestation(receipt, manifest, lease)]
        unlink = Path.unlink

        def unlink_selected(path):
            if path.name == "later":
                raise PermissionError("fixture unlink refused")
            return unlink(path)

        with captured_report() as output, \
                patch.object(sys, "argv", args), patch.object(r, "active_paths", return_value=[]), \
                patch.object(Path, "unlink", unlink_selected), \
                patch.object(r.os, "statvfs", side_effect=OSError("fixture measurement unavailable")):
            with self.assertRaises(SystemExit) as stopped:
                r.main()
            output.seek(0)
            result = json.load(output)
        self.assertEqual(stopped.exception.code, 1)
        self.assertTrue(result["headroom_unavailable"])
        self.assertTrue(result["removal_failed"])
        self.assertNotIn("free_bytes", result)
        self.assertNotIn("headroom_alert", result)
        self.assertEqual(result["removed_attributed_allocated_bytes"], allocated)
        self.assertEqual(result["files"], [
            {"path": "old", "state": "removed"},
            {"path": "later", "state": "failed", "reason": "removal_failed"},
            {"path": "untouched", "state": "retained", "reason": "not_attempted_after_failure"},
        ])
        self.assertFalse(old.exists())
        for name in ("later", "untouched", "safe"):
            self.assertEqual((self.root / name).read_bytes(), b"reproducible")

    def test_headroom_error_alone_exits_nonzero(self):
        from unittest.mock import patch

        lease = self.root / "lease"
        lease.touch(mode=0o600)
        args = ["retention", "--root", str(self.root), "--manifest", str(self.root / "manifest"),
                "--lock-file", str(lease), "--current-revision", "1" * 40,
                "--verified-rollback-revision", "2" * 40, "--apply"]
        with patch.object(r.os, "statvfs", side_effect=OSError("measurement unavailable")):
            with self.assertRaisesRegex(OSError, "measurement unavailable"):
                self.run_gc()  # Read-only schedule still sees the normal refusal.
            actual = self.run_gc(apply=True)
        self.assertEqual(actual["files"], [{"path": "old", "state": "removed"}])
        self.assertTrue(actual["headroom_unavailable"])
        self.assertNotIn("removal_failed", actual)
        with captured_report() as output, \
                patch.object(sys, "argv", args), patch.object(r, "collect_locked", return_value=actual):
            with self.assertRaises(SystemExit) as stopped:
                r.main()
            output.seek(0)
            self.assertEqual(json.load(output), actual)
        self.assertEqual(stopped.exception.code, 1)

    def test_current_and_rollback_preserved(self):
        for revision in ("1" * 40, "2" * 40):
            self.entry["revision"] = revision
            self.assertEqual(self.run_gc(apply=True)["files"][0]["reason"], "current_or_rollback")
        self.assertTrue((self.root / "old").exists())

    def test_reference_index_once_preserves_path_and_inode_matches(self):
        same = (self.root / "old").stat()
        class Inventory:
            calls = 0
            file_ids = [(same.st_dev, same.st_ino)]

            def __iter__(self):
                self.calls += 1
                return iter(("/", "/fixture/project/", "/fixture/exact"))

        inventory = Inventory()
        index = r.ReferenceIndex(inventory)
        self.assertTrue(index.contains(Path("/fixture/project/deeper/child")))
        self.assertTrue(index.contains(Path("/fixture/exact")))
        self.assertFalse(index.contains(Path("/fixture/project-other/child")))
        self.assertFalse(index.contains(Path("/fixture/unrelated")))
        self.assertTrue(index.contains(Path("/fixture/unrelated"), same))
        self.assertEqual(inventory.calls, 1)

    def test_active_parent_or_file_preserved(self):
        for path in (self.root, self.root / "old"):
            self.assertEqual(self.run_gc(apply=True, references=[str(path)])["files"][0]["reason"], "active_reference")

    def test_unknown_live_or_unexpired_preserved(self):
        for key, value in (("kind", "backup"), ("terminal", False), ("expires_at", 21)):
            old = self.entry[key]
            self.entry[key] = value
            self.assertEqual(self.run_gc(apply=True)["files"][0]["state"], "retained")
            self.entry[key] = old

    def test_changed_recovery_refuses_before_delete(self):
        (self.root / "safe").write_text("different")
        with self.assertRaisesRegex(r.Refuse, "equivalent-copy hash verification failed"):
            self.run_gc(apply=True)
        self.assertTrue((self.root / "old").exists())

    def test_symlink_refused_independently_of_recovery_alias(self):
        distinct_source = self.root / "distinct-source"
        distinct_source.write_bytes(b"reproducible")
        self.entry["path"] = distinct_source.name
        self.assertEqual(self.run_gc()["files"][0]["state"], "eligible")

        link = self.root / "link"
        link.symlink_to(distinct_source)
        self.entry["path"] = link.name
        with self.assertRaisesRegex(r.Refuse, "symlink artifact path"):
            self.run_gc(apply=True)
        self.assertTrue(link.is_symlink())
        self.assertEqual(distinct_source.read_bytes(), b"reproducible")
        self.assertEqual((self.root / "safe").read_bytes(), b"reproducible")

    def test_traversal_refused(self):
        for value in ("../outside", "/tmp/outside"):
            self.entry["path"] = value
            with self.assertRaisesRegex(r.Refuse, "non-canonical relative artifact path"):
                self.run_gc(apply=True)

    def test_recovery_cannot_be_deletion_candidate(self):
        self.entry["recovery_path"] = "old"
        with self.assertRaisesRegex(r.Refuse, "recovery copies overlap deletion candidates"):
            self.run_gc(apply=True)

    def test_budget_and_low_headroom_alert(self):
        result = self.run_gc(apply=True, max_verify_bytes=1, min_free_bytes=10**18)
        self.assertEqual(result["files"][0]["reason"], "pair_exceeds_verification_budget")
        self.assertTrue(result["headroom_alert"])
        self.assertEqual(result["verified_bytes"], 0)

    def test_growth_while_hashing_never_reads_beyond_selected_pair_budget(self):
        from unittest.mock import patch

        original = os.read
        for name in ("old", "safe"):
            with self.subTest(growing=name):
                target = self.root / name
                identity = target.stat()
                reads = []
                grown = False

                def grow_while_reading(fd, count):
                    nonlocal grown
                    if os.path.samestat(os.fstat(fd), identity) and not grown:
                        with target.open("ab") as stream:
                            stream.write(b"x" * 131072)
                        grown = True
                    block = original(fd, count)
                    reads.append(len(block))
                    return block

                try:
                    with patch.object(r.os, "read", side_effect=grow_while_reading), \
                            self.assertRaisesRegex(r.Refuse, "changed during verification"):
                        self.run_gc(max_verify_bytes=2 * identity.st_size)
                    self.assertTrue(grown)
                    self.assertEqual(reads, [identity.st_size] * (1 if name == "old" else 2))
                    self.assertTrue((self.root / "old").exists())
                finally:
                    target.write_bytes(b"reproducible")

    def test_shrinking_below_selected_size_is_refused_without_removal(self):
        from unittest.mock import patch

        target = self.root / "safe"
        identity = target.stat()
        original = os.read

        def shrink_while_reading(fd, count):
            if os.path.samestat(os.fstat(fd), identity):
                target.write_bytes(b"")
            return original(fd, count)

        with patch.object(r.os, "read", side_effect=shrink_while_reading), \
                self.assertRaisesRegex(r.Refuse, "shortened during verification"):
            self.run_gc()
        self.assertTrue((self.root / "old").exists())

    def test_descriptor_alias_outside_enrollment_protects_exact_file_identity(self):
        from unittest.mock import patch

        with tempfile.TemporaryDirectory() as outside:
            outside = Path(outside)
            alias = outside / "alias"
            enrolled = self.root / "old"
            os.link(enrolled, alias)
            proc = outside / "123"
            thread_fd = proc / "task/123/fd"
            thread_fd.mkdir(parents=True)
            (proc / "map_files").mkdir()
            (thread_fd / "3").symlink_to(alias)
            original = Path.iterdir

            def directories(path):
                return iter([proc]) if path == Path("/proc") else original(path)

            with patch.object(Path, "iterdir", directories), patch.object(
                    Path, "read_bytes", return_value=UNFILTERED_PROC_MOUNT):
                refs = r.active_paths(self.root)
            self.assertNotIn(str(enrolled), refs)
            self.assertIn(str(alias), refs)
            result = self.run_gc(references=refs)
            self.assertEqual(result["files"][0]["reason"], "active_reference")
            self.assertEqual(result["verified_bytes"], 0)

    def test_mapping_path_alias_uses_kernel_identity_if_map_file_stat_is_denied(self):
        from unittest.mock import patch

        with tempfile.TemporaryDirectory() as outside:
            outside = Path(outside)
            alias = outside / "ambiguous name"
            enrolled = self.root / "old"
            os.link(enrolled, alias)
            info = enrolled.stat()
            proc = outside / "123"
            (proc / "task").mkdir(parents=True)
            (proc / "map_files").mkdir()
            mapping = proc / "map_files/1-2"
            mapping.symlink_to(alias)
            (proc / "maps").write_bytes(
                f"1-2 r--s 00000000 {os.major(info.st_dev):x}:{os.minor(info.st_dev):x} {info.st_ino} /ambiguous name\n".encode()
            )
            original_iter, original_stat = Path.iterdir, Path.stat

            def directories(path):
                return iter([proc]) if path == Path("/proc") else original_iter(path)

            def stat_map(path, **kwargs):
                if path == mapping:
                    raise PermissionError("fixture map_files stat denied")
                return original_stat(path, **kwargs)

            with patch.object(Path, "iterdir", directories), patch.object(Path, "stat", stat_map), \
                    patch.object(Path, "read_bytes", return_value=UNFILTERED_PROC_MOUNT):
                refs = r.active_paths(self.root)
            self.assertNotIn(str(enrolled), refs)
            self.assertEqual(self.run_gc(references=refs)["files"][0]["reason"], "active_reference")

    def test_pair_fits_full_budget_but_can_wait_for_another_invocation(self):
        source = self.root / "extra"
        source.write_bytes(b"reproducible")
        pair_bytes = 2 * source.stat().st_size
        entries = [self.entry, dict(self.entry, path=source.name)]
        result = r.run(self.root, {"version": 1, "artifacts": entries},
                       "1" * 40, "2" * 40, [], now=20, max_verify_bytes=pair_bytes)
        self.assertEqual(result["files"][0]["state"], "eligible")
        self.assertEqual(result["files"][1]["reason"], "verification_budget")
        self.assertEqual(result["verified_bytes"], pair_bytes)

    def test_manifest_rejects_invalid_expiry_or_digest_before_filesystem_work(self):
        from unittest.mock import patch

        for field, invalid_values in (
            ("expires_at", (10**320, -1, True, float("inf"))),
            ("sha256", (None, 123, ["f" * 64], "F" * 64, "f" * 63)),
        ):
            for invalid in invalid_values:
                with self.subTest(field=field, value=invalid), patch.object(r, "regular") as regular:
                    manifest = {"version": 1, "artifacts": [dict(self.entry, **{field: invalid})]}
                    with self.assertRaisesRegex(r.Refuse, {"expires_at": "finite enrollment expiry",
                                                     "sha256": "valid SHA-256 enrollment digest"}[field]):
                        r.run(self.root, manifest, "1" * 40, "2" * 40, [], now=20)
                    regular.assert_not_called()
        boundary = dict(self.entry, expires_at=r.MAX_EXPIRY_TIMESTAMP)
        self.assertEqual(r.validated_entries({"version": 1, "artifacts": [boundary]}), [boundary])

    def test_aliases_cannot_delete_only_copy(self):
        for alias in ("./old", "old/", "folder//old", "folder/../old"):
            self.entry["recovery_path"] = alias
            with self.assertRaisesRegex(r.Refuse, "non-canonical relative artifact path"):
                self.run_gc(apply=True)
            self.assertTrue((self.root / "old").exists())

    def test_invalid_revision_and_nonfinite_expiry(self):
        for value in (None, "", "xyz", 123, int("1" * 40)):
            self.entry["revision"] = value
            with self.assertRaisesRegex(r.Refuse, "enrollment revision is required"):
                self.run_gc(apply=True)
        self.entry["revision"] = "3" * 40
        self.entry["expires_at"] = float("nan")
        with self.assertRaisesRegex(r.Refuse, "finite enrollment expiry within the Unix timestamp bounds is required"):
            self.run_gc(apply=True)

    def test_cross_entry_recovery_alias_refused(self):
        second = dict(self.entry, path="safe", recovery_path="elsewhere")
        elsewhere = self.root / "elsewhere"
        elsewhere.write_bytes(b"reproducible")
        current, rollback = "1" * 40, "2" * 40
        for row in (self.entry, second):
            single = r.run(self.root, {"version": 1, "artifacts": [row]},
                           current, rollback, [], now=20)
            self.assertEqual(single["files"][0]["state"], "eligible")
        with self.assertRaisesRegex(r.Refuse, "recovery copies overlap deletion candidates"):
            r.run(self.root, {"version": 1, "artifacts": [self.entry, second]},
                  current, rollback, [], now=20, apply=True)
        for name in ("old", "safe", "elsewhere"):
            self.assertEqual((self.root / name).read_bytes(), b"reproducible")

    def test_late_validation_failure_never_partially_deletes(self):
        second = dict(self.entry, path="other", recovery_path="other-safe")
        (self.root / "other").write_bytes(b"reproducible")
        (self.root / "other-safe").write_bytes(b"different bytes")
        with self.assertRaisesRegex(r.Refuse, "equivalent-copy hash verification failed"):
            r.run(self.root, {"version": 1, "artifacts": [self.entry, second]},
                  "1" * 40, "2" * 40, [], now=20, apply=True)
        for source in ("old", "other"):
            self.assertEqual((self.root / source).read_bytes(), b"reproducible")

    def test_held_operator_lock_refuses_apply(self):
        from unittest.mock import patch

        manifest = self.root / "manifest.json"
        lock_path = self.root / "operator.lock"
        args = ["retention", "--root", str(self.root), "--manifest", str(manifest),
                "--lock-file", str(lock_path), "--current-revision", "1" * 40,
                "--verified-rollback-revision", "2" * 40, "--apply"]
        raw = json.dumps({"version": 1, "artifacts": [self.entry],
                          "workflow_receipt": "receipt.json"}).encode()
        manifest.write_bytes(raw)
        lock_path.touch(mode=0o600)
        with lock_path.open("r+") as lock:
            inode = os.fstat(lock.fileno())
            receipt = self.root / "receipt.json"
            receipt.write_text(json.dumps({
                "state": "terminal", "manifest_sha256": hashlib.sha256(raw).hexdigest(),
                "lock_identity": [inode.st_dev, inode.st_ino], "root": str(self.root.resolve()),
                "identity_version": 1, "artifact_identities": [r.artifact_identity((self.root / "old").stat())],
            }))
            receipt.chmod(0o600)
            witness = r.receipt_witness_path(receipt)
            witness.write_text(json.dumps(r.receipt_witness(receipt.read_bytes(), receipt.stat())))
            witness.chmod(0o600)
            args.extend(["--publication-attestation",
                         fixture_attestation(self.root / "receipt.json", manifest, lock_path)])
            # Isolate only ambient process enumeration. The public CLI entry,
            # lock, receipt, manifest and filesystem mutations are real.
            with captured_report() as output, \
                    patch.object(sys, "argv", args), patch.object(r, "active_paths", return_value=[]) as inventory:
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                with self.assertRaises(BlockingIOError) as busy:
                    r.main()
                self.assertIn(busy.exception.errno, {errno.EACCES, errno.EAGAIN})
                inventory.assert_not_called()
                self.assertTrue((self.root / "old").exists())
                fcntl.flock(lock, fcntl.LOCK_UN)
                r.main()
                inventory.assert_called_once_with(self.root)
                output.seek(0)
                self.assertEqual(json.load(output)["files"][0]["state"], "removed")
        self.assertFalse((self.root / "old").exists())
        self.assertEqual((self.root / "safe").read_bytes(), b"reproducible")

    def test_recovery_inode_alias_refused(self):
        (self.root / "safe").unlink()
        os.link(self.root / "old", self.root / "safe")
        with self.assertRaisesRegex(r.Refuse, "recovery copy aliases a deletion candidate"):
            self.run_gc(apply=True)
        self.assertTrue((self.root / "old").exists())

    def test_cross_entry_recovery_inode_alias_refused(self):
        os.link(self.root / "safe", self.root / "second")
        (self.root / "third").write_bytes(b"reproducible")
        second = dict(self.entry, path="second", recovery_path="third")
        with self.assertRaisesRegex(r.Refuse, "recovery copy aliases a deletion candidate"):
            r.run(self.root, {"version": 1, "artifacts": [self.entry, second]},
                  "1" * 40, "2" * 40, [], now=20, apply=True)
        self.assertTrue((self.root / "old").exists())

    def test_current_source_alias_refused(self):
        os.link(self.root / "old", self.root / "current")
        second = dict(self.entry, path="current", revision="1" * 40)
        with self.assertRaisesRegex(r.Refuse, "enrolled sources alias the same file"):
            r.run(self.root, {"version": 1, "artifacts": [self.entry, second]},
                  "1" * 40, "2" * 40, [], now=20, apply=True)
        self.assertTrue((self.root / "old").exists())


class LeaseSafetyTests(unittest.TestCase):
    def setUp(self):
        self.root = temporary_root(self)
        self.lock=self.root/"lease"
        self.lock.touch(mode=0o600)

    def test_valid_lease_and_invalid_file_types_permissions_owner(self):
        from unittest.mock import patch
        with r.open_lease(self.lock) as lease:
            r.validate_lease(lease)
        self.lock.chmod(0o620)
        with self.assertRaisesRegex(r.Refuse, "unsafe existing lease"):r.open_lease(self.lock)
        self.lock.chmod(0o600)
        with patch.object(r.os,"geteuid",return_value=os.geteuid()+1),self.assertRaisesRegex(r.Refuse, "unsafe existing lease"):r.open_lease(self.lock)
        fifo=self.root/"fifo";os.mkfifo(fifo,0o600)
        with self.assertRaisesRegex(r.Refuse, "unsafe existing lease"):r.open_lease(fifo)
        with self.assertRaisesRegex(r.Refuse, "unsafe existing lease"):r.open_lease(self.root)

    def test_symlink_leaf_and_ancestor_refused(self):
        link=self.root/"link";link.symlink_to(self.lock)
        with self.assertRaisesRegex(r.Refuse, "lease must have a canonical absolute path"):r.open_lease(link)
        directory=self.root/"alias";directory.symlink_to(self.root,target_is_directory=True)
        with self.assertRaisesRegex(r.Refuse, "lease must have a canonical absolute path"):r.open_lease(directory/"lease")

    def test_collect_locked_revalidates_lease_before_any_manifest(self):
        from types import SimpleNamespace
        with self.lock.open("r+") as lease:
            self.lock.chmod(0o666)
            with self.assertRaisesRegex(r.Refuse, "lease must be a private operator-owned regular file"):r.collect_locked(SimpleNamespace(),lease)

    def test_manifest_structure_checked_before_receipt_or_artifact_walk(self):
        from types import SimpleNamespace
        from unittest.mock import patch
        manifest = self.root / "manifest.json"
        options = SimpleNamespace(manifest=manifest, root=self.root)
        entry = {"revision": "a" * 40, "expires_at": 1, "sha256": "b" * 64,
                 "path": "output", "recovery_path": "recovery"}
        documents = (
            ([], "invalid enrollment manifest"),
            ({"version": 1, "workflow_receipt": "receipt.json",
              "artifacts": [entry | {"path": f"output-{n}"} for n in range(1025)]},
             "invalid or oversized enrollment manifest"),
            ({"version": 1, "workflow_receipt": "receipt.json",
              "artifacts": [entry | {"path": None}]}, "non-canonical relative artifact path"),
        )
        for document, reason in documents:
            with self.subTest(reason=reason):
                manifest.write_text(json.dumps(document))
                with self.lock.open("r+") as lease, patch.object(r, "regular") as regular:
                    with self.assertRaisesRegex(r.Refuse, reason):
                        r.collect_locked(options, lease)
                regular.assert_not_called()

    def test_bounded_metadata_rejects_directory_and_explicit_size_limit(self):
        with self.assertRaisesRegex(r.Refuse, "unsafe or oversized metadata file"):
            r.bounded_regular_file(self.root, 1024)
        manifest = self.root / "manifest.json"
        manifest.write_bytes(b"{}")
        with self.assertRaisesRegex(r.Refuse, "unsafe or oversized metadata file"):
            r.bounded_regular_file(manifest, 1)
        content, identity = r.bounded_regular_file(manifest, 2)
        self.assertEqual(content, b"{}")
        self.assertEqual(identity.st_ino, manifest.stat().st_ino)

    def test_invalid_lease_stops_all_entrypoints_before_actions(self):
        from unittest.mock import patch
        import artifact_inspect
        import artifact_operation
        import artifact_schedule
        self.lock.chmod(0o666)
        results=self.root/"results";results.mkdir(mode=0o700)
        with patch.object(artifact_operation.subprocess,"Popen") as launch,self.assertRaises(ValueError):
            artifact_operation.execute(self.root,self.lock,["must-not-start"],consumer=True)
        launch.assert_not_called()
        with (
            patch.object(artifact_schedule, "configuration") as read_config,
            patch.object(artifact_schedule, "collect_locked") as collect,
            self.assertRaises(ValueError),
        ):
            artifact_schedule.execute(self.root / "absent-config", self.lock, results)
        read_config.assert_not_called()
        collect.assert_not_called()
        with (
            patch.object(artifact_inspect, "configuration") as read_config,
            patch.object(artifact_inspect, "collect_locked") as collect,
            self.assertRaises(ValueError),
        ):
            artifact_inspect.inspect(self.root / "absent-config", self.lock)
        read_config.assert_not_called()
        collect.assert_not_called()
        argv=["retention","--root",str(self.root),"--manifest",str(self.root/"absent"),"--lock-file",str(self.lock),"--current-revision","a"*40,"--verified-rollback-revision","b"*40,"--apply"]
        with (captured_report(), patch.object(sys, "argv", argv),
              patch.object(r, "collect_locked") as collect,
              self.assertRaisesRegex(r.Refuse, "unsafe existing lease")):
            r.main()
        collect.assert_not_called()
        self.assertEqual(list(results.iterdir()),[])


class MappedReferenceTests(unittest.TestCase):
    def test_reference_index_retains_candidate_through_cwd_identity(self):
        with tempfile.TemporaryDirectory() as directory:
            parent = Path(directory).resolve() / "artifact-parent"
            parent.mkdir()
            info = parent.lstat()
            refs = r.ActivePaths(["/fixture-cwd-alias"], (), [(info.st_dev, info.st_ino)])
            self.assertTrue(r.ReferenceIndex(refs).contains(parent / "candidate"))
            other = r.ActivePaths([], (), [(info.st_dev, info.st_ino + 1)])
            self.assertFalse(r.ReferenceIndex(other).contains(parent / "candidate"))
            with self.assertRaisesRegex(r.Refuse, "ancestor identity"):
                r.ReferenceIndex(refs).contains(parent / "missing" / "candidate")

    def test_closed_descriptor_mapping_remains_a_retention_reference(self):
        # libc mmap, unlike Python mmap, does not keep a duplicate file FD.
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory).resolve(strict=True) / "mapped file\nwith newline"
            path.write_bytes(b"retained")
            child = subprocess.Popen([sys.executable, "-c", """
import ctypes, os, sys
libc = ctypes.CDLL(None, use_errno=True)
libc.mmap.argtypes = [ctypes.c_void_p, ctypes.c_size_t, ctypes.c_int,
                      ctypes.c_int, ctypes.c_int, ctypes.c_long]
libc.mmap.restype = ctypes.c_void_p
fd = os.open(sys.argv[1], os.O_RDONLY)
address = libc.mmap(None, 8, 1, 2, fd, 0)
if address == ctypes.c_void_p(-1).value:
    raise OSError(ctypes.get_errno(), "mmap")
os.close(fd)
print("mapped", flush=True)
sys.stdin.buffer.read(1)
""", str(path)], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                stderr=subprocess.PIPE, text=True)
            try:
                import select
                self.assertTrue(select.select([child.stdout], [], [], 5)[0])
                self.assertEqual(child.stdout.readline(), "mapped\n")
                fds = Path(f"/proc/{child.pid}/fd")
                self.assertNotIn(str(path), [os.readlink(p) for p in fds.iterdir()])
                # Probe the kernel operation itself, not a wrapped exception
                # that could also mask a failure of the retention inventory.
                try:
                    for link in Path(f"/proc/{child.pid}/map_files").iterdir():
                        os.readlink(link)
                except PermissionError as exc:
                    self.skipTest(f"kernel denied map_files access for the fixture: {exc.errno}")
                # Restrict discovery to this actual child to avoid unrelated host
                # permission policy; actual map_files/fd/readlink remain in use.
                from unittest.mock import patch
                original = Path.iterdir
                def directories(p):
                    if p == Path("/proc"):
                        return iter([Path(f"/proc/{child.pid}")])
                    return original(p)
                with patch.object(Path, "iterdir", directories), patch.object(
                        Path, "read_bytes", return_value=UNFILTERED_PROC_MOUNT):
                    refs = r.active_paths()
                self.assertIn(str(path), refs)
                self.assertTrue(r.retained_by_reference(path, refs))
                self.assertEqual(path.read_bytes(), b"retained")
            finally:
                try:
                    child.communicate("x", timeout=5)
                except subprocess.TimeoutExpired:
                    child.kill()
                    child.communicate(timeout=5)

    def test_literal_reference_with_kernel_marker_spelling_is_not_lost(self):
        from unittest.mock import patch
        proc = Path("/proc/123")
        target = "/artifacts/copy (deleted)"
        def directories(path):
            return iter([proc]) if path == Path("/proc") else iter([])
        def fixture_stat(path):
            self.assertTrue(path.is_relative_to(proc), path)
            mode = 0o040700 if path == proc / "cwd" else 0o100400
            return SimpleNamespace(st_mode=mode, st_dev=1, st_ino=2, st_nlink=1)

        def fixture_readlink(path):
            return "/working" if path == proc / "cwd" else target

        stripped = target.removesuffix(" (deleted)")
        for linked in (True, False):
            def literal_stat(path):
                self.assertEqual(path, target)
                if not linked:
                    raise FileNotFoundError(path)
                return SimpleNamespace(st_dev=1, st_ino=2)

            with self.subTest(linked=linked), \
                 patch.object(Path, "iterdir", directories), patch.object(Path, "stat", fixture_stat), \
                 patch.object(Path, "read_bytes", return_value=UNFILTERED_PROC_MOUNT), \
                 patch.object(r.os, "readlink", side_effect=fixture_readlink), \
                 patch.object(r.os, "lstat", side_effect=literal_stat):
                references = r.active_paths()
            self.assertEqual(references.count(target), 1)
            self.assertEqual(references.count(stripped), int(not linked))
            self.assertTrue(r.retained_by_reference(Path(target), references))

    def test_inaccessible_mapping_inventory_refuses(self):
        from unittest.mock import patch
        proc = Path("/proc/123")
        denied = []

        def directories(path):
            if path == Path("/proc"):
                return iter([proc])
            if path == proc / "map_files":
                denied.append(path)
                raise PermissionError("fixture mapping inventory denied")
            return iter([])

        with patch.object(Path, "iterdir", directories), \
                patch.object(Path, "read_bytes", return_value=UNFILTERED_PROC_MOUNT), \
                patch.object(r.os, "readlink", side_effect=FileNotFoundError()), \
                self.assertRaisesRegex(r.Refuse, "active-process inventory"):
            r.active_paths()
        self.assertEqual(denied, [proc / "map_files"])

    def test_empty_leader_map_with_surviving_thread_refuses(self):
        with tempfile.TemporaryDirectory() as directory:
            proc = Path(directory) / "123"
            maps = proc / "map_files"
            maps.mkdir(parents=True)
            leader = proc / "task" / "123"
            leader.mkdir(parents=True)
            self.assertEqual(r.mapping_links(proc), [])
            (proc / "task" / "124").mkdir()
            with self.assertRaisesRegex(r.Refuse, "surviving threads"):
                r.mapping_links(proc)
            link = maps / "1-2"
            link.symlink_to("/inert")
            self.assertEqual(r.mapping_links(proc), [link])

    def test_missing_mapping_directory_is_not_process_exit(self):
        from unittest.mock import patch
        with tempfile.TemporaryDirectory() as directory:
            proc = Path(directory) / "123"
            proc.mkdir()
            with self.assertRaisesRegex(r.Refuse, "mapping inventory unavailable for a live process"):
                list(r.mapping_links(proc))
            proc.rmdir()
            self.assertEqual(r.mapping_links(proc), [])


class ThreadReferenceTests(unittest.TestCase):
    def test_streams_shared_descriptors_but_keeps_distinct_thread_targets(self):
        from unittest.mock import patch

        proc = Path("/proc/123")
        shared = Path("/artifacts/shared")
        separate = Path("/artifacts/private")
        read = []

        def directories(path):
            if path == Path("/proc"):
                yield proc
            elif path == proc / "task":
                yield proc / "task/123"
                yield proc / "task/124"
            elif path == proc / "map_files":
                yield path / "1-2"
            elif path == proc / "task/123/fd":
                yield path / "0"
                self.assertIn(path / "0", read)
            elif path == proc / "task/124/fd":
                yield path / "0"
                yield path / "1"

        def readlink(path):
            read.append(path)
            return str(separate if path == proc / "task/124/fd/0" else shared)

        def fixture_stat(path):
            self.assertTrue(path.is_relative_to(proc), path)
            mode = 0o040700 if path.name == "cwd" else 0o100400
            return SimpleNamespace(st_mode=mode, st_dev=1, st_ino=2)

        with patch.object(Path, "iterdir", directories), patch.object(Path, "stat", fixture_stat), \
                patch.object(Path, "read_bytes", return_value=UNFILTERED_PROC_MOUNT), \
                patch.object(r.os, "readlink", side_effect=readlink):
            self.assertEqual(r.active_paths(), [str(shared), str(separate), "/proc"])

    def test_directory_descriptor_inventory_retains_ancestors_by_identity(self):
        from unittest.mock import patch

        proc = Path("/proc/123")
        descriptor = proc / "task/124/fd/9"
        alias = "/different-mount/holding"
        parent = Path("/enrollment/nested")
        entry = SimpleNamespace(st_mode=0o040700, st_dev=2, st_ino=9)
        different = SimpleNamespace(st_mode=0o040700, st_dev=2, st_ino=10)

        def fixture_link(path):
            if path == descriptor:
                return alias
            if path in (proc / "cwd", proc / "exe"):
                raise FileNotFoundError
            self.fail(f"unexpected inventory link: {path}")

        with (patch.object(r, "mount_inventory", return_value=[]),
              patch.object(Path, "iterdir", return_value=iter([proc])),
              patch.object(r, "thread_reference_links", return_value=iter([descriptor])),
              patch.object(r, "mapping_links", return_value=[]),
              patch.object(r.os, "readlink", side_effect=fixture_link),
              patch.object(Path, "stat", autospec=True, side_effect={descriptor: entry}.__getitem__)):
            refs = r.active_paths("/enrollment")

        self.assertEqual(refs, [alias])
        self.assertEqual(refs.file_ids, frozenset())
        self.assertEqual(refs.cwd_ids, frozenset())
        self.assertEqual(refs.directory_fd_ids, {(entry.st_dev, entry.st_ino)})

        index = r.ReferenceIndex(refs)
        with patch.object(Path, "lstat", autospec=True, side_effect={parent: entry}.__getitem__):
            self.assertTrue(index.contains(parent / "candidate"))
        with patch.object(Path, "lstat", autospec=True, return_value=different) as identity:
            self.assertFalse(index.contains(parent / "candidate"))
            identity.reset_mock()
            self.assertTrue(index.contains(Path(alias) / "candidate"))
            identity.assert_not_called()
        with patch.object(Path, "lstat", side_effect=PermissionError), \
                self.assertRaisesRegex(r.Refuse, "ancestor identity"):
            index.contains(parent / "candidate")

    def test_non_leader_working_directory_retains_its_artifact_and_denial_refuses(self):
        from unittest.mock import patch

        proc = Path("/proc/123")
        task = proc / "task/124"
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            holding = root / "nested"
            holding.mkdir()
            artifact = holding / "old"
            safe = root / "safe"
            for path in (artifact, safe):
                path.write_bytes(b"fixture")
            row = dict(path="nested/old", recovery_path="safe", revision="3" * 40,
                       sha256=hashlib.sha256(b"fixture").hexdigest(),
                       kind="build", terminal=True, expires_at=10)

            def directories(path):
                if path == Path("/proc"):
                    return iter([proc])
                if path == proc / "task":
                    return iter([task])
                if path == proc / "map_files":
                    return iter([path / "1-2"])
                return iter([])

            def read_link(path):
                if path == task / "cwd":
                    # The pathname alone is unrelated: retention requires the collected cwd identity.
                    return "/inert/thread-cwd-alias"
                if path == proc / "cwd":
                    return "/unrelated"
                raise FileNotFoundError(path)

            holding_info = holding.stat()
            unrelated_info = SimpleNamespace(st_mode=holding_info.st_mode, st_dev=holding_info.st_dev,
                                             st_ino=holding_info.st_ino + 1000)
            def stat_cwd(path):
                if path == task / "cwd":
                    return holding_info
                if path == proc / "cwd":
                    return unrelated_info
                raise AssertionError(f"unexpected fixture stat: {path}")

            with patch.object(Path, "iterdir", directories), patch.object(Path, "stat", stat_cwd), \
                    patch.object(Path, "read_bytes", return_value=UNFILTERED_PROC_MOUNT), \
                    patch.object(r.os, "readlink", side_effect=read_link):
                references = r.active_paths(root)
            result = r.run(root, {"version": 1, "artifacts": [row]}, "1" * 40, "2" * 40,
                           references, now=20, apply=True)
            self.assertEqual(result["files"][0]["reason"], "active_reference")
            self.assertEqual(artifact.read_bytes(), b"fixture")

            def deny_cwd(path):
                if path == task / "cwd":
                    raise PermissionError("fixture thread cwd denied")
                return read_link(path)

            with patch.object(Path, "iterdir", directories), patch.object(Path, "stat", stat_cwd), \
                    patch.object(Path, "read_bytes", return_value=UNFILTERED_PROC_MOUNT), \
                    patch.object(r.os, "readlink", side_effect=deny_cwd), \
                    self.assertRaisesRegex(r.Refuse, "active-process inventory"):
                r.active_paths(root)

    def test_thread_only_descriptor_and_disappearing_thread(self):
        from unittest.mock import patch

        with tempfile.TemporaryDirectory() as tmp:
            proc = Path(tmp) / "123"
            busy = proc / "task/124"
            gone = proc / "task/125"
            (busy / "fd").mkdir(parents=True)
            (proc / "map_files").mkdir()
            (proc / "map_files/1-2").symlink_to("/unrelated")
            enrolled = Path(tmp) / "artifact"
            enrolled.write_text("kept")
            (busy / "fd/3").symlink_to(enrolled)
            original = Path.iterdir

            def directories(path):
                if path == Path("/proc"):
                    return iter([proc])
                if path == proc / "task":
                    return iter([gone, busy])
                return original(path)

            with patch.object(Path, "iterdir", directories), patch.object(Path, "read_bytes", return_value=UNFILTERED_PROC_MOUNT):
                self.assertIn(str(enrolled), r.active_paths())

            denied_lookups = []
            def denied(path):
                if path == busy / "fd":
                    denied_lookups.append(path)
                    raise PermissionError("fixture access denied")
                return directories(path)

            with patch.object(Path, "iterdir", denied), \
                    patch.object(Path, "read_bytes", return_value=UNFILTERED_PROC_MOUNT), \
                    self.assertRaisesRegex(r.Refuse, "active-process inventory"):
                r.active_paths()
            self.assertEqual(denied_lookups, [busy / "fd"])
            (busy / "fd/3").unlink()
            (busy / "fd").rmdir()
            with self.assertRaisesRegex(r.Refuse, "live thread"):
                list(r.thread_reference_links(proc))


class MountReferenceTests(unittest.TestCase):
    def test_filtered_or_missing_proc_mount_refuses_before_enumeration(self):
        from unittest.mock import patch
        for encoded in (
            b"",
            b"1 0 0:1 / /proc rw,hidepid=2 - proc proc rw\n",
            b"1 0 0:1 / /proc rw - proc proc rw,hidepid=invisible\n",
            b"1 0 0:1 / /proc rw - proc proc rw,hidepid=ptraceable\n",
            b"1 0 0:1 / /proc rw - proc proc rw,subset=pid\n",
            b"1 0 0:1 /different /proc rw - proc proc rw\n",
        ):
            with self.subTest(encoded=encoded), patch.object(Path, "read_bytes", return_value=encoded), \
                    patch.object(Path, "iterdir") as enumerate_processes:
                with self.assertRaisesRegex(r.Refuse, "unfiltered procfs"):
                    r.active_paths()
                enumerate_processes.assert_not_called()

    def test_backing_mount_does_not_hide_nested_mount_or_process_reference(self):
        from unittest.mock import patch
        root = Path("/srv/artifacts")
        nested = root / "nested"
        entries = "".join(f"42 1 0:1 / {name} rw - tmpfs tmpfs rw\n"
                          for name in ("/", "/srv", str(root), str(nested))).encode()
        with patch.object(Path, "iterdir", return_value=iter([])), patch.object(Path, "read_bytes", return_value=entries + UNFILTERED_PROC_MOUNT):
            refs = r.active_paths(root)
        self.assertEqual(refs, [str(nested), "/proc"])
        self.assertFalse(r.retained_by_reference(root / "candidate", refs))
        self.assertTrue(r.retained_by_reference(nested / "candidate", refs))
        self.assertTrue(r.retained_by_reference(root / "candidate", [str(root), *refs]))

    def test_kernel_mount_escapes_preserve_exact_reference(self):
        from unittest.mock import patch
        cases = [
            ('/artifacts/rehearsal\u00a0copy', '/artifacts/rehearsal\u00a0copy'),
            ('/artifacts/invalid-' + os.fsdecode(b'\xff'), '/artifacts/invalid-' + os.fsdecode(b'\xff')),
            (r'/artifacts/a\040b', '/artifacts/a b'),
            (r'/artifacts/a\011b', '/artifacts/a\tb'),
            (r'/artifacts/a\012b', '/artifacts/a\nb'),
            (r'/artifacts/a\134012b', r'/artifacts/a\012b'),
        ]
        for encoded, decoded in cases:
            with self.subTest(encoded=encoded):
                line = f'42 1 0:1 / {encoded} rw - tmpfs tmpfs rw\n'
                with patch.object(Path, 'iterdir', return_value=iter([])), \
                     patch.object(Path, 'read_bytes', return_value=os.fsencode(line) + UNFILTERED_PROC_MOUNT):
                    refs = r.active_paths()
                self.assertEqual(refs, [decoded, "/proc"])
                self.assertTrue(r.retained_by_reference(Path(decoded) / 'old', refs))
                self.assertFalse(r.retained_by_reference(Path(decoded + '-other') / 'old', refs))


if __name__ == "__main__":
    unittest.main()
