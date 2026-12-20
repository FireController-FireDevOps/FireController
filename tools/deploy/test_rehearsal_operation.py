import fcntl
from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path
import sqlite3
import shutil
import stat
import signal
import subprocess
import time
import sys
import tempfile
import unittest
from unittest.mock import MagicMock, Mock, patch

import rehearsal_operation as operation
from artifact_retention import Refuse


_FIXTURE_PREFIX = "fc-rehearsal-"
_FIXTURE_INTERPRETER = "fixture-python"
# Leave the whole interpreter line, including its newline, inside the Linux
# kernel's 256-byte shebang buffer.
_FIXTURE_SHEBANG_MAX_BYTES = 255


def fixture_interpreter_line(interpreter):
    line = "#!" + str(interpreter) + "\n"
    if len(os.fsencode(line)) > _FIXTURE_SHEBANG_MAX_BYTES:
        raise ValueError("Test TMPDIR is too long for the rehearsal fixture interpreter")
    return line



class SupervisorClientInterruptTests(unittest.TestCase):
    def test_cleanup_finishes_before_replaying_mock_interrupt(self):
        import supervised_failure as supervisor

        for initiating in (RuntimeError("deadline"), KeyboardInterrupt()):
            with self.subTest(initiating=type(initiating).__name__):
                actions = []
                signum = signal.SIGINT

                def original(*_args):
                    actions.append("interrupt")
                    raise KeyboardInterrupt()

                handler = original

                def install(_signum, value):
                    nonlocal handler
                    handler = value

                child = Mock()
                child.poll.return_value = None
                child.terminate.side_effect = lambda: actions.append("terminate")
                child.kill.side_effect = lambda: actions.append("kill")

                def wait(timeout):
                    self.assertEqual(timeout, 5)
                    actions.append("wait")
                    if actions.count("wait") == 1:
                        handler(signum, None)
                        raise subprocess.TimeoutExpired(["synthetic"], timeout)
                    return 0

                child.wait.side_effect = wait
                with (patch.object(supervisor.signal, "getsignal", side_effect=lambda _: handler),
                      patch.object(supervisor.signal, "signal", side_effect=install),
                      patch.object(supervisor.subprocess, "Popen", return_value=child),
                      self.assertRaises(KeyboardInterrupt)):
                    with supervisor._owned_supervisor_client(["synthetic"], None):
                        raise initiating

                self.assertEqual(actions, ["terminate", "wait", "kill", "wait", "interrupt"])
                self.assertIs(handler, original)

    def test_cleanup_without_interrupt_preserves_ordinary_exception(self):
        import supervised_failure as supervisor

        child = Mock()
        child.poll.return_value = None
        original = RuntimeError("ordinary cleanup origin")
        with (patch.object(supervisor.signal, "getsignal", return_value=signal.default_int_handler),
              patch.object(supervisor.signal, "signal") as install,
              patch.object(supervisor.subprocess, "Popen", return_value=child),
              self.assertRaises(RuntimeError) as raised):
            with supervisor._owned_supervisor_client(["synthetic"], None):
                raise original

        self.assertIs(raised.exception, original)
        self.assertIs(install.call_args.args[1], signal.default_int_handler)
        child.terminate.assert_called_once_with()
        child.wait.assert_called_once_with(timeout=5)
        child.kill.assert_not_called()


class CopyVerifiedInputTests(unittest.TestCase):
    def test_copy_requires_whole_output_chunk(self):
        payload = b"synthetic"
        info = Mock(st_mode=stat.S_IFREG | 0o600, st_size=len(payload))
        for count in (len(payload), len(payload) - 1, 0, None):
            with self.subTest(count=count):
                stream = MagicMock()
                stream.read.side_effect = [payload, b""]
                stream.fileno.return_value = 11
                fake_os = Mock(O_RDONLY=0, O_NOFOLLOW=1, O_NONBLOCK=2)
                fake_os.open.return_value = 11
                fake_os.fstat.return_value = info
                fake_os.fdopen.return_value = stream
                path = Mock()
                path.lstat.return_value = info
                output = Mock()
                output.write.return_value = count
                with patch.object(operation, "os", fake_os):
                    if count == len(payload):
                        operation.copy_verified_input(path, info, output, len(payload))
                    else:
                        with self.assertRaisesRegex(Refuse, "did not accept a full chunk"):
                            operation.copy_verified_input(path, info, output, len(payload))
                output.write.assert_called_once_with(payload)
                fake_os.open.assert_called_once_with(path, 3)


