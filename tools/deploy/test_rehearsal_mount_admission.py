"""Inert checks for executable-mount qualification, without a launcher."""
from contextlib import contextmanager, nullcontext
from pathlib import Path
import stat
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

import rehearsal_operation as operation
import rehearsal_storage as storage
import rehearsal_storage_contract as contract


class RehearsalMountAdmissionTests(unittest.TestCase):
    def test_noexec_refused_only_for_launch(self):
        root = Path("/fixture/rehearsal")
        plain = f"71 22 8:12 / {root} rw,nodev,nosuid - ext4 /dev/fixture rw"
        restricted = plain.replace("rw,nodev,nosuid", "rw,nodev,nosuid,noexec")

        def topology(line, **options):
            return storage.require_topology(storage.parse_mounts([line]), root, 71,
                                            (8, 12), (8, 11), **options)

        self.assertEqual(topology(restricted).id, 71)
        with self.assertRaisesRegex(storage.StorageRefusal, "executable rehearsal mount"):
            topology(restricted, require_exec=True)
        self.assertEqual(topology(plain, require_exec=True).id, 71)


    def test_launch_admission_requires_exec_before_yielding_storage(self):
        root = Path("/fixture/rehearsal")
        launcher = Path("/fixture/launcher")
        launcher_info = SimpleNamespace(st_mode=stat.S_IFREG | stat.S_IXUSR)
        policy = {"abi": contract.ABI, "aggregate_bytes": 4096, "protected_root": "/fixture/protected",
                  "launcher": str(launcher), "launcher_sha256": "a" * 64, "qualified_runner_sha256": "b" * 64}
        mounts = storage.parse_mounts([
            f"71 22 8:12 / {root} rw,nodev,nosuid,noexec - ext4 /dev/fixture rw",
        ])

        @contextmanager
        def topology(path, *, protected_root, max_bytes, require_exec=False):
            pinned = storage.require_topology(mounts, path, 71, (8, 12), (8, 11), require_exec=require_exec)
            yield pinned.id

        with (patch.object(operation, "checked_file", return_value=(launcher, launcher_info)),
              patch.object(contract.subprocess, "run"),
              patch.object(contract, "inspect_candidate", side_effect=topology) as inspect,
              self.assertRaisesRegex(contract.Refuse, "executable rehearsal mount")):
            with contract.admit(policy, "b" * 64, root):
                self.fail("non-executable storage must not be handed to the caller")
        inspect.assert_called_once_with(root, protected_root="/fixture/protected", max_bytes=4096,
                                        require_exec=True)

    def test_pinned_root_rechecks_mode_and_owner(self):
        path = Mock()
        for uid, mode in ((1000, 0o700), (1000, 0o755), (1001, 0o700)):
            with self.subTest(uid=uid, mode=mode):
                info = SimpleNamespace(st_mode=stat.S_IFDIR | mode, st_dev=1, st_ino=2,
                                       st_uid=uid, st_gid=1000)
                path.lstat.return_value = info
                with (patch.object(contract, "Path", return_value=path),
                      patch.object(contract, "_open_current_root", return_value=21),
                      patch.object(contract.os, "fstat", return_value=info),
                      patch.object(contract.os, "geteuid", return_value=1000),
                      patch.object(contract.os, "close"),
                      patch.object(contract, "_opened_mount_identity", return_value=71) as mount):
                    if uid == 1000 and mode == 0o700:
                        self.assertEqual(contract.require_pinned_root(path, 19), 71)
                    else:
                        with self.assertRaisesRegex(contract.Refuse, "operator-owned private"):
                            contract.require_pinned_root(path, 19)
                        mount.assert_not_called()

    def test_pinned_root_rejects_privacy_change_after_admission(self):
        path = Mock()
        admitted = SimpleNamespace(st_mode=stat.S_IFDIR | 0o700, st_dev=1, st_ino=2, st_uid=1000, st_gid=1000)
        changed = SimpleNamespace(**(vars(admitted) | {"st_mode": stat.S_IFDIR | 0o755}))
        for observed, current in ((changed, changed), (changed, admitted), (admitted, changed)):
            with self.subTest(observed=observed.st_mode, current=current.st_mode):
                path.lstat.return_value = current
                with (
                    patch.object(contract, "Path", return_value=path),
                    patch.object(contract, "_open_current_root", return_value=21),
                    patch.object(contract.os, "fstat", side_effect=[admitted, observed]),
                    patch.object(contract.os, "geteuid", return_value=1000),
                    patch.object(contract.os, "close") as close,
                    patch.object(contract, "_opened_mount_identity") as mount,
                    self.assertRaisesRegex(contract.Refuse, "operator-owned private"),
                ):
                    contract.require_pinned_root(path, 19)
                mount.assert_not_called()
                close.assert_called_once_with(21)

    def test_retained_database_custody_uses_exact_verified_identity(self):
        data, copied = Mock(), Mock()
        data.is_mount.return_value = False
        data.lstat.return_value = SimpleNamespace(st_dev=1, st_ino=1, st_mode=stat.S_IFDIR | 0o700,
                                                  st_uid=1000, st_nlink=1, st_size=4096,
                                                  st_mtime_ns=100, st_ctime_ns=100)
        copied.name = "firecontroller.sqlite"
        original = SimpleNamespace(st_dev=1, st_ino=2, st_mode=stat.S_IFREG | 0o600, st_uid=1000,
                                   st_nlink=1, st_size=4096, st_mtime_ns=100, st_ctime_ns=100)
        copied.lstat.return_value = original
        valid_entry = SimpleNamespace(name=copied.name)
        with patch.object(operation.os, "scandir", return_value=nullcontext(iter([valid_entry]))):
            operation.require_scoped_retained_database(data, copied, data.lstat.return_value, original)
        copied.lstat.return_value = SimpleNamespace(**(vars(original) | {"st_ino": 3}))
        with (patch.object(operation.os, "scandir", return_value=nullcontext(iter([valid_entry]))),
              self.assertRaisesRegex(operation.Refuse, "database identity changed")):
            operation.require_scoped_retained_database(data, copied, data.lstat.return_value, original)
