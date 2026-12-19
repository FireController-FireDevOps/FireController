import fcntl
import json
import re
import unittest
from unittest.mock import Mock, patch
import os
import shutil
import subprocess
import sys
import time
import prepare_rehearsal
from rehearsal_storage_test_fixture import supply_scoped_policy
import prepare_successor
import contextlib
import hashlib
import io
from test_rehearsal_operation import RehearsalFixture
import bounded_rehearsal as bounded
from artifact_retention import Refuse
from artifact_test_fixtures import captured_report


class BoundedProofChecks(unittest.TestCase):
    def test_disposition_intent_lookup_requires_proven_absence(self):
        import errno

        path = Mock()
        self.assertTrue(bounded._disposition_intent_present(path))
        path.lstat.side_effect = FileNotFoundError(errno.ENOENT, 'missing')
        self.assertFalse(bounded._disposition_intent_present(path))
        path.lstat.side_effect = OSError(errno.EIO, 'lookup unavailable')
        with self.assertRaises(OSError) as error:
            bounded._disposition_intent_present(path)
        self.assertEqual(error.exception.errno, errno.EIO)

    def test_source_lease_setup_transfers_or_closes_only_its_owned_descriptor(self):
        from types import SimpleNamespace
        import stat

        path = Mock()
        path.is_absolute.return_value = True
        path.resolve.return_value = path
        identity = SimpleNamespace(st_dev=1, st_ino=2, st_uid=3, st_mode=stat.S_IFREG | 0o600)
        changed = SimpleNamespace(**{**vars(identity), "st_ino": 4})
        path.lstat.return_value = identity
        for observed, file_error, expected in (
            (OSError("fixture stat unavailable"), None, OSError),
            (identity, OSError("fixture wrapping unavailable"), OSError),
            (changed, None, Refuse),
            (identity, None, None),
        ):
            with (self.subTest(expected=expected), patch.object(bounded, "Path", return_value=path),
                  patch.object(bounded, "os") as fake):
                fake.open.return_value = 17
                fake.fstat.side_effect = observed if isinstance(observed, OSError) else None
                fake.fstat.return_value = observed
                fake.fdopen.side_effect = file_error
                if expected is None:
                    self.assertIs(bounded.open_source_lease("/fixture/source", 3), fake.fdopen.return_value)
                    fake.fdopen.assert_called_once_with(17, "r+")
                    fake.close.assert_not_called()
                else:
                    with self.assertRaises(expected):
                        bounded.open_source_lease("/fixture/source", 3)
                    fake.close.assert_called_once_with(17)

    def test_directory_inventory_checks_at_most_two_names(self):
        from types import SimpleNamespace

        entries = Mock()
        iterator = Mock()
        iterator.__next__ = Mock(side_effect=[
            SimpleNamespace(name='fixture'), SimpleNamespace(name='extra'), AssertionError('extra read'),
        ])
        entries.__enter__ = Mock(return_value=iterator)
        entries.__exit__ = Mock(return_value=False)
        with patch.object(bounded.operation.os, 'scandir', return_value=entries):
            self.assertFalse(bounded.operation.directory_has_only('/inert', 'fixture'))
        self.assertEqual(iterator.__next__.call_count, 2)

    def test_settlement_requires_the_exact_stored_intent(self):
        from pathlib import PurePosixPath

        work = PurePosixPath('/fixture/work')
        intent = {'operation': 'work'}
        with patch.object(bounded.failed_equivalent, 'read_record', return_value=intent) as read:
            bounded.require_stored_success_intent(work, intent)
        read.assert_called_once_with(work / bounded.SUCCESS_INTENT)
        with (patch.object(bounded.failed_equivalent, 'read_record', return_value={}),
              self.assertRaisesRegex(Refuse, 'intent changed')):
            bounded.require_stored_success_intent(work, intent)
        with (patch.object(bounded.failed_equivalent, 'read_record', side_effect=FileNotFoundError),
              self.assertRaisesRegex(Refuse, 'intent is unavailable')):
            bounded.require_stored_success_intent(work, intent)

    def test_canonical_report_requires_original_inode_and_both_hashes(self):
        import stat
        from types import SimpleNamespace

        pins = {'report_identity': [1, 2], 'report_hashes': ['bytes', 'logical']}
        exact = SimpleNamespace(st_mode=stat.S_IFREG, st_dev=1, st_ino=2, st_nlink=1)
        wrong = SimpleNamespace(st_mode=stat.S_IFREG, st_dev=1, st_ino=3, st_nlink=1)
        work, canonical = Mock(), Mock()
        work.__truediv__ = Mock(return_value=canonical)
        for infos, hashes, message in (
            ([exact, exact], ('bytes', 'logical'), None),
            ([wrong], ('bytes', 'logical'), 'identity changed'),
            ([exact], ('other', 'logical'), 'proof changed'),
            ([exact], ('bytes', 'other'), 'proof changed'),
            ([exact, wrong], ('bytes', 'logical'), 'identity changed'),
        ):
            with (self.subTest(infos=infos, hashes=hashes),
                  patch.object(bounded.operation, 'file_identity', side_effect=lambda info: info.st_ino),
                  patch.object(bounded.operation, 'checked_report', return_value=hashes) as checked):
                canonical.lstat.side_effect = infos
                if message is None:
                    bounded.require_canonical_report(work, 'revision', pins)
                    checked.assert_called_once_with(canonical, 'revision')
                else:
                    with self.assertRaisesRegex(Refuse, message):
                        bounded.require_canonical_report(work, 'revision', pins)


