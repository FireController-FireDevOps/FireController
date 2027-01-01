"""Local-only snapshot retention tests; do not import the deploy entrypoint."""
import ast
import os
from pathlib import Path
import re
import shutil
import sqlite3
import tempfile
import time
import unittest


class SnapshotRetentionTest(unittest.TestCase):
    def test_only_published_snapshots_count_and_legacy_stays(self):
        path = Path(__file__).with_name("deploy_host.py")
        nodes = [node for node in ast.parse(path.read_text()).body
                 if (isinstance(node, ast.FunctionDef)
                     and node.name in {"snapshot", "prune_snapshots", "_fsync_path"})
                 or (isinstance(node, ast.ClassDef) and node.name == "DeployError")
                 or (isinstance(node, ast.Assign) and len(node.targets) == 1
                     and isinstance(node.targets[0], ast.Name)
                     and node.targets[0].id in {"SNAPSHOT_COPY_TIMEOUT_SECONDS", "PARTIAL_SUFFIX", "SNAPSHOT_LABEL"})]
        scope = dict(Path=Path, os=os, re=re, shutil=shutil, sqlite3=sqlite3,
                     tempfile=tempfile, time=time, KEEP_SNAPSHOTS=2)
        exec(compile(ast.Module(body=nodes, type_ignores=[]), str(path), "exec"), scope)
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp) / "snapshots"
            root.mkdir()
            source = Path(temp) / "source.sqlite"
            db = sqlite3.connect(source)
            db.execute("CREATE TABLE fixture (value TEXT)")
            db.execute("INSERT INTO fixture VALUES ('retained')")
            db.commit()
            db.close()

            snap = scope["snapshot"]
            a = snap(source, root, "20260101T000001Z-aaaaaaaa")
            legacy = root / "20260101T000002Z-aaaaaaaa"
            legacy.mkdir()
            (legacy / "firecontroller.sqlite").write_bytes(b"untouched legacy")
            incomplete = root / ".snapshot-incomplete-test"
            incomplete.mkdir()
            (incomplete / ".snapshot-complete").touch()
            (incomplete / "firecontroller.sqlite").write_bytes(b"staged only")

            original_sync = scope["_fsync_path"]

            def fail_after_copy(path, *, directory=False):
                if path.name == "firecontroller.sqlite":
                    raise OSError("fixture failed before publication")
                return original_sync(path, directory=directory)

            scope["_fsync_path"] = fail_after_copy
            failed_label = "20260101T000002Z-bbbbbbbb"
            try:
                with self.assertRaisesRegex(OSError, "fixture failed before publication"):
                    snap(source, root, failed_label)
            finally:
                scope["_fsync_path"] = original_sync
            self.assertFalse((root / failed_label).exists())
            self.assertTrue(a.is_file())

            b = snap(source, root, "20260101T000003Z-aaaaaaaa")
            self.assertTrue(a.is_file())
            c = snap(source, root, "20260101T000004Z-unknown")
            self.assertFalse(a.parent.exists())
            self.assertTrue(b.is_file())
            self.assertEqual((legacy / "firecontroller.sqlite").read_bytes(), b"untouched legacy")
            self.assertTrue(incomplete.is_dir())
            reader = sqlite3.connect(c)
            try:
                self.assertEqual(reader.execute("SELECT value FROM fixture").fetchone(), ("retained",))
            finally:
                reader.close()