class RehearsalFixture:
    def setUp(self):
        parent = Path(os.environ.get("TMPDIR") or "/tmp").resolve(strict=True)
        operation.validate_supervised_paths(parent, parent)
        # tempfile appends an eight-character suffix to this prefix. Refuse
        # an unsupported parent before allocating or copying fixture data.
        fixture_interpreter_line(parent / (_FIXTURE_PREFIX + "x" * 8) / _FIXTURE_INTERPRETER)
        self.base = Path(tempfile.mkdtemp(prefix=_FIXTURE_PREFIX, dir=parent))
        self._fixture_custody_ended = True
        self.addCleanup(self.remove_fixture_workspace)
        self.root = self.base / "operations"
        self.root.mkdir(mode=0o700)
        self.lease = self.base / "lease"
        self.lease.touch(mode=0o600)
        self.source = self.base / "recovery.sqlite"
        with sqlite3.connect(self.source) as db:
            db.execute("CREATE TABLE retained(value TEXT NOT NULL)")
            db.execute("INSERT INTO retained VALUES('original')")
        self.source.chmod(0o600)
        self.original = self.source.read_bytes()
        self.runner = self.base / "runner"
        self.code = '''import argparse,hashlib,json,os,sqlite3
p=argparse.ArgumentParser();p.add_argument('--data-dir');p.add_argument('--report');a=p.parse_args()
assert int(os.environ['FC_ARTIFACT_LEASE_FD']) >= 3
os.fstat(int(os.environ['FC_ARTIFACT_LEASE_FD']))
with sqlite3.connect(a.data_dir+'/firecontroller.sqlite') as db:
 rows=db.execute('SELECT value FROM retained ORDER BY value').fetchall()
 assert rows == [('original',)]
 db.execute('PRAGMA user_version=7')
report={'state':'passed','source_revision':'c'*40,'harness':'candidate-specific-schema-init-v1',
'existing_table_counts_unchanged':True,'existing_table_logical_digests_unchanged':True,
'provider_workers_constructed':False,'tables':{'retained':{'rows':len(rows),'sha256':hashlib.sha256(json.dumps(rows).encode()).hexdigest()}}}
fd=os.open(a.report,os.O_WRONLY|os.O_CREAT|os.O_EXCL,0o600)
with os.fdopen(fd,'w') as f:json.dump(report,f)
'''
        self.set_runner(self.code)
        self.args = dict(root=self.root, lease=self.lease, source=self.source,
                         source_sha256=hashlib.sha256(self.original).hexdigest(),
                         runner=self.runner, runner_sha256=self.hash(self.runner), revision="c"*40,
                         operation="first", max_database_bytes=1024**2, reserve_bytes=0)

    def remove_fixture_workspace(self):
        if self._fixture_custody_ended:
            shutil.rmtree(self.base)

    @staticmethod
    def hash(path):
        return hashlib.sha256(path.read_bytes()).hexdigest()

    def set_runner(self, code):
        interpreter = self.base / _FIXTURE_INTERPRETER
        line = fixture_interpreter_line(interpreter)
        if not interpreter.is_symlink():
            interpreter.symlink_to(Path(sys.executable).resolve())
        self.runner.write_text(line + code)
        self.runner.chmod(0o700)
        if hasattr(self, 'args'):
            self.args['runner_sha256'] = self.hash(self.runner)

    def run_operation(self, **changes):
        return operation.execute(**dict(self.args, **changes))


class RehearsalFixturePathTests(unittest.TestCase):
    def test_verified_file_closes_owned_descriptor_when_wrapping_fails(self):
        import stat
        from types import SimpleNamespace

        with patch.object(operation, "os") as fake:
            fake.open.return_value = 17
            fake.fstat.return_value = SimpleNamespace(
                st_uid=7, st_mode=stat.S_IFREG | 0o600, st_size=12,
            )
            fake.fdopen.side_effect = OSError("fixture wrapping unavailable")
            with self.assertRaisesRegex(OSError, "fixture wrapping unavailable"):
                operation.verified_file(Path("/fixture/report"), 20, owner_uid=7)
            fake.fstat.assert_called_once_with(17)
            fake.fdopen.assert_called_once_with(17, "rb")
            fake.close.assert_called_once_with(17)

    def test_checked_report_uses_bounded_parser_and_preserves_duplicate_guard(self):
        with (patch.object(operation, "verified_file", return_value=("digest", None, b"{}")),
              patch.object(operation, "bounded_json", side_effect=Refuse("fixture parser limit")) as parse):
            with self.assertRaisesRegex(Refuse, "fixture parser limit"):
                operation.checked_report(Path("/fixture/report"), "fixture")
            parse.assert_called_once_with(b"{}", object_pairs_hook=operation.unique_report_fields)

    def test_interpreter_line_is_bounded_in_bytes(self):
        short = Path("/tmp") / ("x" * 100) / _FIXTURE_INTERPRETER
        self.assertEqual(fixture_interpreter_line(short), "#!" + str(short) + "\n")
        long = Path("/tmp") / ("x" * 150) / ("x" * 100) / _FIXTURE_INTERPRETER
        with self.assertRaisesRegex(ValueError, "TMPDIR is too long"):
            fixture_interpreter_line(long)


