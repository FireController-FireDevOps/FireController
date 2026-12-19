"""Synthetic admission checks; no mounts, SQLite work or native process."""
from pathlib import Path
from types import SimpleNamespace
import os
import unittest
from unittest.mock import patch

import rehearsal_storage as storage
import sqlite_capacity_fixture as fixture


class SQLiteFixtureAdmissionTests(unittest.TestCase):
    def test_temp_and_data_are_pinned_to_the_inspected_mount_before_yield(self):
        data = Path("/fixture/operation/data")
        identifiers = {11: 5, 12: 5, 21: 5}
        data_info = SimpleNamespace(st_dev=22, st_ino=99)
        temp_info = SimpleNamespace(st_dev=22, st_ino=100)
        with (patch.object(fixture.os, "open", side_effect=(11, 12)),
              patch.object(fixture.os, "close") as close,
              patch.object(fixture.os, "fstat", side_effect={11: data_info, 12: temp_info}.__getitem__),
              patch.object(Path, "lstat", autospec=True,
                           side_effect={data: data_info, data.parent / "tmp": temp_info}.__getitem__),
              patch.object(fixture.os, "access", return_value=True),
              patch.object(fixture, "opened_mount_id", side_effect=identifiers.__getitem__),
              patch.dict(fixture.os.environ, {"SQLITE_TMPDIR": "pre-existing", "TMPDIR": "/fallback"})):
            with fixture.fixture_temp_directory(data, 21):
                self.assertEqual(os.environ["SQLITE_TMPDIR"], "/fixture/operation/tmp")
                self.assertEqual(os.environ["TMPDIR"], "/fixture/operation/tmp")
            self.assertEqual(os.environ["SQLITE_TMPDIR"], "pre-existing")
            self.assertEqual(os.environ["TMPDIR"], "/fallback")
            self.assertEqual([call.args[0] for call in close.call_args_list], [12, 11])

    def test_wrong_mount_missing_access_and_replacement_each_refuse_before_yield(self):
        data = Path("/fixture/operation/data")
        data_info = SimpleNamespace(st_dev=22, st_ino=99)
        temp_info = SimpleNamespace(st_dev=22, st_ino=100)
        replacement = SimpleNamespace(st_dev=22, st_ino=101)
        for mounts, access, current, expected_close, reason in (
            ((5, 5, 6), (True, True), (data_info, temp_info), [12, 11],
             "fixture data and temp must be on the inspected mount"),
            ((5, 5, 5), (True, False), (data_info, temp_info), [12, 11],
             "fixture data and temp directories must be writable"),
            ((5, 5, 5), (True, True), (replacement, temp_info), [11],
             "fixture directory changed during admission"),
            ((5, 5, 5), (True, True), (data_info, replacement), [12, 11],
             "fixture directory changed during admission"),
        ):
            with (self.subTest(mounts=mounts, access=access, current=current),
                  patch.object(fixture.os, "open", side_effect=(11, 12)),
                  patch.object(fixture.os, "close") as close,
                  patch.object(fixture.os, "fstat", side_effect={11: data_info, 12: temp_info}.__getitem__),
                  patch.object(Path, "lstat", autospec=True,
                               side_effect=dict(zip((data, data.parent / "tmp"), current, strict=True)).__getitem__),
                  patch.object(fixture.os, "access", side_effect=access),
                  patch.object(fixture, "opened_mount_id", side_effect=mounts)):
                with self.assertRaisesRegex(storage.StorageRefusal, reason):
                    with fixture.fixture_temp_directory(data, 21):
                        self.fail("unexpected admission")
                self.assertEqual([call.args[0] for call in close.call_args_list], expected_close)

    def test_path_resolution_failures_are_typed_before_opening_root(self):
        for failure in (RuntimeError("fixture loop"), OSError("fixture resolution failure")):
            with (self.subTest(failure=failure),
                  patch.object(Path, "resolve", side_effect=failure),
                  patch.object(storage.os, "open") as opening):
                with self.assertRaisesRegex(storage.StorageRefusal, "cannot resolve") as caught:
                    with storage.inspect_candidate("/rehearsal", protected_root="/prod", max_bytes=48):
                        self.fail("unexpected admission")
                self.assertIs(caught.exception.__cause__, failure)
                opening.assert_not_called()
