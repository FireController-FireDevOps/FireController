"""Inert manifest recheck proof: all descriptor operations are mocked."""

import hashlib
import os
import stat
import unittest
from types import SimpleNamespace
from unittest.mock import Mock, call, patch

import coordinator_split_adapter as adapter


class ManifestMemberDigestTests(unittest.TestCase):
    def test_small_ordinary_member_is_streamed_without_reopening(self):
        info = SimpleNamespace(st_dev=1, st_ino=2, st_mode=stat.S_IFREG | 0o600,
                               st_size=5, st_mtime_ns=3, st_ctime_ns=4)
        target = Mock()
        target.lstat.return_value = info
        io = Mock(O_RDONLY=os.O_RDONLY, O_NOFOLLOW=os.O_NOFOLLOW, O_NONBLOCK=os.O_NONBLOCK)
        io.open.return_value = 8
        io.fstat.return_value = info
        io.read.side_effect = [b'ab', b'cd', b'e', b'']
        with patch.object(adapter, 'os', io), patch.object(adapter, 'CONTENT_CHUNK', 2):
            self.assertEqual(adapter._manifest_member_digest(target), hashlib.sha256(b'abcde').hexdigest())
        io.open.assert_called_once_with(target, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        self.assertEqual(io.fstat.call_args_list, [call(8), call(8)])
        self.assertEqual(io.read.call_args_list, [call(8, 2), call(8, 2), call(8, 2), call(8, 1)])
        self.assertEqual(target.lstat.call_count, 2)
        io.close.assert_called_once_with(8)

    def test_ordinary_read_observation_refuses_an_identity_change(self):
        info = SimpleNamespace(st_dev=1, st_ino=2, st_mode=stat.S_IFREG | 0o600,
                               st_size=1, st_mtime_ns=3, st_ctime_ns=4)
        changed = SimpleNamespace(**(vars(info) | {'st_ctime_ns': 5}))
        target = Mock()
        target.lstat.return_value = info
        io = Mock(O_RDONLY=os.O_RDONLY, O_NOFOLLOW=os.O_NOFOLLOW, O_NONBLOCK=os.O_NONBLOCK)
        io.open.return_value = 8
        io.fstat.side_effect = [info, changed]
        io.read.side_effect = [b'a', b'']
        with patch.object(adapter, 'os', io), self.assertRaisesRegex(ValueError, 'operation input changed'):
            adapter._manifest_member_digest(target)
        io.open.assert_called_once()
        io.close.assert_called_once_with(8)