class RehearsalOperationTests(RehearsalFixture, unittest.TestCase):
    def test_disposable_success_preserves_source_runner_and_proof(self):
        runner_bytes = self.runner.read_bytes()
        result = self.run_operation(discard_passed_output=True)
        work = self.root/'first'
        self.assertEqual(result['state'], 'passed')
        self.assertFalse((work/'data/firecontroller.sqlite').exists())
        self.assertEqual(self.source.read_bytes(), self.original)
        self.assertEqual(self.runner.read_bytes(), runner_bytes)
        self.assertTrue((work/'terminal.json').exists())
        self.assertTrue((work/'rehearsal.json').exists())
        proof = json.loads((work/'disposal.json').read_text())
        self.assertFalse(proof['byte_equivalent_recovery'])
        self.assertGreater(proof['logical_bytes_discarded'], 0)
        self.run_operation(operation='second', discard_passed_output=True)
        self.assertFalse((self.root/'second/data/firecontroller.sqlite').exists())
        self.assertEqual(json.loads((self.root/'second/disposal.json').read_text())['logical_tables_sha256'], proof['logical_tables_sha256'])

    def test_runner_shebang_uses_private_space_free_interpreter(self):
        target = self.base / "python with spaces"
        target.symlink_to(Path(sys.executable).resolve())
        interpreter = self.base / "fixture-python"
        interpreter.unlink()
        with patch.object(sys, "executable", str(target)):
            self.set_runner(self.code)
        self.assertEqual(self.runner.read_text().splitlines()[0], "#!" + str(interpreter))
        self.assertEqual(self.run_operation()["state"], "passed")

    def test_disposable_failure_preserves_diagnostic_database(self):
        self.set_runner(self.code + '\nraise SystemExit(1)\n')
        with self.assertRaisesRegex(Refuse, 'rehearsal failed'):
            self.run_operation(discard_passed_output=True)
        work = self.root/'first'
        self.assertTrue((work/'data/firecontroller.sqlite').exists())
        self.assertFalse((work/'disposal.json').exists())
        self.assertEqual(self.source.read_bytes(), self.original)

    def test_disposable_mode_does_not_adopt_old_work(self):
        self.run_operation()
        output = self.root/'first/data/firecontroller.sqlite'
        before = output.read_bytes()
        with self.assertRaises(FileExistsError):
            self.run_operation(discard_passed_output=True)
        self.assertEqual(output.read_bytes(), before)

    def test_mutating_consumer_and_fresh_recovery_replay(self):
        self.assertEqual(self.run_operation(), {'state':'passed','operation':'first','enrolled':False})
        first = json.loads((self.root/'first/terminal.json').read_text())
        output = self.root/'first/data/firecontroller.sqlite'
        self.assertNotEqual(output.read_bytes(), self.original)
        self.assertFalse(first['byte_equivalent_recovery'])
        self.assertEqual(first['output_sha256'], self.hash(output))
        self.assertEqual(first['source_sha256'], self.args['source_sha256'])
        self.assertEqual(first['runner_sha256'], self.args['runner_sha256'])
        self.assertEqual(first['lease_identity'], [self.lease.stat().st_dev,self.lease.stat().st_ino])
        self.assertEqual(self.source.read_bytes(), self.original)
        first_bytes = output.read_bytes()
        self.run_operation(operation='fresh-recovery')
        second = json.loads((self.root/'fresh-recovery/terminal.json').read_text())
        self.assertEqual(first['logical_tables_sha256'], second['logical_tables_sha256'])
        self.assertEqual(output.read_bytes(), first_bytes)
        with sqlite3.connect(self.root/'fresh-recovery/data/firecontroller.sqlite') as db:
            self.assertEqual(db.execute('SELECT value FROM retained').fetchall(), [('original',)])
            self.assertEqual(db.execute('PRAGMA user_version').fetchone(), (7,))
        # Original recovery and every output/receipt retained; no collector is invoked.
        self.assertEqual(self.source.read_bytes(), self.original)
        self.assertEqual(sorted(p.name for p in self.root.iterdir()), ['first','fresh-recovery'])

    def test_operator_cancel_reaps_only_spawned_session_without_receipt(self):
        child=Mock(pid=123, returncode=None)
        probes = []

        def probe(idtype, pid, flags):
            self.assertEqual((idtype, pid), (os.P_PID, child.pid))
            self.assertEqual(flags, os.WEXITED | os.WNOWAIT | os.WNOHANG)
            probes.append(pid)
            if len(probes) == 1:
                raise KeyboardInterrupt()
            # Still this owner's child; it has exited once the group is killed.
            return object() if kill_group.called else None

        with patch.object(operation.subprocess,'Popen',return_value=child) as launch, \
                patch.object(operation.os,'killpg') as kill_group, \
                patch('owned_group.running_members', return_value=False), \
                patch.object(operation.os,'waitid',side_effect=probe) as observe, \
                patch.object(operation.os,'waitpid') as reap:
            def reap_owned(pid, options):
                kill_group.assert_called_once_with(child.pid, signal.SIGKILL)
                return pid, signal.SIGKILL
            reap.side_effect = reap_owned
            with self.assertRaises(KeyboardInterrupt):
                self.run_operation()
        self.assertTrue(launch.call_args.kwargs['start_new_session'])
        self.assertEqual(observe.call_count, 3)
        reap.assert_called_once_with(child.pid, 0)
        child.wait.assert_not_called()
        work=self.root/'first'
        self.assertFalse((work/'terminal.json').exists())
        self.assertFalse((work/'failure.json').exists())
        self.assertTrue((work/'data/firecontroller.sqlite').is_file())

    def test_scoped_admission_refusal_does_not_open_consumer(self):
        import rehearsal_storage_contract as storage

        @contextmanager
        def refuse_on_enter():
            raise Refuse("fixture storage refused")
            yield

        with (patch.object(storage, "validate_policy"),
              patch.object(storage, "admit", return_value=refuse_on_enter()),
              patch.object(operation, "open_lease") as consumer):
            with self.assertRaisesRegex(Refuse, "fixture storage refused"):
                self.run_operation(storage_policy={})
        consumer.assert_not_called()

    def test_sigterm_and_sigint_during_launch_cancel_owned_child_without_receipt(self):
        for signum in (signal.SIGTERM, signal.SIGINT):
            with self.subTest(signum=signum), tempfile.TemporaryDirectory(dir=self.root) as scope:
                self.assert_launch_cancellation(signum, Path(scope).name)

    def assert_launch_cancellation(self, signum, operation_name):
        child = Mock(pid=123, args=['fixture'], returncode=None)
        previous = signal.getsignal(signum)

        def launch(argv, **kwargs):
            self.assertTrue(kwargs['start_new_session'])
            self.assertEqual(Path(argv[0]).read_bytes(), self.runner.read_bytes())
            self.assertNotEqual(Path(argv[0]), self.runner)
            signal.getsignal(signum)(signum, None)
            return child

        with patch.object(operation.subprocess, 'Popen', side_effect=launch), \
                patch.object(operation.os, 'killpg') as kill_group, \
                patch('owned_group.running_members', return_value=False), \
                patch.object(operation.os, 'waitid', side_effect=lambda *_: object() if kill_group.called else None), \
                patch.object(operation.os, 'waitpid', return_value=(child.pid, signal.SIGKILL)) as reap:
            with self.assertRaisesRegex(Refuse, 'foreground rehearsal cancelled'):
                self.run_operation(operation=operation_name + "-case")
        kill_group.assert_called_once_with(child.pid, signal.SIGKILL)
        reap.assert_called_once_with(child.pid, 0)
        self.assertEqual(signal.getsignal(signum), previous)
        work = self.root / (operation_name + '-case')
        self.assertFalse((work / 'terminal.json').exists())
        self.assertFalse((work / 'failure.json').exists())
        self.assertTrue((work / 'data/firecontroller.sqlite').is_file())

    def test_operator_cancel_does_not_signal_reused_group(self):
        child=Mock(pid=123, returncode=None)
        with patch.object(operation.subprocess,'Popen',return_value=child), \
                patch.object(operation.os,'killpg') as kill_group, \
                patch.object(operation.os,'waitid',side_effect=[KeyboardInterrupt(), ChildProcessError]), \
                patch.object(operation.os,'waitpid') as reap:
            with self.assertRaises(KeyboardInterrupt):
                self.run_operation()
        kill_group.assert_not_called()
        reap.assert_not_called()
        child.wait.assert_not_called()
        self.assertFalse((self.root/'first/terminal.json').exists())

    def test_quick_supervised_failure_bound_to_launcher_not_active_poll(self):
        import supervised_failure as supervisor
        work=self.root/'fast'
        work.mkdir(mode=0o700)
        unit=supervisor.unit_for(work)
        invocation='c'*32
        lease_id=supervisor.ident(self.lease)
        command=supervisor.observed_command(work,self.lease,self.lease.stat())
        self.assertNotIn('--pipe',command)
        self.assertIn('--property=StandardError=null',command)
        child=Mock()
        child.wait.return_value=7
        def launch(command, *, stdout, stderr, env):
            self.assertEqual(stdout,subprocess.DEVNULL)
            self.assertEqual(env['LC_ALL'],'C')
            self.assertEqual(env['SYSTEMD_COLORS'], 'off')
            if env.get('SYSTEMD_LOG_LEVEL') == 'info' and all(
                    env.get('SYSTEMD_LOG_' + key) == '0' for key in ('LOCATION', 'TIME', 'TID')):
                stderr.write(f'Running as unit: {unit}; invocation ID: {invocation}\n'.encode())
            return child
        with patch.dict(os.environ, {'SYSTEMD_COLORS': '1', 'SYSTEMD_LOG_LEVEL': 'err', 'SYSTEMD_LOG_LOCATION': '1',
                                     'SYSTEMD_LOG_TIME': '1', 'SYSTEMD_LOG_TID': '1'}), \
                patch.object(supervisor,'properties',return_value={'LoadState':'not-found'}) as inspect, \
                patch.object(supervisor.subprocess,'Popen',side_effect=launch):
            code,observed=supervisor.run_observed(work,self.lease,lease_id,command)
            self.assertEqual(os.environ['SYSTEMD_LOG_LEVEL'], 'err')
            self.assertTrue(all(os.environ['SYSTEMD_LOG_' + key] == '1'
                                for key in ('LOCATION', 'TIME', 'TID')))
        inspect.assert_called_once_with(unit)
        self.assertEqual(code,7)
        self.assertEqual(observed['invocation'],invocation)
        self.assertEqual(json.loads((work/'supervisor-observed.json').read_text()),observed)
        failed={'LoadState':'loaded','ActiveState':'failed','SubState':'failed','InvocationID':'b'*32,
                'MainPID':'0','ControlPID':'0','Result':'exit-code','ExecMainStatus':'7','ControlGroup':''}
        with self.lease.open() as lock, patch.object(supervisor,'properties',return_value=failed):
            fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
            for record in ('supervisor-start.json', 'supervisor-observed.json'):
                path = work / record
                saved = path.with_suffix('.saved')
                for defect in ('fifo', 'symlink', 'oversized'):
                    with self.subTest(record=record, defect=defect):
                        path.rename(saved)
                        try:
                            if defect == 'fifo':
                                os.mkfifo(path)
                            elif defect == 'symlink':
                                path.symlink_to(saved)
                            else:
                                path.write_bytes(b'x' * (16 * 1024 + 1))
                            with (patch.object(supervisor, 'properties') as lookup,
                                  self.assertRaisesRegex(Refuse, "invalid supervisor record")):
                                supervisor.qualify_failure(work,self.lease,lock,observed,code)
                            lookup.assert_not_called()
                        finally:
                            path.unlink()
                            saved.rename(path)
            with self.assertRaisesRegex(Refuse,'outcome unresolved'):
                supervisor.qualify_failure(work,self.lease,lock,observed,code)
            failed['InvocationID']=invocation
            real_lstat=supervisor.Path.lstat
            group=Path('/sys/fs/cgroup/system.slice')/unit
            def invisible(path):
                if path==group:
                    raise FileNotFoundError(str(path))
                return real_lstat(path)
            with patch.object(supervisor.Path,'lstat',autospec=True,side_effect=invisible):
                failed['ControlGroup']=observed['cgroup']
                with self.assertRaisesRegex(Refuse,'reported supervisor cgroup is not visible'):
                    supervisor.qualify_failure(work,self.lease,lock,observed,code)
                failed['ControlGroup']=''
                result=supervisor.qualify_failure(work,self.lease,lock,observed,code)
        self.assertEqual(result['state'],'known_failed_unit')

    def test_legacy_supervisor_refuses_before_staging(self):
        import supervised_failure as supervisor
        legacy = subprocess.CompletedProcess([], 0, stdout=b'systemd 252 (252.99)\n')
        with patch.object(supervisor.subprocess, 'run', return_value=legacy) as run, \
                patch.object(supervisor, 'run_observed') as launch:
            with self.assertRaisesRegex(Refuse, 'requires systemd 255'):
                self.run_operation(supervised=True, observe_supervised_failure=True)
        self.assertEqual(run.call_args.args[0], ['/usr/bin/systemd-run', '--version'])
        launch.assert_not_called()
        self.assertEqual(list(self.root.iterdir()), [])

    def test_supervisor_without_exact_launcher_receipt_stays_unresolved(self):
        import supervised_failure as supervisor
        for i,receipt in enumerate([b'',b'Running as unit: other.service; invocation ID: '+b'f'*32,
                                    b'Running as unit: '+supervisor.unit_for(self.root/'unknown2').encode()]):
            work=self.root/('unknown'+str(i))
            work.mkdir(mode=0o700)
            lease_id=supervisor.ident(self.lease)
            command=supervisor.observed_command(work,self.lease,self.lease.stat())
            def launch(command, *, stdout, stderr, env):
                stderr.write(receipt)
                child=Mock()
                child.wait.return_value=7
                return child
            with patch.object(supervisor,'properties',return_value={'LoadState':'not-found'}), \
                    patch.object(supervisor.subprocess,'Popen',side_effect=launch):
                self.assertEqual(supervisor.run_observed(work,self.lease,lease_id,command),(7,None))
            self.assertFalse((work/'supervisor-observed.json').exists())

    def test_work_entry_synced_before_started_receipt(self):
        original_sync=operation.sync_directory
        with patch.object(operation,'sync_directory',side_effect=OSError('directory sync failed')) as sync:
            with self.assertRaisesRegex(OSError,'directory sync failed'):
                self.run_operation()
        sync.assert_called_once_with(self.root)
        self.assertFalse((self.root/'first/started.json').exists())
        sequence=[]
        original_receipt=operation.new_json
        def write(path,value):
            sequence.append(path)
            original_receipt(path,value)
        def sync_dir(path):
            sequence.append(path)
            original_sync(path)
        with patch.object(operation,'new_json',side_effect=write), patch.object(operation,'sync_directory',side_effect=sync_dir):
            self.run_operation(operation='synced')
        self.assertEqual(sequence[:2],[self.root,self.root/'synced/started.json'])

    def test_checked_digest_rejects_invalid_descriptor_without_reading(self):
        valid=self.base/'output'
        valid.write_bytes(b'bytes')
        self.assertEqual(operation.checked_digest(valid,5)[0],hashlib.sha256(b'bytes').hexdigest())
        original_fdopen = operation.os.fdopen
        read_spy = Mock()

        @contextmanager
        def observed_fdopen(*args, **kwargs):
            with original_fdopen(*args, **kwargs) as source:
                yield Mock(wraps=source, read=read_spy)

        with patch.object(operation.os, 'fdopen', side_effect=observed_fdopen):
            with self.assertRaisesRegex(Refuse, 'unsafe or oversized'):
                operation.checked_digest(valid, 4)
            read_spy.assert_not_called()
            with patch.object(operation.os, 'fstat', return_value=Mock(st_mode=stat.S_IFDIR)):
                with self.assertRaisesRegex(Refuse, 'unsafe or oversized'):
                    operation.checked_digest(valid, 5)
            read_spy.assert_not_called()

    def test_supervisor_timeout_retains_refusal_when_client_lease_busy(self):
        with self.lease.open() as service:
            def launcher(command, **kwargs):
                fcntl.flock(service,fcntl.LOCK_EX|fcntl.LOCK_NB)
                raise subprocess.TimeoutExpired(command,210)
            with patch.object(operation.subprocess,'run',side_effect=launcher):
                with self.assertRaisesRegex(Refuse,'supervisor outcome unresolved'):
                    self.run_operation(supervised=True)
        self.assertFalse((self.root/'first/terminal.json').exists())
        self.assertTrue((self.root/'first/started.json').exists())

    def test_supervised_handoff_same_lease_and_original_isolation(self):
        actual_run = subprocess.run
        def service(command, **options):
            self.assertEqual(command[0], '/usr/bin/systemd-run')
            self.assertEqual(options['timeout'], 210)
            for prop in ('Type=exec','CPUQuota=100%','MemoryMax=512M','MemorySwapMax=0',
                         'RuntimeMaxSec=180','TimeoutStopSec=5','KillMode=control-group',
                         'PrivateNetwork=yes','PrivateDevices=yes','MountAPIVFS=yes','NoNewPrivileges=yes'):
                self.assertIn('--property='+prop, command)
            work=self.root/'first'
            self.assertEqual(options['env']['SYSTEMD_COLORS'], 'off')
            self.assertIn('--property=RootDirectory='+str(work),command)
            self.assertIn('--property=BindPaths='+str(self.lease)+':/artifact.lease',command)
            self.assertEqual(command[command.index('--lease-device')+1],str(self.lease.stat().st_dev))
            self.assertEqual(command[command.index('--lease-inode')+1],str(self.lease.stat().st_ino))
            self.assertFalse((work/'terminal.json').exists())
            # Model only service dispatch: real same-host lease and foreground SQLite
            # consumer run here; this is not a RootDirectory/systemd execution test.
            with self.lease.open() as child_lease:
                fcntl.flock(child_lease,fcntl.LOCK_EX|fcntl.LOCK_NB)
                with self.lease.open() as other:
                    with self.assertRaises(BlockingIOError):
                        fcntl.flock(other,fcntl.LOCK_EX|fcntl.LOCK_NB)
                result = actual_run([str(work/'migration-runner'),'--data-dir',str(work/'data'),
                                   '--report',str(work/'rehearsal.json')],
                                  pass_fds=(child_lease.fileno(),),
                                  env=dict(os.environ,FC_ARTIFACT_LEASE_FD=str(child_lease.fileno())),
                                  stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,timeout=5)
            options['stderr'].write(b'Finished with result: success\n'
                                    b'Main processes terminated with: code=exited, status=0/SUCCESS\n')
            return result
        with (patch.dict(os.environ, {'SYSTEMD_COLORS': '1'}),
              patch.object(operation.subprocess,'run',side_effect=service)):
            self.run_operation(supervised=True)
        self.assertTrue((self.root/'first/terminal.json').exists())
        self.assertEqual(self.source.read_bytes(),self.original)

    def test_supervisor_failure_or_uncertain_client_no_terminal(self):
        for index, result in enumerate((subprocess.CompletedProcess([],1),subprocess.TimeoutExpired('systemd-run',210))):
            with self.subTest(index=index):
                kwargs={'side_effect':result} if isinstance(result,Exception) else {'return_value':result}
                with patch.object(operation.subprocess,'run',**kwargs), self.assertRaisesRegex(Refuse, ("rehearsal failed", "supervisor outcome unresolved")[index]):
                    self.run_operation(supervised=True,operation='service'+str(index))
                self.assertFalse((self.root/('service'+str(index))/'terminal.json').exists())
                self.assertTrue((self.root/('service'+str(index))/'started.json').exists())
        self.assertEqual(self.source.read_bytes(),self.original)

    def test_supervised_fixed_deadline_and_literal_paths(self):
        with self.assertRaisesRegex(Refuse,'deadline is fixed'):
            self.run_operation(supervised=True,timeout=999)
        for bad in ('/tmp/a:b','/tmp/a b','/tmp/%n'):
            with self.assertRaisesRegex(Refuse,'literal systemd-safe'):
                operation.supervised_command(Path(bad),self.lease,self.lease.stat())
        self.assertEqual(list(self.root.iterdir()),[])

    def test_rejected_supervised_lease_does_not_create_a_workspace(self):
        lease = self.base / 'consumer lease'
        lease.touch(mode=0o600)
        for observed in (False, True):
            with self.subTest(observed=observed), self.assertRaisesRegex(Refuse,'literal systemd-safe'):
                self.run_operation(lease=lease, supervised=True, observe_supervised_failure=observed)
            self.assertEqual(list(self.root.iterdir()),[])

    def test_verified_files_and_directories_are_synced_before_terminal(self):
        work = self.root/'first'
        report = work/'rehearsal.json'
        output = work/'data/firecontroller.sqlite'
        real_fsync = os.fsync
        receipt = operation.new_json
        synced = []
        def sync(fd):
            synced.append(Path(os.readlink(f'/proc/self/fd/{fd}')))
            real_fsync(fd)
        def publish(path, body):
            if path.name == 'terminal.json':
                self.assertLessEqual({output, report, output.parent, work}, set(synced))
            return receipt(path, body)

        def finish_runner(process, timeout, cancelled):
            # Model the completed runner without launching any process.
            report.write_text(json.dumps({
                "state": "passed", "source_revision": self.args["revision"],
                "harness": "candidate-specific-schema-init-v1",
                "existing_table_counts_unchanged": True,
                "existing_table_logical_digests_unchanged": True,
                "provider_workers_constructed": False,
                "tables": {"retained": {"rows": 1, "sha256": "d" * 64}},
            }))
            self.assertIn(output, synced)  # A staging sync alone is not proof.
            synced.clear()
            return 0

        with (patch.object(operation.os, 'fsync', side_effect=sync),
              patch.object(operation, 'new_json', side_effect=publish),
              patch.object(operation.subprocess, 'Popen', return_value=Mock(pid=1, returncode=0, left_members=False)),
              patch.object(operation, 'wait_foreground', side_effect=finish_runner)):
            self.run_operation()
        self.assertTrue((work/'terminal.json').exists())

    def test_failed_output_is_synced_with_its_directory(self):
        data = self.root / "data"
        data.mkdir()
        output = data / "firecontroller.sqlite"
        output.write_bytes(b"local rehearsal test fixture")
        events = []
        verify = operation.checked_digest
        sync = operation.sync_directory

        def verify_output(path, cap, *, durable=False):
            events.append((path, durable))
            return verify(path, cap, durable=durable)

        def sync_data(path):
            events.append((path, None))
            sync(path)

        with (patch.object(operation, "checked_digest", side_effect=verify_output),
              patch.object(operation, "sync_directory", side_effect=sync_data)):
            digest, identity = operation.durable_failure_digest(output, 1024)
        self.assertEqual(digest, self.hash(output))
        self.assertEqual(operation.file_identity(identity), operation.file_identity(output.stat()))
        self.assertEqual(events, [(output, True), (data, None)])

    def test_output_fsync_failure_leaves_no_terminal(self):
        work = self.root/'first'
        real_fsync = os.fsync
        def sync(fd):
            if Path(os.readlink(f'/proc/self/fd/{fd}')) == work/'rehearsal.json':
                raise OSError('cannot durably save report')
            return real_fsync(fd)
        with patch.object(operation.os, 'fsync', side_effect=sync), \
                self.assertRaisesRegex(OSError, 'durably save report'):
            self.run_operation()
        self.assertFalse((work/'terminal.json').exists())
        self.assertTrue((work/'data/firecontroller.sqlite').exists())

    def test_foreground_success_without_current_lease_keeps_database_and_no_terminal(self):
        original_report = operation.checked_report
        def report_after_lease_replaced(*args):
            result = original_report(*args)
            replacement = self.lease.with_suffix('.replacement')
            replacement.touch(mode=0o600)
            replacement.replace(self.lease)
            return result
        with patch.object(operation, 'checked_report', side_effect=report_after_lease_replaced):
            with self.assertRaisesRegex(Refuse, 'foreground lease identity changed'):
                self.run_operation(discard_passed_output=True)
        work = self.root/'first'
        self.assertTrue((work/'data/firecontroller.sqlite').is_file())
        self.assertFalse((work/'terminal.json').exists())
        self.assertFalse((work/'disposal.json').exists())

    def test_wrapper_crash_keeps_child_lease_and_no_terminal(self):
        self.set_runner(self.code + """
from pathlib import Path
import select
ready = Path(a.data_dir).parent / 'runner-ready'
ready.touch(exist_ok=False)
control = int(os.environ['FIXTURE_EXIT_FD'])
try:
    # The test owner, not the wrapper, releases the runner. If that owner
    # disappears or the readiness wait fails, EOF still allows normal exit.
    ready = select.poll()
    ready.register(control, select.POLLIN | select.POLLHUP)
    if any(events & (select.POLLIN | select.POLLHUP) for _, events in ready.poll(20_000)):
        os.read(control, 1)
finally:
    os.close(control)
""")
        params = {key: str(value) if isinstance(value, Path) else value
                  for key, value in self.args.items()}
        wrapper_code = """
import json
from pathlib import Path
import sys
import rehearsal_operation
settings = json.loads(sys.argv[1])
control = int(sys.argv[2])
runner = Path(settings['root']) / settings['operation'] / 'migration-runner'
launch = rehearsal_operation.subprocess.Popen
def launch_fixture(command, *args, **kwargs):
    if Path(command[0]) == runner:
        kwargs['pass_fds'] = (*kwargs['pass_fds'], control)
        kwargs['env'] = dict(kwargs['env'], FIXTURE_EXIT_FD=str(control))
    return launch(command, *args, **kwargs)
rehearsal_operation.subprocess.Popen = launch_fixture
rehearsal_operation.execute(**settings)
"""
        read_fd, write_fd = os.pipe()
        self.track_fixture_custody()
        wrapper = None
        try:
            with tempfile.TemporaryFile() as stderr:
                wrapper = subprocess.Popen(
                    [sys.executable, '-c', wrapper_code, json.dumps(params), str(read_fd)],
                    cwd=Path(operation.__file__).parent, pass_fds=(read_fd,),
                    stdout=subprocess.DEVNULL, stderr=stderr)
                ready = self.root / 'first/runner-ready'
                deadline = time.monotonic() + 5
                while not ready.exists() and wrapper.poll() is None and time.monotonic() < deadline:
                    time.sleep(.01)
                if not ready.exists():
                    stderr.seek(0)
                    self.fail(f'wrapper did not start the fixture runner (exit={wrapper.poll()}): '
                              f'{stderr.read(8192).decode(errors="replace")}')
                wrapper.kill()
                wrapper.wait(timeout=3)
                with self.lease.open() as held:
                    with self.assertRaises(BlockingIOError):
                        fcntl.flock(held, fcntl.LOCK_EX | fcntl.LOCK_NB)
                self.assertFalse((self.root / 'first/terminal.json').exists())
                self.assertEqual(self.source.read_bytes(), self.original)
        finally:
            try:
                if wrapper is not None and wrapper.poll() is None:
                    wrapper.kill()
                    wrapper.wait(timeout=3)
            finally:
                os.close(write_fd)
                os.close(read_fd)

    def test_foreground_exit_with_descendant_never_terminal(self):
        self.set_runner(self.code + """
import subprocess, sys
control = int(os.environ['FIXTURE_EXIT_FD'])
lease = int(os.environ['FC_ARTIFACT_LEASE_FD'])
subprocess.Popen(
    [sys.executable, '-c', 'import os,sys; os.read(int(sys.argv[1]), 1)', str(control)],
    pass_fds=(control, lease))
""")
        read_fd, write_fd = os.pipe()
        self.track_fixture_custody()
        launch = operation.subprocess.Popen

        def launch_fixture(command, *args, **kwargs):
            if Path(command[0]) == self.root / 'first/migration-runner':
                kwargs['pass_fds'] = (*kwargs['pass_fds'], read_fd)
                kwargs['env'] = dict(kwargs['env'], FIXTURE_EXIT_FD=str(read_fd))
            return launch(command, *args, **kwargs)

        try:
            with patch.object(operation.subprocess, 'Popen', side_effect=launch_fixture):
                with self.assertRaisesRegex(Refuse,'left descendants'):
                    self.run_operation()
            self.assertFalse((self.root/'first/terminal.json').exists())
            # The refusal stopped the descendant, so nothing still holds the lease.
            with self.lease.open() as held:
                fcntl.flock(held,fcntl.LOCK_EX|fcntl.LOCK_NB)
        finally:
            os.close(write_fd)
            os.close(read_fd)

    def track_fixture_custody(self):
        self._fixture_custody_ended = False
        # unittest runs this before the earlier workspace cleanup, including when an
        # assertion failed. A cleanup error is reported alongside the test failure.
        self.addCleanup(self.wait_for_fixture_custody_to_end)

    def wait_for_fixture_custody_to_end(self):
        # Ordinary lease acquisition confirms the controlled runner released
        # custody after EOF, without looking up or signaling a numeric PID.
        with self.lease.open() as held:
            deadline = time.monotonic() + 3
            while True:
                try:
                    fcntl.flock(held, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    self._fixture_custody_ended = True
                    break
                except BlockingIOError:
                    if time.monotonic() >= deadline:
                        raise AssertionError(f'fixture still holds custody; retained {self.base}')
                    time.sleep(.01)

    def test_failure_and_crash_identity_never_adopted(self):
        self.set_runner('raise SystemExit(1)\n')
        with self.assertRaisesRegex(Refuse, 'rehearsal failed'):
            self.run_operation()
        self.assertTrue((self.root/'first/started.json').exists())
        self.assertFalse((self.root/'first/terminal.json').exists())
        with self.assertRaises(FileExistsError):
            self.run_operation()
        self.assertEqual(self.source.read_bytes(), self.original)

    def test_deadline_never_terminal(self):
        self.set_runner('import time;time.sleep(20)\n')
        with self.assertRaisesRegex(Refuse, 'deadline exceeded'):
            self.run_operation(timeout=.05)
        self.assertFalse((self.root/'first/terminal.json').exists())
        with self.lease.open() as lease:
            fcntl.flock(lease, fcntl.LOCK_EX|fcntl.LOCK_NB)

    def test_lease_contention_before_any_new_output(self):
        with self.lease.open() as held:
            fcntl.flock(held, fcntl.LOCK_SH|fcntl.LOCK_NB)
            with self.assertRaises(BlockingIOError):
                self.run_operation()
        self.assertEqual(list(self.root.iterdir()), [])

    def test_actual_runner_holds_exclusive_lease(self):
        self.set_runner("import fcntl;f=open(" + repr(str(self.lease)) + ", 'r+')\n"
                        "try:fcntl.flock(f,fcntl.LOCK_SH|fcntl.LOCK_NB)\n"
                        "except BlockingIOError:pass\nelse:raise AssertionError('lease absent')\n" + self.code)
        self.run_operation()

    def test_wrong_report_revision_or_proof_has_no_terminal(self):
        for index, replacement in enumerate(("report['source_revision']='d'*40", "report['provider_workers_constructed']=True", "report['existing_table_counts_unchanged']=1", "report['tables']={}")):
            self.set_runner(self.code.replace("fd=os.open", replacement + "\nfd=os.open"))
            with self.subTest(replacement=replacement), self.assertRaisesRegex(Refuse, "bounded nonempty table proof required" if "tables" in replacement else "rehearsal proof refused"):
                self.run_operation(operation='bad'+str(index))
            self.assertFalse((self.root/('bad'+str(index))/'terminal.json').exists())

    def test_mutated_recovery_or_runner_refuses_terminal(self):
        for index, target in enumerate((self.source,self.runner)):
            self.set_runner(self.code + "\nwith open("+repr(str(target))+",'ab') as f:f.write(b'changed')\n")
            with self.subTest(target=target.name), self.assertRaisesRegex(Refuse, 'identity mismatch'):
                self.run_operation(operation='mutation'+str(index))
            self.assertFalse((self.root/('mutation'+str(index))/'terminal.json').exists())
            self.source.write_bytes(self.original)

    def test_inputs_alias_paths_or_stale_hash_refused_before_copy(self):
        for changes in ({'source_sha256':'0'*64}, {'runner_sha256':'0'*64}, {'operation':'../escape'}, {'revision':'short'}, {'timeout':float('nan')}, {'max_database_bytes':True}):
            with self.subTest(changes=changes), self.assertRaisesRegex(Refuse, {"source_sha256": "input identity mismatch", "runner_sha256": "input identity mismatch", "operation": "new operation identity required", "revision": "exact revision required", "timeout": "bounded operation budgets required", "max_database_bytes": "bounded operation budgets required"}[next(iter(changes))]):
                self.run_operation(**changes)
        alias=self.base/'alias';alias.symlink_to(self.source)
        with self.assertRaisesRegex(Refuse, 'canonical'):
            self.run_operation(source=alias)
        self.assertEqual(list(self.root.iterdir()), [])

    def test_source_sidecars_and_headroom_refuse_before_copy(self):
        sidecar=Path(str(self.source)+'-wal');sidecar.touch()
        with self.assertRaisesRegex(Refuse, 'standalone'):
            self.run_operation()
        sidecar.unlink()
        with patch.object(operation.os, 'statvfs') as fs:
            fs.return_value.f_bavail=0;fs.return_value.f_frsize=4096
            with self.assertRaisesRegex(Refuse, 'headroom'):
                self.run_operation()
        self.assertEqual(list(self.root.iterdir()), [])

    def test_post_run_sidecar_and_symlink_report_refuse(self):
        for index, extra in enumerate(("open(a.data_dir+'/firecontroller.sqlite-wal','w').close()", "os.unlink(a.report);os.symlink("+repr(str(self.source))+",a.report)")):
            self.set_runner(self.code+'\n'+extra+'\n')
            with self.subTest(extra=extra), self.assertRaisesRegex(Refuse, ("unexpected rehearsal data or active SQLite sidecar", "input must be canonical")[index]):
                self.run_operation(operation='output'+str(index))
            self.assertFalse((self.root/('output'+str(index))/'terminal.json').exists())


class ForegroundOwnerWaitTests(unittest.TestCase):
    def test_cancellation_with_no_terminal_owner_status_retains_refusal(self):
        child = Mock(pid=123, args=["fixture"], returncode=None)
        notify = Mock()
        with (patch.object(operation.os, "waitid", return_value=None),
              patch.object(operation.os, "killpg"),
              patch.object(operation.os, "waitpid") as reap,
              patch.object(operation.time, "monotonic", side_effect=[0, 1, 1.25, 2]),
              patch.object(operation.time, "sleep") as sleep):
            with self.assertRaisesRegex(Refuse, "owner reap unconfirmed"):
                operation.wait_foreground(child, 5, lambda: True)
            operation.notify_failed_foreground_reap(child, notify)
        reap.assert_not_called()
        sleep.assert_called_once_with(.01)
        self.assertIsNone(child.returncode)
        notify.assert_not_called()


class ForegroundCustodyCallbackTests(unittest.TestCase):
    def test_deferred_cancellation_takes_priority_without_notifying_descendants(self):
        child = Mock(returncode=0, left_members=True)
        notify = Mock()
        with patch.object(operation, "wait_foreground", return_value=0):
            with self.assertRaises(operation.ForegroundDescendants) as held:
                operation.wait_and_notify_foreground(child, 5, lambda: False, notify)
        notify.assert_not_called()
        # Model a cancellation recorded as the deferred handlers are restored.
        with self.assertRaises(operation.ForegroundCancelled) as reported:
            operation.finish_foreground_wait(True, held.exception)
        self.assertIs(reported.exception.__cause__, held.exception)
        with self.assertRaises(operation.ForegroundDescendants) as unchanged:
            operation.finish_foreground_wait(False, held.exception)
        self.assertIs(unchanged.exception, held.exception)
        self.assertIsNone(operation.finish_foreground_wait(False, None))

    def test_settled_callback_is_after_owner_wait_and_never_claims_uncertain_state(self):
        for returncode, descendants, cancelled, error in (
            (0, False, False, None),
            (0, False, True, "foreground rehearsal cancelled"),
            (None, False, False, "owner reap unconfirmed"),
            (0, True, False, "left descendants"),
        ):
            with self.subTest(returncode=returncode, descendants=descendants, cancelled=cancelled):
                child = Mock(returncode=None, left_members=False)
                calls = Mock()
                observed = []

                def finish_wait(process, _timeout, _cancelled):
                    self.assertIs(process, child)
                    self.assertIsNone(process.returncode)
                    self.assertFalse(process.left_members)
                    process.returncode = returncode
                    process.left_members = descendants
                    return 0

                def observe_settlement(process):
                    observed.append((process, process.returncode, process.left_members))

                calls.wait.side_effect = finish_wait
                calls.notify.side_effect = observe_settlement
                with patch.object(operation, "wait_foreground", calls.wait):
                    if error:
                        with self.assertRaisesRegex(Refuse, error):
                            operation.wait_and_notify_foreground(child, 5, lambda: cancelled, calls.notify)
                    else:
                        self.assertEqual(operation.wait_and_notify_foreground(
                            child, 5, lambda: cancelled, calls.notify), 0)
                expected = ["wait", "notify"] if returncode is not None and not descendants else ["wait"]
                self.assertEqual([entry[0] for entry in calls.mock_calls], expected)
                if "notify" in expected:
                    calls.notify.assert_called_once_with(child)
                    self.assertEqual(observed, [(child, returncode, descendants)])
                else:
                    calls.notify.assert_not_called()
                    self.assertEqual(observed, [])


class FixtureWorkspaceCleanupTests(unittest.TestCase):
    def test_workspace_cleanup_requires_returned_fixture_custody(self):
        fixture = RehearsalOperationTests()
        fixture.base = Path('/mock-fixture-workspace')
        fixture.lease = Mock()
        fixture.lease.open.return_value.__enter__ = Mock()
        fixture.lease.open.return_value.__exit__ = Mock(return_value=False)
        fixture.addCleanup(fixture.remove_fixture_workspace)
        fixture.track_fixture_custody()
        with patch.object(shutil, 'rmtree') as remove, patch.object(fcntl, 'flock') as acquire:
            fixture.remove_fixture_workspace()
            remove.assert_not_called()
            self.assertTrue(fixture.doCleanups())
            acquire.assert_called_once()
            remove.assert_called_once_with(fixture.base)


if __name__ == '__main__':
    unittest.main()
