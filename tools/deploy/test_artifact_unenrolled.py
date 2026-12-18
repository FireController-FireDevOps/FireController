import fcntl
import json
import os
from pathlib import Path
import subprocess
import signal
import sys
import tempfile
import time
import unittest
from unittest.mock import patch

import artifact_operation as operation
from artifact_retention import Refuse, lease_environment, open_lease


class UnenrolledProducerTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name).resolve()
        self.lock = self.root / 'artifact.lease'
        self.lock.touch(mode=0o600)

    def test_zero_copy_producer_finishes_without_enrollment_or_receipt(self):
        result = operation.execute(self.root, self.lock,
            [sys.executable, '-c', "from pathlib import Path; Path('image.tar').write_bytes(b'new image archive')"],
            producer_only=True)
        self.assertEqual(result, {'state': 'producer_finished_unenrolled'})
        self.assertEqual(sorted(p.name for p in self.root.iterdir()), ['artifact.lease', 'image.tar'])
        self.assertEqual((self.root/'image.tar').read_bytes(), b'new image archive')

    def test_unenrolled_mode_rejects_manifest_and_consumer_combination(self):
        manifest = self.root / "existing.json"
        manifest.write_text("{}")
        for opts, reason in (({"manifest_path": manifest}, "cannot issue terminal receipts"),
                             ({"consumer": True}, "modes are exclusive")):
            with self.subTest(opts=opts), patch.object(operation.subprocess, "Popen") as launch:
                with self.assertRaisesRegex(Refuse, reason):
                    operation.execute(self.root, self.lock, [sys.executable, "-c", "pass"],
                                      producer_only=True, **opts)
                launch.assert_not_called()
        manifest.unlink()
        self.assertEqual(list(self.root.iterdir()), [self.lock])

    def test_required_handoff_rejects_missing_or_invalid_descriptor_metadata(self):
        with patch.dict(os.environ, {}, clear=True):
            self.assertEqual(operation.lease_subprocess_options(), {})
            with self.assertRaisesRegex(Refuse, "valid inherited artifact lease required"):
                operation.lease_subprocess_options(required=True)
        with open_lease(self.lock) as lease:
            fcntl.flock(lease, fcntl.LOCK_EX | fcntl.LOCK_NB)
            hints = lease_environment(lease, exclusive=True)
            with patch.dict(os.environ, hints, clear=True):
                self.assertEqual(operation.lease_subprocess_options(required=True),
                                 {"pass_fds": (lease.fileno(),)})
            for raw, reason in (('1', 'valid inherited artifact lease required'),
                                ('-1', 'valid inherited artifact lease required'),
                                ('garbage', 'valid inherited artifact lease required'),
                                ('9999999999', 'unavailable inherited artifact lease')):
                with self.subTest(raw=raw), patch.dict(os.environ,
                        dict(hints, FC_ARTIFACT_LEASE_FD=raw), clear=True):
                    with self.assertRaisesRegex(Refuse, reason):
                        operation.lease_subprocess_options(required=True)

    def test_required_handoff_rejects_closed_descriptor_with_same_metadata(self):
        with open_lease(self.lock) as lease:
            fcntl.flock(lease, fcntl.LOCK_EX | fcntl.LOCK_NB)
            fd = lease.fileno()
            hints = lease_environment(lease, exclusive=True)
            with patch.dict(os.environ, hints, clear=True):
                self.assertEqual(operation.lease_subprocess_options(required=True), {"pass_fds": (fd,)})
                lease.close()
                with self.assertRaisesRegex(Refuse, "unavailable inherited artifact lease"):
                    operation.lease_subprocess_options(required=True)

    def test_required_handoff_rejects_unlocked_correct_inode(self):
        with open_lease(self.lock) as lease:
            hints=lease_environment(lease, exclusive=True)
            with patch.dict(os.environ,hints,clear=True):
                with self.assertRaisesRegex(Refuse,"flock is not held"):
                    operation.lease_subprocess_options(required=True)
            fcntl.flock(lease,fcntl.LOCK_EX|fcntl.LOCK_NB)
            # A second open description of the very same inode has no lock.
            with open_lease(self.lock) as independent, patch.dict(os.environ,
                    lease_environment(independent,exclusive=True),clear=True):
                with self.assertRaisesRegex(Refuse,"flock is not held"):
                    operation.lease_subprocess_options(required=True)
            fd=lease.fileno()
            with patch.dict(os.environ,hints,clear=True):
                self.assertEqual(operation.lease_subprocess_options(required=True),{"pass_fds":(fd,)})
            with patch.dict(os.environ,dict(hints,FC_ARTIFACT_LEASE_IDENTITY=hints["FC_ARTIFACT_LEASE_IDENTITY"][:-5]+"READ"),clear=True):
                with self.assertRaisesRegex(Refuse,"flock is not held"):
                    operation.lease_subprocess_options(required=True)
            mismatched=f"{os.fstat(fd).st_dev}:{os.fstat(fd).st_ino+1}:WRITE"
            with patch.dict(os.environ,dict(hints,FC_ARTIFACT_LEASE_IDENTITY=mismatched),clear=True):
                with self.assertRaisesRegex(Refuse,"lease identity changed"):
                    operation.lease_subprocess_options(required=True)

    def test_actual_wrappers_bind_both_lease_modes(self):
        for consumer,mode in ((True,"READ"),(False,"WRITE")):
            with self.subTest(mode=mode):
                child=("import os,sys; sys.path.insert(0,"+repr(str(Path(operation.__file__).parent))+"); "
                       "from artifact_operation import lease_subprocess_options; "
                       "fd=int(os.environ['FC_ARTIFACT_LEASE_FD']); info=os.fstat(fd); "
                       "expected=f'{info.st_dev}:{info.st_ino}:"+mode+"'; "
                       "exec(\"if os.environ['FC_ARTIFACT_LEASE_IDENTITY'] != expected: "
                       "raise RuntimeError('wrong lease identity')\"); "
                       "exec(\"if lease_subprocess_options(required=True,expected_mode='" + mode + "') != {'pass_fds':(fd,)}: "
                       "raise RuntimeError('wrong passed descriptors')\")")
                operation.execute(self.root,self.lock,[sys.executable,"-O","-c",child],
                                  consumer=consumer,producer_only=not consumer)

    def test_read_lease_cannot_dispatch_write_required_work(self):
        module = str(Path(operation.__file__).parent)
        child = f"""
import subprocess, sys
sys.path.insert(0, {module!r})
from artifact_operation import Refuse, lease_subprocess_options
try:
    options = lease_subprocess_options(expected_mode="WRITE")
except Refuse as exc:
    if str(exc) != "inherited artifact lease must be WRITE":
        raise
    raise SystemExit(3)
subprocess.run([sys.executable, "-c", "from pathlib import Path; Path('local-fixture').touch()"],
               check=True, **options)
"""
        children = []
        popen = subprocess.Popen

        def record_child(*args, **kwargs):
            process = popen(*args, **kwargs)
            children.append(process)
            return process

        with patch.object(operation.subprocess, "Popen", side_effect=record_child):
            with self.assertRaisesRegex(Refuse, "operation failed"):
                operation.execute(self.root, self.lock, [sys.executable, "-c", child], consumer=True)
        self.assertEqual([process.returncode for process in children], [3],
                         "the child must reject the READ lease, not fail for an unrelated reason")
        self.assertFalse((self.root/"local-fixture").exists())
        self.assertEqual(operation.execute(self.root, self.lock,
            [sys.executable, "-c", child], producer_only=True)["state"], "producer_finished_unenrolled")
        self.assertTrue((self.root/"local-fixture").is_file())

    def test_failed_producer_preserves_original_archive_without_receipt(self):
        with self.assertRaisesRegex(Refuse, "operation failed; no terminal receipt issued"):
            operation.execute(self.root, self.lock,
                [sys.executable, '-c', "from pathlib import Path; Path('image.tar').write_bytes(b'partial'); raise SystemExit(3)"],
                producer_only=True)
        self.assertEqual((self.root/'image.tar').read_bytes(), b'partial')
        self.assertEqual(len(list(self.root.iterdir())), 2)

    def test_nested_import_keeps_exact_lease_after_wrapper_death(self):
        leader = self.root / 'fixture-group'
        ready, finish = self.root/'ready', self.root/'finish'
        leaf = ("import os,time,json; from pathlib import Path; "
            "fd=int(os.environ['FC_ARTIFACT_LEASE_FD']); s=os.fstat(fd); "
            "ready=Path('ready'); tmp=ready.with_suffix('.tmp'); "
            "tmp.write_text(json.dumps([s.st_dev,s.st_ino])); tmp.replace(ready); "
            "exec('for _ in range(1000):\\n if Path(\"finish\").exists(): break\\n time.sleep(.01)\\nelse: raise RuntimeError(\"import timed out\")'); Path('finish-ack').touch()")
        middle = ("import os,sys,subprocess; sys.path.insert(0,"+repr(str(Path(operation.__file__).parent))+"); "
            "from artifact_operation import lease_subprocess_options; "
            "from pathlib import Path; "
            "worker=subprocess.Popen([sys.executable,'-c',"+repr(leaf)+"],**lease_subprocess_options(required=True,expected_mode='WRITE')); "
            "os.close(int(os.environ['FC_ARTIFACT_LEASE_FD'])); Path('middle-closed').touch(); "
            "status=worker.wait(timeout=12); "
            "Path('worker-finished').touch(); "
            "Path('worker-success').touch() if status == 0 else None")
        # The real wrapper gives its child a second session; record that fresh
        # group at the launch boundary so teardown owns both fixture groups.
        track = (
            "import runpy,subprocess,sys; from pathlib import Path; "
            "source=sys.argv.pop(1); sys.path.insert(0,str(Path(source).parent)); "
            "real=subprocess.Popen; marker=Path(sys.argv.pop(1)); "
            "exec(\"def tracked(*a, **k):\\n p=real(*a, **k)\\n "
            "pending=marker.with_suffix('.tmp'); pending.write_text(str(p.pid)); pending.replace(marker)\\n return p\"); "
            "subprocess.Popen=tracked; sys.argv[0]=source; "
            "runpy.run_path(source,run_name='__main__')"
        )
        wrapper = subprocess.Popen([sys.executable, '-c', track, str(Path(operation.__file__)),
            str(leader), '--root', str(self.root),
            '--lock-file', str(self.lock), '--producer-only', '--', sys.executable, '-c', middle],
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
        try:
            for _ in range(200):
                if (ready.exists() and (self.root/"middle-closed").exists()) or wrapper.poll() is not None:
                    break
                time.sleep(.01)
            self.assertTrue(ready.exists())
            self.assertTrue((self.root/"middle-closed").exists())
            self.assertEqual(json.loads(ready.read_text()), [self.lock.stat().st_dev,self.lock.stat().st_ino])
            self.assertIsNone(wrapper.poll(), "wrapper exited before the fixture killed it")
            wrapper.kill()
            self.assertEqual(wrapper.wait(timeout=3), -signal.SIGKILL,
                             "wrapper must exit because it was killed")
            with open_lease(self.lock) as lease:
                with self.assertRaises(BlockingIOError):
                    fcntl.flock(lease,fcntl.LOCK_EX|fcntl.LOCK_NB)
            finish.touch()
            released = False
            for _ in range(200):
                with open_lease(self.lock) as lease:
                    try:
                        fcntl.flock(lease,fcntl.LOCK_EX|fcntl.LOCK_NB)
                        released = True
                        break
                    except BlockingIOError:
                        time.sleep(.01)
            self.assertTrue(released, 'nested child did not release custody after finishing')
            deadline = time.monotonic() + 2
            while not (self.root / 'worker-success').exists() and time.monotonic() < deadline:
                time.sleep(.01)
            self.assertTrue((self.root / 'finish-ack').is_file(), 'leaf did not acknowledge finish')
            self.assertTrue((self.root / 'worker-success').is_file(), 'leaf did not exit successfully')
            self.assertFalse(any(p.name.endswith('.json') for p in self.root.iterdir()))
        finally:
            finish.touch(exist_ok=True)
            # The worker is a separate session and can outlive a reaped wrapper.
            # Give its foreground leaf a chance to see finish before removing root.
            deadline = time.monotonic() + 3
            worker_finished = self.root / 'worker-finished'
            while (wrapper.poll() is None or (leader.exists() and not worker_finished.exists())):
                if time.monotonic() >= deadline:
                    break
                time.sleep(.01)
            if wrapper.poll() is None:
                wrapper.kill()
                wrapper.wait(timeout=3)
            if leader.exists() and not worker_finished.exists():
                try:
                    os.killpg(int(leader.read_text()), signal.SIGKILL)
                except ProcessLookupError:
                    pass
            # Wait for the inherited lease to close, including after forced teardown.
            deadline = time.monotonic() + 3
            while True:
                with open_lease(self.lock) as lease:
                    try:
                        fcntl.flock(lease, fcntl.LOCK_EX | fcntl.LOCK_NB)
                        break
                    except BlockingIOError:
                        if time.monotonic() >= deadline:
                            self.fail('fixture worker retained the lease after teardown')
                time.sleep(.01)


if __name__ == '__main__':
    unittest.main()
