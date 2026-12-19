"""Inert fault cuts around shared disposition record publication."""
import json
from pathlib import Path
from types import SimpleNamespace
import unittest
from unittest.mock import MagicMock, call, patch

import artifact_retention


class DurableRecordPublicationTests(unittest.TestCase):
    def publish(self, cut=None, *, existing=False):
        inode = SimpleNamespace(st_dev=1, st_ino=2)
        names = {"record.json": SimpleNamespace(st_dev=1, st_ino=3)} if existing else {}

        staging_open = True

        def close_staged(*_exc):
            nonlocal staging_open
            staging_open = False

        def close(fd):
            if fd == 11:
                close_staged()

        def link(source, target, *, dst_dir_fd, **_kwargs):
            self.assertEqual(dst_dir_fd, 10)
            self.assertEqual(source, '/proc/self/fd/11')
            self.assertTrue(staging_open, 'publication requires its original open staging descriptor')
            if target in names:
                raise FileExistsError(target)
            if cut == "link":
                raise OSError("link")
            names[target] = inode

        def stat(name, *, dir_fd, **_kwargs):
            self.assertEqual(dir_fd, 10)
            if name not in names:
                raise FileNotFoundError(name)
            return names[name]

        def unlink(name, **_kwargs):
            del names[name]

        serialized, flushed = [], []

        def fsync(fd):
            if fd == 11:
                # Buffered JSON must reach the descriptor before its durability barrier.
                storage.fdopen.return_value.__enter__.return_value.flush.assert_called_once()
                self.assertEqual(json.loads("".join(flushed)), {"state": "test"})
                if cut == "file fsync":
                    raise OSError(cut)
            if fd == 10 and "record.json" in names and not existing and cut == "parent fsync":
                raise OSError(cut)

        storage = MagicMock(O_RDONLY=1, O_DIRECTORY=2, O_NOFOLLOW=4, O_TMPFILE=8, O_WRONLY=16)
        storage.fdopen.return_value.__exit__.side_effect = close_staged
        storage.close.side_effect = close
        writer = storage.fdopen.return_value.__enter__.return_value
        writer.write.side_effect = serialized.append
        writer.flush.side_effect = lambda: flushed.extend(serialized)
        storage.open.side_effect = [10, 11]
        storage.fstat.return_value = inode
        storage.link.side_effect = link
        storage.stat.side_effect = stat
        storage.unlink.side_effect = unlink
        storage.fsync.side_effect = fsync
        with patch.object(artifact_retention, "os", storage):
            if existing or cut:
                with self.assertRaises(OSError):
                    artifact_retention.publish_new_json(Path("/inert/record.json"), {"state": "test"})
            else:
                artifact_retention.publish_new_json(Path("/inert/record.json"), {"state": "test"})
        return names, storage

    def test_prepublication_cuts_make_no_receipt(self):
        for cut in ("file fsync", "link"):
            with self.subTest(cut=cut):
                names, storage = self.publish(cut)
                self.assertEqual(names, {})
                storage.unlink.assert_not_called()
                self.assertEqual(storage.fsync.call_args_list, [call(11)])
                if cut == "file fsync":
                    storage.link.assert_not_called()

    def test_parent_sync_error_rolls_back_owned_link(self):
        names, storage = self.publish("parent fsync")
        self.assertEqual(names, {})
        storage.unlink.assert_called_once_with("record.json", dir_fd=10)
        operations = [step for step in storage.mock_calls if step[0] in ("fsync", "link", "unlink")]
        self.assertEqual([step[0] for step in operations], ["fsync", "link", "fsync", "unlink", "fsync"])
        self.assertEqual([step.args for step in operations if step[0] == "fsync"], [(11,), (10,), (10,)])

    def test_collision_does_not_remove_prior_receipt(self):
        names, storage = self.publish(existing=True)
        self.assertEqual(names["record.json"].st_ino, 3)
        storage.unlink.assert_not_called()
        self.assertEqual(storage.fsync.call_args_list, [call(11)])

    def test_success_syncs_contents_and_parent(self):
        names, storage = self.publish()
        self.assertEqual(names["record.json"].st_ino, 2)
        self.assertEqual(storage.fsync.call_args_list, [call(11), call(10)])
        self.assertEqual([step[0] for step in storage.mock_calls if step[0] in ("fsync", "link")],
                         ["fsync", "link", "fsync"])