class BoundedFixture(RehearsalFixture):
    def setUp(self):
        super().setUp()
        self.budget = self.base / 'budget'
        self.source_lock = self.base / 'source-lock'
        for path in (self.budget, self.source_lock):
            path.touch(mode=0o600)

    def bounded(self, **changes):
        return bounded.execute(budget_lease=self.budget, source_lease=self.source_lock,
                               **dict(self.args, **changes))


class BoundedTests(BoundedFixture, unittest.TestCase):
    def test_legacy_custody_ignores_only_harmless_lease_spelling(self):
        canonical = {'root_identity': [1, 2],
                     'leases': [['/srv/fc/budget', 1, 3], ['/srv/fc/source', 1, 4],
                                ['/srv/fc/consumer', 1, 5]]}
        original = dict(canonical, leases=[*canonical['leases'][:2],
                                         ['/srv//fc/./consumer', 1, 5]])
        self.assertEqual(bounded._lexical_recovery_custody(original), canonical)
        self.assertEqual(original['leases'][-1][0], '/srv//fc/./consumer')
        proof = {
            'version': 1, 'bounded_custody': original,
            'data_identity': [1, 6], 'mount_identity': [7, 1, 2],
        }
        self.assertEqual(bounded._lexical_failure_provenance(proof),
                         dict(proof, bounded_custody=canonical))
        self.assertEqual(proof['bounded_custody'], original)
        for lease in (['/srv/fc/sub/../consumer', 1, 5], ['/srv/fc/consumer', 1, 9]):
            other = dict(canonical, leases=[*canonical['leases'][:2], lease])
            self.assertNotEqual(bounded._lexical_recovery_custody(other), canonical)

    def test_scoped_report_command_recovers_durable_handoff_and_refuses_replay(self):
        self.assert_scoped_report_command_recovers_durable_handoff_and_refuses_replay(False)

    def test_scoped_supervisor_report_recovers_durable_handoff_without_relaunch(self):
        self.assert_scoped_report_command_recovers_durable_handoff_and_refuses_replay(True)

    def test_scoped_report_retires_original_launcher_before_first_link(self):
        self.assert_scoped_report_command_recovers_durable_handoff_and_refuses_replay(True, before_launcher=True)

    def test_scoped_report_explicitly_prepares_equivalent_disposition_without_removing_output(self):
        self.assert_scoped_report_command_recovers_durable_handoff_and_refuses_replay(
            False, prepare_disposition=True)

    def assert_scoped_report_command_recovers_durable_handoff_and_refuses_replay(
            self, supervised, before_launcher=False, prepare_disposition=False):
        from rehearsal_storage_contract import prepare_report_handoff, report_mount_identity, resume_report_handoff
        import supervised_failure as supervisor
        op = bounded.operation
        work = self.root / 'first'
        work.mkdir(mode=0o700)
        data, scoped_output = (work / name for name in ('data', 'output'))
        data.mkdir(mode=0o700)
        scoped_output.mkdir(mode=0o700)
        database = data / 'firecontroller.sqlite'
        shutil.copyfile(self.source, database)
        staged = scoped_output / 'rehearsal.json'
        op.new_json(staged, dict(state='passed', source_revision=self.args['revision'],
            harness='candidate-specific-schema-init-v1', existing_table_counts_unchanged=True,
            existing_table_logical_digests_unchanged=True, provider_workers_constructed=False,
            tables={'ordinary': {'rows': 2, 'sha256': 'd'*64}}))
        with bounded.bounded_custody(self.root, budget_lease=self.budget, source_lease=self.source_lock,
                                    source_lease_uid=None, lease=self.lease, readonly_consumer=True) as held:
            lease_id = bounded.failed_equivalent.identity(self.lease)
            started = dict(version=1, kind='replayable-rehearsal-not-enrolled', operation='first',
                root=str(self.root), lease_identity=lease_id, source_path=str(self.source),
                source_sha256=self.hash(self.source), runner_path=str(self.runner), runner_sha256=self.hash(self.runner),
                source_revision=self.args['revision'])
            op.new_json(work / 'started.json', started)
            result = dict(mount_identity=report_mount_identity(self.root))
            if supervised:
                command = supervisor.scoped_report_command(work, self.lease, self.lease.lstat())
                unit = supervisor.unit_for(work)
                invocation = "a" * 32
                launcher = (f"Running as unit: {unit}; invocation ID: {invocation}\n"
                            "Finished with result: success\n"
                            "Main processes terminated with: code=exited/status=0\n").encode()
                witness = supervisor.checked_scoped_report_supervisor_witness(
                    work, invocation, supervisor.scoped_report_command_sha256(command), ":1.42",
                    "/system.slice/" + unit, [42, 24], [42, 24], 0, launcher)
                result["supervisor_witness"] = witness
            if before_launcher:
                wrapper = work / "write-scope"
                wrapper.write_bytes(b"original synthetic launcher")
                info = wrapper.stat()
                result.update(launcher_sha256=self.hash(wrapper), launcher_identity=[info.st_dev, info.st_ino])
            _, _, pins = prepare_report_handoff(work, self.args['revision'], started, dict(mode='supervised' if supervised else 'foreground',
                exit_code=0, finished_at=time.time(), bounded_custody=bounded.report_custody(self.root, held),
                data_identity=bounded.failed_equivalent.identity(data),
                output_identity=bounded.failed_equivalent.identity(database), output_sha256=self.hash(database), **result), lambda: None)
            if not before_launcher:
                canonical = work / 'rehearsal.json'
                with patch.object(op, 'sync_directory', side_effect=OSError('interrupted before link')):
                    with self.assertRaisesRegex(Refuse, 'handoff remains incomplete'):
                        resume_report_handoff(work, self.args['revision'], **pins, require_current=lambda: None)
                self.assertTrue(staged.exists())
                self.assertFalse(canonical.exists())
                with patch.object(op, 'sync_directory', side_effect=[None, OSError('interrupted after link')]):
                    with self.assertRaisesRegex(Refuse, 'handoff remains incomplete'):
                        resume_report_handoff(work, self.args['revision'], **pins, require_current=lambda: None)
        canonical = work / 'rehearsal.json'
        original_inode = staged.stat().st_ino
        if not before_launcher:
            self.assertEqual(canonical.stat().st_ino, original_inode)
        cli = ['bounded_rehearsal.py', '--settle-scoped-report', '--operation', 'first', '--root', str(self.root),
               '--source-lease', str(self.source_lock), '--budget-lease', str(self.budget), '--lease', str(self.lease)]
        if prepare_disposition:
            cli.insert(1, '--prepare-equivalent-disposition')
        def assert_original_launcher():
            if before_launcher:
                wrapper = work / 'write-scope'
                current = wrapper.lstat()
                self.assertEqual([current.st_dev, current.st_ino], result['launcher_identity'])
                self.assertEqual(wrapper.read_bytes(), b'original synthetic launcher')

        with patch.object(sys, 'argv', cli), patch.object(op, 'execute') as rerun:
            wrong_lock = self.base / 'wrong-lock'
            wrong_lock.touch(mode=0o600)
            with captured_report(), patch.object(sys, 'argv', cli[:cli.index('--budget-lease')+1] + [str(wrong_lock)] + cli[-2:]):
                with self.assertRaisesRegex(Refuse, 'custody changed'):
                    bounded.main()
            assert_original_launcher()
            self.assertTrue(staged.exists())
            self.assertFalse((work / 'terminal.json').exists())
            with patch("rehearsal_storage_contract.report_mount_identity", return_value=result["mount_identity"] + 1):
                with captured_report(), self.assertRaisesRegex(Refuse, "scoped report mount changed"):
                    bounded.main()
            assert_original_launcher()
            if supervised:
                with patch.object(supervisor, "scoped_report_command_sha256", return_value="0" * 64):
                    with captured_report(), self.assertRaisesRegex(Refuse, "original scoped supervisor report witness changed"):
                        bounded.main()
                assert_original_launcher()
                self.assertTrue(staged.exists())
                self.assertFalse((work / 'terminal.json').exists())
            original_link = os.link
            def prove_launcher_retired(source, destination, **kwargs):
                if destination == canonical:
                    self.assertFalse((work / 'write-scope').exists())
                return original_link(source, destination, **kwargs)
            with patch('rehearsal_storage_contract.os.link', side_effect=prove_launcher_retired) as link, \
                    captured_report() as printed:
                bounded.main()
                printed.seek(0)
                report = json.load(printed)
            if before_launcher:
                self.assertTrue(any(call.args[1] == canonical for call in link.call_args_list))
            self.assertEqual(report['state'], 'passed')
            self.assertFalse(staged.exists())
            self.assertEqual(canonical.stat().st_ino, original_inode)
            self.assertFalse((work / 'write-scope').exists())
            self.assertTrue(database.exists())
            self.assertEqual((work / bounded.SUCCESS_INTENT).exists(), prepare_disposition)
            self.assertFalse((work / bounded.SUCCESS_RECEIPT).exists())
            if prepare_disposition:
                self.assertEqual(report['retention'],
                                 'equivalent_disposition_prepared')
            receipt = (work / 'terminal.json').read_bytes()
            with captured_report(), self.assertRaises(FileNotFoundError):
                bounded.main()
            self.assertEqual((work / 'terminal.json').read_bytes(), receipt)
            rerun.assert_not_called()

    def test_scoped_failure_command_only_resumes_exact_owned_scaffold(self):
        self.assert_scoped_failure_command(supervised=False)

    def test_supervised_failure_command_refuses_lost_witness_and_resumes_exact_one(self):
        self.assert_scoped_failure_command(supervised=True)

    def assert_scoped_failure_command(self, *, supervised):
        from pathlib import Path
        import supervised_failure as supervisor
        from rehearsal_storage_contract import bounded_failure_provenance, publish_scoped_launch_failure

        op = bounded.operation
        work = self.root / "first"
        work.mkdir(mode=0o700)
        for name in ("data", "output", "tmp"):
            (work / name).mkdir(mode=0o700)
        data = work / "data"
        database = data / "firecontroller.sqlite"
        shutil.copyfile(self.source, database)
        retained_database = database.read_bytes()
        launcher = work / "write-scope"
        launcher.write_bytes(b"synthetic scaffold")
        sha = self.hash(launcher)
        policy = dict(abi="fc-rehearsal-storage-v1", aggregate_bytes=48 * 1024**2,
                      protected_root=str(self.base), launcher=str(self.runner),
                      launcher_sha256=sha, qualified_runner_sha256=self.hash(self.runner))
        path = self.base / "storage-policy.json"
        op.new_json(path, policy)

        @contextlib.contextmanager
        def synthetic_mount(root, **kwargs):
            fd = os.open(root, os.O_RDONLY | os.O_DIRECTORY)
            try:
                yield fd
            finally:
                os.close(fd)

        unit = supervisor.unit_for(work)
        manager = dict(LoadState="loaded", ActiveState="failed", SubState="failed", InvocationID="b"*32,
                       ControlGroup="", MainPID="0", ControlPID="0", Result="exit-code", ExecMainStatus="42")
        with bounded.bounded_custody(
            self.root, budget_lease=self.budget, source_lease=self.source_lock,
            source_lease_uid=None, lease=self.lease, readonly_consumer=True,
        ) as held, synthetic_mount(self.root) as fd:
            started = dict(version=1, kind="replayable-rehearsal-not-enrolled", operation="first",
                root=str(self.root), lease_identity=bounded.failed_equivalent.identity(self.lease),
                source_path=str(self.source), source_sha256=self.hash(self.source),
                runner_path=str(self.runner), runner_sha256=self.hash(self.runner),
                source_revision=self.args["revision"])
            op.new_json(work / "started.json", started)
            evidence = dict(started, state="failed_foreground_reaped", exit_code=42,
                finished_at=time.time(), work_identity=bounded.failed_equivalent.identity(work),
                output_identity=bounded.failed_equivalent.identity(database), output_sha256=self.hash(database))
            def current():
                self.assertEqual(
                    bounded_failure_provenance(
                        self.root, data, fd, bounded.report_custody(self.root, held), held[-1][1],
                    ),
                    proof,
                )

            if supervised:
                binding = dict(version=1, unit=unit, work=str(work), work_identity=supervisor.ident(work),
                               lease=str(self.lease), lease_identity=supervisor.ident(self.lease), command_sha256="c"*64)
                observed = dict(binding, invocation=manager["InvocationID"], cgroup="/system.slice/"+unit)
                op.new_json(work / "supervisor-start.json", binding)
                op.new_json(work / "supervisor-observed.json", observed)
                with patch.object(supervisor, "properties", return_value=manager):
                    witness = supervisor.qualify_failure(work, self.lease, held[-1][1], observed, 42)
                evidence = dict(started, state="qualified_supervised_failure_evidence_only", exit_code=42,
                                supervisor=witness, output_identity=bounded.failed_equivalent.identity(database),
                                output_sha256=self.hash(database))

                def current():
                    supervisor.revalidate_qualified_failure(work, self.lease, held[-1][1], witness, 42)

            proof = bounded_failure_provenance(self.root, data, fd, bounded.report_custody(self.root, held), held[-1][1])
            if not supervised:
                def current():
                    self.assertEqual(bounded_failure_provenance(
                        self.root, data, fd, bounded.report_custody(self.root, held), held[-1][1]), proof)
            unlink = Path.unlink
            def interrupted(target, *args, **kwargs):
                if target == launcher:
                    raise OSError("fixture interrupted before launcher removal")
                return unlink(target, *args, **kwargs)
            with patch.object(Path, "unlink", interrupted), patch.object(supervisor, "properties", return_value=manager), self.assertRaisesRegex(Refuse, "scoped failure cleanup remains unresolved"):
                publish_scoped_launch_failure(work, sha, evidence, recovery=proof, require_current=current)
        self.assertTrue((work / "scoped-failure-intent.json").is_file())
        self.assertTrue(launcher.is_file())
        self.assertFalse((work / "output").exists())
        cli = ["bounded_rehearsal.py", "--settle-scoped-failure", "--operation", "first",
               "--root", str(self.root), "--source-lease", str(self.source_lock),
               "--budget-lease", str(self.budget), "--lease", str(self.lease),
               "--storage-policy-file", str(path)]
        wrong = self.base / "wrong-lock"
        wrong.touch(mode=0o600)
        mismatched = [str(wrong) if token == str(self.budget) else token for token in cli]
        completion = work / ("supervised-failure.json" if supervised else "failure.json")
        with patch("rehearsal_storage.inspect_candidate", synthetic_mount), patch.object(op, "execute") as rerun:
            if supervised:
                for later in (dict(manager, LoadState="not-found"), dict(manager, InvocationID="d"*32)):
                    with (patch.object(sys, "argv", cli),
                          patch.object(supervisor, "properties", side_effect=(manager, manager, later)),
                          captured_report(), self.assertRaisesRegex(Refuse, "exact supervised failure no longer observable")):
                        bounded.main()
                    self.assertTrue(launcher.exists())
                    self.assertFalse(completion.exists())
            else:
                def publish_with_unavailable_mount(*args, **kwargs):
                    # Model an unavailable recheck after recovery preflight.
                    with patch("rehearsal_storage_contract.require_pinned_root",
                               side_effect=Refuse("fixture mount check unavailable")) as mount_check:
                        try:
                            return publish_scoped_launch_failure(*args, **kwargs)
                        finally:
                            mount_check.assert_called_once()

                with (patch.object(sys, "argv", cli),
                      patch("rehearsal_storage_contract.publish_scoped_launch_failure",
                            side_effect=publish_with_unavailable_mount),
                      captured_report(), self.assertRaisesRegex(Refuse, "fixture mount check unavailable")):
                    bounded.main()
                self.assertTrue(launcher.exists())
                self.assertTrue((work / "scoped-failure-intent.json").is_file())
                self.assertFalse(completion.exists())
            with captured_report(), patch.object(sys, "argv", mismatched), self.assertRaisesRegex(Refuse, "custody changed"):
                bounded.main()
            self.assertTrue(launcher.exists())
            self.assertFalse(completion.exists())
            with (patch.object(sys, "argv", cli),
                  patch.object(supervisor, "properties", return_value=manager), captured_report() as printed):
                bounded.main()
                printed.seek(0)
                report = json.load(printed)
            self.assertEqual(report["state"], evidence["state"])
            rerun.assert_not_called()
        self.assertFalse(launcher.exists())
        self.assertEqual(json.loads(completion.read_bytes()), evidence)
        self.assertFalse((work / "scoped-failure-intent.json").exists())
        self.assertEqual(database.read_bytes(), retained_database)

    def test_supervised_success_scaffolding_is_kept_and_permits_next_copy(self):
        import shutil

        def modeled_supervised(**options):
            work = self.root / options['operation']
            work.mkdir(mode=0o700)
            (work / 'data').mkdir(mode=0o700)
            (work / 'dev').mkdir(mode=0o700)
            (work / 'tmp').mkdir(mode=0o700)
            (work / 'artifact.lease').touch(mode=0o600)
            shutil.copyfile(self.source, work / 'data/firecontroller.sqlite')
            shutil.copyfile(self.runner, work / 'migration-runner')
            for record in ('supervisor-start.json', 'started.json', 'rehearsal.json'):
                bounded.operation.new_json(work / record, {})
            lease = self.lease.stat()
            bounded.operation.new_json(work / 'terminal.json', {
                'lease_identity': [lease.st_dev, lease.st_ino], 'output_sha256': self.hash(self.source),
            })
            with self.lease.open() as other, self.assertRaises(BlockingIOError):
                fcntl.flock(other, fcntl.LOCK_SH | fcntl.LOCK_NB)
            return {'state': 'passed'}

        with patch.object(bounded.operation, 'execute', side_effect=modeled_supervised):
            self.assertEqual(self.bounded(supervised=True)['retention'], 'verified_equivalent_output_removed')
            work = self.root / 'first'
            self.assertTrue((work / 'supervisor-start.json').exists())
            self.assertFalse((work / 'migration-runner').exists())
            self.assertFalse((work / 'data/firecontroller.sqlite').exists())
            bounded.admit(self.root)
            self.bounded(supervised=True, operation='next')
            (work / 'dev' / 'unresolved').touch()
            with self.assertRaisesRegex(Refuse, 'unresolved rehearsal directory'):
                bounded.admit(self.root)

    def test_disposal_checks_original_leases_before_unlink(self):
        self.set_runner(self.code.replace(" db.execute('PRAGMA user_version=7')", ' pass'))
        identity = bounded.failed_equivalent.identity
        execute = bounded.operation.execute
        for number, path in enumerate((self.lease, self.budget, self.source_lock)):
            name = f'op{number}'
            with self.subTest(path=path):
                root = self.root / name
                root.mkdir(mode=0o700)
                finished = False

                def run(*args, **kwargs):
                    nonlocal finished
                    result = execute(*args, **kwargs)
                    finished = True
                    return result

                def read_identity(candidate):
                    return [-1, -1] if finished and candidate == path else identity(candidate)

                with (patch.object(bounded.operation, 'execute', side_effect=run),
                      patch.object(bounded.failed_equivalent, 'identity', side_effect=read_identity),
                      self.assertRaisesRegex(Refuse, 'custody lease replaced')):
                    self.bounded(root=root, operation='first')
                self.assertTrue(finished)
                self.assertTrue((root / 'first/data/firecontroller.sqlite').exists())
                self.assertFalse((root / 'first/equivalent-output-disposal.json').exists())

    def test_reserves_last_receipt_slot_before_invocation(self):
        for index in range(bounded.MAX_RECEIPTS - 1):
            work = self.root / f'settled-{index}'
            work.mkdir()
            (work / bounded.supervised_equivalent.RECEIPT).touch()
        with patch.object(bounded.supervised_equivalent, 'verify_disposed'):
            bounded.admit(self.root, reserve_new=True)
            work = self.root / 'settled-last'
            work.mkdir()
            (work / bounded.supervised_equivalent.RECEIPT).touch()
            bounded.admit(self.root)  # Reading a full inventory remains valid.
            with patch.object(bounded.operation, 'execute') as launch, self.assertRaisesRegex(Refuse, 'receipt budget'):
                self.bounded()
            launch.assert_not_called()
            self.assertFalse((self.root / 'first').exists())

    def test_unique_output_bounds_next_run(self):
        result = self.bounded()
        self.assertEqual(result['retention'], 'explicit_disposition_required')
        before = (self.root/'first/data/firecontroller.sqlite').read_bytes()
        with self.assertRaisesRegex(Refuse, 'explicit disposition'):
            self.bounded(operation='second')
        self.assertFalse((self.root/'second').exists())
        self.assertEqual((self.root/'first/data/firecontroller.sqlite').read_bytes(), before)

    def test_equivalent_output_only_removed(self):
        self.set_runner(self.code.replace(" db.execute('PRAGMA user_version=7')", ' pass'))
        for name in ('first', 'second'):
            result = self.bounded(operation=name)
            self.assertEqual(result['retention'], 'verified_equivalent_output_removed')
            self.assertFalse((self.root/name/'data/firecontroller.sqlite').exists())
            self.assertFalse((self.root/name/'migration-runner').exists())
            self.assertTrue((self.root/name/'terminal.json').exists())
        self.assertEqual(self.source.read_bytes(), self.original)

    def test_consumer_cannot_enter_between_execution_and_disposition(self):
        settle = bounded.settle_success
        dispose = bounded.failed_equivalent.dispose

        def probe_during(real):
            def check(*args, **kwargs):
                # A distinct open description at the actual disposal entry.
                with self.lease.open() as other, self.assertRaises(BlockingIOError):
                    fcntl.flock(other, fcntl.LOCK_SH | fcntl.LOCK_NB)
                return real(*args, **kwargs)
            return check

        with patch.object(bounded, 'settle_success', side_effect=probe_during(settle)) as success, \
                patch.object(bounded.failed_equivalent, 'dispose', side_effect=probe_during(dispose)) as failure:
            self.set_runner(self.code.replace(" db.execute('PRAGMA user_version=7')", ' pass'))
            self.assertEqual(self.bounded()['retention'], 'verified_equivalent_output_removed')
            self.set_runner('raise SystemExit(7)')
            with self.assertRaises(bounded.operation.KnownForegroundFailure):
                self.bounded(operation='failed', discard_failed_equivalent=True)
            success.assert_called_once()
            failure.assert_called_once()
            bounded.admit(self.root)
        with self.lease.open() as other:
            fcntl.flock(other, fcntl.LOCK_SH | fcntl.LOCK_NB)

    def test_failed_report_must_be_bounded_before_disposal_and_on_admission(self):
        for name, command in (
            ('oversized', "p.write_bytes(b'x' * " + str(bounded.operation.MAX_REPORT+1) + ")"),
            ('directory', 'p.mkdir()'),
            ('hardlink', 'p.hardlink_to(source)'),
        ):
            with self.subTest(name=name):
                work = self.root / name
                work.mkdir(mode=0o700)
                source = self.base / ('unrelated-' + name)
                source.touch()
                self.set_runner("from pathlib import Path; p=Path('rehearsal.json'); source=Path("
                                + repr(str(source)) + "); " + command + "; raise SystemExit(7)")
                with self.assertRaises(bounded.operation.KnownForegroundFailure) as failure:
                    self.bounded(root=work, discard_failed_equivalent=True)
                self.assertIsInstance(failure.exception.__cause__, Refuse)
                self.assertRegex(str(failure.exception.__cause__), 'unsafe retained failure report')
                self.assertTrue((work / 'first/data/firecontroller.sqlite').is_file())
                self.assertFalse((work / 'first/failed-disposal-intent.json').exists())

        self.set_runner('raise SystemExit(7)')
        good = self.root / 'good'
        good.mkdir(mode=0o700)
        with self.assertRaises(bounded.operation.KnownForegroundFailure):
            self.bounded(root=good, discard_failed_equivalent=True)
        bounded.admit(good)
        report = good / 'first/rehearsal.json'
        report.write_bytes(b'x' * (bounded.operation.MAX_REPORT+1))
        with self.assertRaisesRegex(Refuse, 'unsafe retained failure report'):
            bounded.admit(good)

    def test_completed_read_uses_same_bound_before_hashing(self):
        from pathlib import Path

        execute=bounded.operation.execute
        limit=64*1024
        def completed(**args):
            result=execute(**args)
            (self.root/'first/data/firecontroller.sqlite').write_bytes(b'x'*(limit+1))
            return result
        fdopen = bounded.operation.os.fdopen
        os_read = bounded.operation.os.read
        path_open = Path.open
        output = self.root / 'first/data/firecontroller.sqlite'
        opened = []

        def watched_fdopen(fd, *args, **kwargs):
            source = fdopen(fd, *args, **kwargs)
            if args and args[0] == 'rb' and output.exists():
                info = output.stat()
                observed = bounded.operation.os.fstat(fd)
                if (info.st_dev, info.st_ino, info.st_size) == (observed.st_dev, observed.st_ino, limit + 1):
                    source.read = Mock(side_effect=AssertionError('oversized output reached a read'))
                    source.readinto = Mock(side_effect=AssertionError('oversized output reached a readinto'))
                    opened.extend((source.read, source.readinto))
            return source

        def watched_read(fd, *args, **kwargs):
            if output.exists():
                info = output.stat()
                observed = bounded.operation.os.fstat(fd)
                if (info.st_dev, info.st_ino, info.st_size) == (observed.st_dev, observed.st_ino, limit + 1):
                    raise AssertionError('oversized output reached a raw read')
            return os_read(fd, *args, **kwargs)

        def watched_path_open(path, mode='r', *args, **kwargs):
            if path == output and mode.startswith('r') and output.exists() and output.stat().st_size == limit + 1:
                raise AssertionError('oversized output reached a path-based read')
            return path_open(path, mode, *args, **kwargs)

        with (patch.object(bounded.operation,'execute',side_effect=completed),
              patch.object(bounded.operation.os,'fdopen',side_effect=watched_fdopen),
              patch.object(bounded.operation.os,'read',side_effect=watched_read),
              patch.object(Path, 'open', new=watched_path_open)):
            with self.assertRaisesRegex(Refuse,'unsafe or oversized'):
                self.bounded(max_database_bytes=limit)
        for read in opened:
            read.assert_not_called()
        self.assertFalse((self.root/'first/equivalent-output-disposal.json').exists())

    def test_same_workspace_serializes_distinct_lease_sets_through_disposition(self):
        self.set_runner(self.code.replace(" db.execute('PRAGMA user_version=7')", ' pass'))
        alternative = [self.base / name for name in ('other-budget', 'other-source', 'other-consumer')]
        for lease in alternative:
            lease.touch(mode=0o600)
        competing = dict(self.args, budget_lease=alternative[0], source_lease=alternative[1],
                         lease=alternative[2], operation='second')
        actual_admit = bounded.admit
        settle = bounded.settle_success

        def check_root_lock():
            with self.assertRaises(BlockingIOError):
                bounded.execute(**competing)
            self.assertFalse((self.root / 'second').exists())

        def admit(root, **kwargs):
            check_root_lock()
            return actual_admit(root, **kwargs)

        def finish(*args, **kwargs):
            check_root_lock()
            return settle(*args, **kwargs)

        with (patch.object(bounded, 'admit', side_effect=admit) as admission,
              patch.object(bounded, 'settle_success', side_effect=finish) as disposition):
            self.assertEqual(self.bounded()['retention'], 'verified_equivalent_output_removed')
        admission.assert_called_once()
        disposition.assert_called_once()
        self.assertEqual(bounded.execute(**competing)['retention'], 'verified_equivalent_output_removed')

    def test_busy_locks_do_not_allocate(self):
        for path in (self.budget, self.source_lock, self.lease):
            with path.open() as fd:
                fcntl.flock(fd, fcntl.LOCK_EX|fcntl.LOCK_NB)
                with self.assertRaises(BlockingIOError):
                    self.bounded()
            self.assertFalse((self.root/'first').exists())

    def test_failed_output_blocks_next(self):
        self.set_runner(self.code+'\nraise SystemExit(1)\n')
        with self.assertRaisesRegex(Refuse, "rehearsal failed"):
            self.bounded()
        with self.assertRaisesRegex(Refuse, 'explicit disposition'):
            self.bounded(operation='second')
        self.assertFalse((self.root/'second').exists())

    def test_unknown_entries_and_unsafe_mode_refused(self):
        with self.assertRaisesRegex(Refuse, 'forbids'):
            self.bounded(discard_passed_output=True)
        (self.root/'unknown').touch()
        with self.assertRaisesRegex(Refuse, 'unknown'):
            self.bounded()

    def test_unexpected_file_blocks_reuse(self):
        self.set_runner(self.code.replace(" db.execute('PRAGMA user_version=7')", ' pass'))
        self.bounded()
        (self.root/'first/unknown').touch()
        with self.assertRaisesRegex(Refuse, 'unexpected'):
            self.bounded(operation='second')

    def test_source_phase_held_for_whole_runner(self):
        probe = f"""
import fcntl
from pathlib import Path
for lease in {list(map(str, (self.source_lock, self.budget)))!r}:
    with open(lease, 'rb') as competing:
        try:
            fcntl.flock(competing, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            pass
        else:
            raise RuntimeError('runner acquired independent custody unexpectedly')
"""
        # A real fixture runner exercises both competing opens while staged
        # under the public operation, rather than in the parent before launch.
        self.set_runner(probe + self.code)
        self.assertEqual(self.bounded()['state'], 'passed')
        self.assertTrue((self.root / 'first' / 'terminal.json').is_file())
        for path in (self.source_lock, self.budget):
            with path.open() as fd:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)

    def test_supervised_disposal_error_preserves_original_failure_and_is_not_retried(self):
        original = bounded.operation.KnownSupervisedFailure({'exit_code': 7})
        disposal_error = OSError('simulated disposal error')
        with (patch.object(bounded.operation, 'execute', side_effect=original) as launch,
              patch.object(bounded.supervised_equivalent, 'dispose', side_effect=disposal_error) as dispose,
              self.assertRaises(bounded.operation.KnownSupervisedFailure) as failure):
            self.bounded(supervised=True, discard_failed_equivalent=True)
        self.assertIs(failure.exception, original)
        self.assertIs(failure.exception.__cause__, disposal_error)
        launch.assert_called_once()
        dispose.assert_called_once()

    def test_foreign_source_owner_must_be_explicit(self):
        with self.assertRaisesRegex(Refuse, 'ownership'):
            bounded.execute(budget_lease=self.budget, source_lease=self.source_lock,
                            source_lease_uid=os.geteuid()+1, **self.args)
        self.assertFalse((self.root/'first').exists())

    def test_preparer_requires_explicit_mode(self):
        policy = dict(root=str(self.root), budget_lease=str(self.budget),
                      source_lease=str(self.source_lock), source_lease_uid=os.geteuid(),
                      source_owner_uid=os.geteuid(), lease=str(self.lease))
        with self.assertRaisesRegex(Refuse, "explicit bounded inputs or schema-unchanged mode required"):
            prepare_rehearsal.render({}, policy, self.base)
        config = {k:str(self.args[k]) for k in prepare_rehearsal.INPUTS}
        supply_scoped_policy(self.base, policy, config['runner_sha256'])
        script = prepare_rehearsal.render(dict(config, mode='bounded'), policy, self.base)
        compile(script, 'rehearse.py', 'exec')
        # Import the generated entrypoint solely from the temporary helper
        # closure. Stub execution: this checks imports, not a real launch.
        isolated = ("import sys; sys.path.insert(0, " + repr(str(self.base)) + "); "
                    "import bounded_rehearsal; bounded_rehearsal.execute=lambda **kw: {'loaded': True}; "
                    "exec(" + repr(script) + ")")
        import subprocess
        import sys
        loaded = subprocess.run([sys.executable, '-I', '-c', isolated],
                                check=True, capture_output=True, text=True, timeout=10)
        self.assertEqual(json.loads(loaded.stdout), {'loaded': True})

        self.assertIn('"supervised": true', script)
        self.assertIn(str(self.root), script)
        proof = dict(state='passed', storage_schema_unchanged=True, new_populated_rehearsal=False)
        skip = prepare_rehearsal.render(dict(mode='schema-unchanged', proof=proof), policy, self.base)
        self.assertNotIn('bounded_rehearsal', skip)
        compile(skip, 'rehearse.py', 'exec')

    def test_renderer_refuses_static_protected_path_overlap(self):
        import prepare_rehearsal

        policy = dict(root=str(self.root), budget_lease=str(self.budget),
                      source_lease=str(self.source_lock), source_lease_uid=os.geteuid(),
                      source_owner_uid=os.geteuid(), lease=str(self.lease))
        config = dict({k: str(self.args[k]) for k in prepare_rehearsal.INPUTS}, mode='bounded')
        supply_scoped_policy(self.base, policy, config['runner_sha256'])
        for field in ('source', 'runner', 'lease', 'launcher', 'protected_root'):
            for path in (self.root, self.root / 'nested'):
                with self.subTest(field=field, path=path):
                    changed_policy = dict(policy, storage_policy=dict(policy['storage_policy']))
                    changed_config = dict(config)
                    target = (changed_config if field in ('source', 'runner') else changed_policy
                              if field == 'lease' else changed_policy['storage_policy'])
                    target[field] = str(path)
                    named = field if field in ('source', 'runner', 'lease') else 'storage_policy.' + field
                    with self.assertRaisesRegex(Refuse, 'rehearsal root overlaps protected path: ' + re.escape(named) + '$'):
                        prepare_rehearsal.render(changed_config, changed_policy, self.base)
        compile(prepare_rehearsal.render(config, policy, self.base), 'rehearse.py', 'exec')

    def test_successor_mandatory_rehearsal_and_hashes(self):
        package = self.base/'package'
        package.mkdir()
        template = "from pathlib import Path\nR = Path('/old')\n"
        templates = {'image-next-template.py': template, 'rollout-next-template.py': template,
                     'image_layers.py': '# helper\n'}
        for name, body in templates.items():
            (package/name).write_text(body)
        policy = dict(root=str(self.root), budget_lease=str(self.budget),
                      source_lease=str(self.source_lock), source_lease_uid=os.geteuid(),
                      source_owner_uid=os.geteuid(), lease=str(self.lease))
        manifest = dict(source='a'*40, original_operation='/old', rehearsal_policy=policy,
                        sha256={n:hashlib.sha256(v.encode()).hexdigest() for n,v in templates.items()})
        (package/'manifest.json').write_text(json.dumps(manifest))
        target = self.base/'new'
        target.mkdir()
        with self.assertRaisesRegex(Refuse, "explicit bounded inputs or schema-unchanged mode required"):
            prepare_successor.prepare(package,target,{})
        self.assertEqual(list(target.iterdir()), [])
        proof=dict(state='passed',storage_schema_unchanged=True,new_populated_rehearsal=False)
        config = dict(mode='schema-unchanged', proof=proof)
        for source in (None, '', 1):
            with self.subTest(source=source):
                bad = dict(manifest)
                if source is None:
                    del bad['source']
                else:
                    bad['source'] = source
                (package/'manifest.json').write_text(json.dumps(bad))
                with self.assertRaisesRegex(ValueError, 'template source'):
                    prepare_successor.prepare(package,target,config)
                self.assertEqual(list(target.iterdir()), [])
        (package/'manifest.json').write_text(json.dumps(manifest))
        proof['measurement'] = float('inf')
        with self.assertRaisesRegex(Refuse, 'invalid schema-unchanged JSON proof'):
            prepare_successor.prepare(package,target,config)
        self.assertEqual(list(target.iterdir()), [])
        proof['measurement'] = 1.25
        result = prepare_successor.prepare(package,target,config)
        reported = subprocess.run([sys.executable, '-I', str(target/'rehearse.py')],
                                  capture_output=True, check=True, timeout=10)
        self.assertEqual(json.loads(reported.stdout), proof)
        for broken in ('os.close(1)', 'os.dup2(os.open(os.devnull, os.O_RDONLY), 1)',
                       'os.write = lambda _fd, _buffer: 0'):
            with self.subTest(stdout=broken):
                closed = subprocess.run(
                    [sys.executable, '-I', '-c', f'import os, runpy, sys; {broken}; runpy.run_path(sys.argv[1])',
                     str(target/'rehearse.py')], capture_output=True, timeout=10)
                self.assertNotEqual(closed.returncode, 0)
                self.assertIn(b'could not be reported', closed.stderr)
        self.assertEqual(result['rehearsal_mode'], 'schema-unchanged')
        self.assertEqual(set(result['outputs']), {'image.py','rollout.py','image_layers.py','rehearse.py'})
        with self.assertRaisesRegex(ValueError, 'exists'):
            prepare_successor.prepare(package,target,dict(mode='schema-unchanged',proof=proof))
        (package/'image_layers.py').write_text('# changed')
        with self.assertRaisesRegex(ValueError, 'template changed'):
            prepare_successor.prepare(package,target,dict(mode='schema-unchanged',proof=proof))

if __name__ == '__main__':
    unittest.main()
