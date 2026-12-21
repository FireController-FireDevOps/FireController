import hashlib
from pathlib import Path
import sqlite3
import subprocess
import sys
import json
import tempfile
import unittest
from unittest.mock import Mock, patch

import sqlite_storage as inventory


class InventoryTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.path = Path(self.temp.name) / 'snapshot.sqlite'
        with sqlite3.connect(self.path) as db:
            db.execute('CREATE TABLE retained (id INTEGER PRIMARY KEY, private TEXT)')
            db.execute('CREATE INDEX by_private ON retained(private)')
            db.execute('INSERT INTO retained(private) VALUES (?)', ('secret-row-value',))
        self.before = hashlib.sha256(self.path.read_bytes()).hexdigest()

    def test_accounts_tables_indexes_without_values_or_writes(self):
        before_files = sorted(Path(self.temp.name).iterdir())
        report = inventory.inspect(self.path)
        self.assertEqual(report['state'], 'complete')
        self.assertEqual({o['name'] for o in report['objects']}, {'sqlite_schema', 'retained', 'by_private'})
        self.assertEqual(report['object_bytes'] + report['free_bytes'], report['pages'] * report['page_size'])
        self.assertNotIn('secret-row-value', str(report))
        self.assertEqual(hashlib.sha256(self.path.read_bytes()).hexdigest(), self.before)
        self.assertEqual(sorted(Path(self.temp.name).iterdir()), before_files)

    def test_auto_vacuum_metadata_is_separate_from_objects_and_free_pages(self):
        path = self.path.parent / 'autovacuum.sqlite'
        with sqlite3.connect(path) as db:
            db.execute('PRAGMA page_size=4096')
            db.execute('PRAGMA auto_vacuum=INCREMENTAL')
            db.execute('CREATE TABLE retained (value TEXT)')
            db.executemany('INSERT INTO retained VALUES (?)', [('v' * 3500,) for _ in range(12)])
            db.execute('DELETE FROM retained')
        before = path.read_bytes()
        report = inventory.inspect(path)
        self.assertEqual(report['metadata_pages'], 1)
        self.assertEqual(report['metadata_bytes'], 4096)
        self.assertGreater(report['free_pages'], 0)
        self.assertEqual(report['object_bytes'] + report['free_bytes'] + report['metadata_bytes'], len(before))
        self.assertEqual(path.read_bytes(), before)

    def test_overlapping_page_totals_refuse_complete_report(self):
        connection = Mock()
        counters = {"PRAGMA page_count": 3, "PRAGMA freelist_count": 1, "PRAGMA page_size": 4096}

        def execute(sql, _params=()):
            if "FROM dbstat" in sql:
                return Mock(fetchall=lambda: [("retained", 3, 12288, 10, 20, "retained", "table", 0)])
            return Mock(fetchone=lambda: (counters.get(sql),))

        connection.execute.side_effect = execute
        with (
            patch.object(inventory, "identity", return_value=(1, 2, 12288, 3, 4)),
            patch.object(inventory.sqlite3, "connect", return_value=connection),
        ):
            with self.assertRaisesRegex(inventory.Refuse, "page accounting is unqualified"):
                inventory.inspect(self.path)
        connection.close.assert_called_once_with()

    def test_metadata_layout_uses_independent_sqlite_page_counts(self):
        self.assertEqual(inventory.expected_metadata_pages(700, 4096, 1), 1)
        self.assertEqual(inventory.expected_metadata_pages(822, 4096, 1), 2)
        with self.assertRaisesRegex(inventory.Refuse, 'metadata layout is unsupported'):
            inventory.expected_metadata_pages(800, 4096, 1)
        lock = (1 << 30) // 4096 + 1
        self.assertEqual(inventory.expected_metadata_pages(lock - 1, 4096, 0), 0)
        self.assertEqual(inventory.expected_metadata_pages(lock, 4096, 0), 1)

    def test_unexplained_positive_residual_refuses_complete_report(self):
        connection = Mock()
        counters = {"PRAGMA page_count": 3, "PRAGMA freelist_count": 0,
                    "PRAGMA page_size": 4096, "PRAGMA auto_vacuum": 0}
        connection.execute.side_effect = lambda sql, _params=(): Mock(
            fetchone=lambda: (counters.get(sql),),
            fetchall=lambda: [("sqlite_schema", 2, 8192, 10, 20, "sqlite_schema", "table", 0)],
        )
        with (
            patch.object(inventory, "identity", return_value=(1, 2, 12288, 3, 4)),
            patch.object(inventory.sqlite3, "connect", return_value=connection),
        ):
            with self.assertRaisesRegex(inventory.Refuse, "page accounting is unqualified"):
                inventory.inspect(self.path)

    def test_complete_report_requires_unique_in_range_physical_pages(self):
        for ownership, valid in (((3, 3, 1, 3), True), ((3, 2, 1, 3), False),
                                 ((3, 3, 1, 4), False), ((2, 2, 1, 2), False),
                                 ((3, 3, None, 3), False)):
            with self.subTest(ownership=ownership):
                connection = Mock()
                counters = {"PRAGMA page_count": 3, "PRAGMA freelist_count": 0,
                            "PRAGMA page_size": 4096, "PRAGMA auto_vacuum": 0}

                def execute(sql, _params=()):
                    if sql.startswith("SELECT COUNT(*), COUNT(DISTINCT pageno)"):
                        return Mock(fetchone=lambda: ownership)
                    if sql == "PRAGMA main.quick_check(1)":
                        return Mock(fetchone=lambda: ("ok",))
                    if "FROM dbstat" in sql:
                        return Mock(fetchall=lambda: [("retained", 3, 12288, 10, 20, "retained", "table", 0)])
                    return Mock(fetchone=lambda: (counters.get(sql),))

                connection.execute.side_effect = execute
                with (
                    patch.object(inventory, "identity", return_value=(1, 2, 12288, 3, 4)),
                    patch.object(inventory.sqlite3, "connect", return_value=connection),
                ):
                    if valid:
                        self.assertEqual(inventory.inspect(self.path)["state"], "complete")
                    else:
                        with self.assertRaisesRegex(inventory.Refuse, "page accounting is unqualified"):
                            inventory.inspect(self.path)
                connection.close.assert_called_once_with()

    def test_complete_report_requires_sqlite_structural_verification(self):
        for outcome in ("verification failed", None, sqlite3.OperationalError("interrupted"), "late success"):
            with self.subTest(outcome=outcome):
                connection = Mock()
                counters = {"PRAGMA page_count": 4, "PRAGMA freelist_count": 1,
                            "PRAGMA page_size": 4096, "PRAGMA auto_vacuum": 0}
                clock = [0.0]

                def execute(sql, _params=()):
                    if sql == "PRAGMA main.quick_check(1)":
                        connection.execute.assert_any_call("PRAGMA query_only=ON")
                        connection.set_progress_handler.assert_called_once()
                        if isinstance(outcome, sqlite3.Error):
                            raise outcome
                        if outcome == "late success":
                            clock[0] = 2.0
                            return Mock(fetchone=lambda: ("ok",))
                        return Mock(fetchone=lambda: None if outcome is None else (outcome,))
                    if sql.startswith("SELECT COUNT(*), COUNT(DISTINCT pageno)"):
                        return Mock(fetchone=lambda: (3, 3, 1, 3))
                    if "FROM dbstat" in sql:
                        return Mock(fetchall=lambda: [("sqlite_schema", 3, 12288, 10, 20, "sqlite_schema", "table", 0)])
                    return Mock(fetchone=lambda: (counters.get(sql),))

                connection.execute.side_effect = execute
                with (
                    patch.object(inventory, "identity", return_value=(1, 2, 16384, 3, 4)),
                    patch.object(inventory.sqlite3, "connect", return_value=connection),
                    patch.object(inventory.time, "monotonic", side_effect=lambda: clock[0]),
                ):
                    if isinstance(outcome, sqlite3.Error):
                        with self.assertRaises(sqlite3.Error):
                            inventory.inspect(self.path, timeout=1)
                    else:
                        message = "deadline exceeded" if outcome == "late success" else "storage structure is unqualified"
                        with self.assertRaisesRegex(inventory.Refuse, message):
                            inventory.inspect(self.path, timeout=1)
                connection.execute.assert_any_call("PRAGMA main.quick_check(1)")
                connection.close.assert_called_once_with()

    def test_cli_redacts_validation_refusal_or_interruption(self):
        for error in (inventory.Refuse("private validation detail"), sqlite3.OperationalError("private SQLite detail")):
            with self.subTest(error=type(error).__name__):
                with (
                    patch.object(sys, "argv", ["sqlite_storage", "--offline-snapshot", str(self.path)]),
                    patch.object(inventory, "inspect", side_effect=error),
                    patch("builtins.print") as emit,
                ):
                    self.assertEqual(inventory.main(), 1)
                emit.assert_called_once_with(json.dumps({
                    "state": "unavailable", "reason": "snapshot_or_inspection_unqualified",
                }))

    def test_unknown_dbstat_page_type_refuses_complete_report(self):
        connection = Mock()
        connect = sqlite3.connect

        def execute(sql, _params=()):
            if "FROM dbstat" not in sql:
                return Mock(fetchone=lambda: ({"PRAGMA page_size": 4096,
                                              "PRAGMA page_count": 2,
                                              "PRAGMA freelist_count": 0}.get(sql),))
            # Exercise the real aggregation expression against only synthetic
            # dbstat metadata, not against modified SQLite file pages.
            expression = sql.split("MAX(CASE", 1)[1].split("FROM dbstat", 1)[0].strip()
            with connect(":memory:") as db:
                unknown = db.execute(
                    "SELECT MAX(CASE " + expression
                    + " FROM (SELECT 'leaf' AS pagetype UNION ALL SELECT 'unknown') AS d"
                ).fetchone()[0]
            return Mock(fetchall=lambda: [("retained", 2, 8192, 10, 20, "retained", "table", unknown)])

        connection.execute.side_effect = execute
        with patch.object(inventory, "identity", return_value=(1, 2, 8192, 3, 4)), \
                patch.object(inventory.sqlite3, "connect", return_value=connection):
            with self.assertRaisesRegex(inventory.Refuse, "page accounting is unqualified"):
                inventory.inspect(self.path)
        connection.close.assert_called_once_with()

    def test_impossible_freelist_totals_refuse_before_page_accounting(self):
        for pages, free in ((4, 4), (4, 5), (4, -1), (0, 0)):
            with self.subTest(pages=pages, free=free):
                connection = Mock()
                counters = {"PRAGMA page_count": pages, "PRAGMA freelist_count": free}
                connection.execute.side_effect = lambda sql: Mock(fetchone=lambda: (counters.get(sql, 4096),))
                with (
                    patch.object(inventory, "identity", return_value=(1, 2, 16384, 3, 4)),
                    patch.object(inventory.sqlite3, "connect", return_value=connection),
                ):
                    with self.assertRaisesRegex(inventory.Refuse, "page totals are unqualified"):
                        inventory.inspect(self.path)
                self.assertEqual(connection.execute.call_count, 5)
                connection.close.assert_called_once_with()

    def test_sidecars_refuse_without_removal(self):
        for suffix in ('-wal', '-shm', '-journal'):
            sidecar = Path(str(self.path) + suffix)
            sidecar.write_bytes(b'retained')
            with self.assertRaises(inventory.Refuse):
                inventory.inspect(self.path)
            self.assertEqual(sidecar.read_bytes(), b'retained')
            sidecar.unlink()

    def test_symlink_refuses(self):
        link = self.path.parent / 'link'
        link.symlink_to(self.path)
        with self.assertRaises(inventory.Refuse):
            inventory.inspect(link)

    def test_object_budget_refuses_partial_success(self):
        with self.assertRaises(inventory.Refuse):
            inventory.inspect(self.path, max_objects=1)

    def test_deadline_refuses(self):
        with patch.object(inventory.time, 'monotonic', side_effect=[0, 10]):
            with self.assertRaises(inventory.Refuse):
                inventory.inspect(self.path, timeout=1)

    def test_change_refuses(self):
        original = inventory.identity
        calls = []
        def observe(path):
            result = original(path)
            calls.append(1)
            return result if len(calls) == 1 else (*result[:-1], result[-1] + 1)
        with patch.object(inventory, 'identity', side_effect=observe):
            with self.assertRaises(inventory.Refuse):
                inventory.inspect(self.path)

    def test_cli_reports_unavailable_without_private_path_or_sql(self):
        self.path.write_bytes(b'private-corrupt-content')
        run = subprocess.run([sys.executable, inventory.__file__, '--offline-snapshot', str(self.path)],
                             capture_output=True, text=True, timeout=5)
        self.assertEqual(run.returncode, 1)
        self.assertEqual(json.loads(run.stdout)['state'], 'unavailable')
        self.assertNotIn(str(self.path), run.stdout + run.stderr)
        self.assertNotIn('private-corrupt-content', run.stdout + run.stderr)
        self.assertEqual(run.stderr, '')

    def test_ambiguous_statistics_name_is_refused_before_reading_pages(self):
        connection = Mock()

        def execute(sql):
            if sql.startswith("PRAGMA ") and "=" in sql:
                return Mock()
            counters = {"PRAGMA page_size": 4096, "PRAGMA page_count": 1, "PRAGMA freelist_count": 0}
            if sql in counters:
                return Mock(fetchone=lambda: (counters[sql],))
            if "FROM main.sqlite_schema" in sql:
                return Mock(fetchone=lambda: (1,))
            self.fail("inventory consulted page metadata after ambiguous name resolution")

        connection.execute.side_effect = execute
        with (
            patch.object(inventory, "identity", return_value=(1, 2, 4096, 3, 4)),
            patch.object(inventory.sqlite3, "connect", return_value=connection),
        ):
            with self.assertRaisesRegex(inventory.Refuse, "statistics source is unqualified"):
                inventory.inspect(self.path)
        connection.close.assert_called_once_with()

    def test_dangling_sidecar_symlink_refuses(self):
        for suffix in ('-wal', '-shm', '-journal'):
            sidecar = Path(str(self.path) + suffix)
            sidecar.symlink_to(self.path.parent / 'missing')
            with self.assertRaises(inventory.Refuse):
                inventory.inspect(self.path)
            self.assertTrue(sidecar.is_symlink())
            sidecar.unlink()

    def test_indexes_attributed_to_tables_and_totals_not_double_counted(self):
        with sqlite3.connect(self.path) as db:
            db.execute('CREATE TABLE wide (id INTEGER PRIMARY KEY, payload TEXT UNIQUE)')
            db.executemany('INSERT INTO wide(payload) VALUES (?)', [(str(i) + 'x' * 1500,) for i in range(40)])
        before = hashlib.sha256(self.path.read_bytes()).hexdigest()
        report = inventory.inspect(self.path)
        owners = {r['table']: r for r in report['tables']}
        self.assertEqual(report['tables'][0]['table'], 'wide')
        self.assertGreater(owners['wide']['index_bytes'], 0)
        self.assertGreater(owners['wide']['table_bytes'], 0)
        self.assertEqual(sum(r['total_bytes'] for r in report['tables']) + report['unattributed_bytes'], report['object_bytes'])
        self.assertEqual(report['object_bytes'] + report['free_bytes'], report['pages'] * report['page_size'])
        self.assertTrue(any(r['name'].startswith('sqlite_autoindex_wide') and r['owner_table'] == 'wide' for r in report['objects']))
        self.assertEqual(hashlib.sha256(self.path.read_bytes()).hexdigest(), before)
        self.assertNotIn('x' * 1500, json.dumps(report))

    def test_without_rowid_and_free_pages_are_not_index_or_table_guesswork(self):
        with sqlite3.connect(self.path) as db:
            db.execute('CREATE TABLE compact (key TEXT PRIMARY KEY, value TEXT) WITHOUT ROWID')
            db.execute('CREATE INDEX compact_value ON compact(value)')
            db.executemany('INSERT INTO compact VALUES (?, ?)', [(str(i), 'v' * 1500) for i in range(60)])
            db.execute('DELETE FROM compact')
        report = inventory.inspect(self.path)
        owner = next(r for r in report['tables'] if r['table'] == 'compact')
        self.assertGreater(owner['index_bytes'], 0)
        self.assertGreater(owner['table_bytes'], 0)
        self.assertGreater(report['free_bytes'], 0)
        self.assertEqual(sum(r['total_bytes'] for r in report['tables']) + report['unattributed_bytes'] + report['free_bytes'], report['pages'] * report['page_size'])

    def test_same_named_trigger_does_not_duplicate_storage_rows(self):
        with sqlite3.connect(self.path) as db:
            db.execute('CREATE TRIGGER retained AFTER INSERT ON retained BEGIN SELECT 1; END')
        report = inventory.inspect(self.path)
        self.assertEqual(report['object_bytes'] + report['free_bytes'], report['pages'] * report['page_size'])
        self.assertEqual(report['unattributed_bytes'], 0)
        self.assertTrue(all(r['object_type'] in ('table', 'index') for r in report['objects']))
