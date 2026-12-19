import errno
import fcntl
import hashlib
import json
import os
from pathlib import Path
import select
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from unittest.mock import patch

import coordinator_split_adapter as adapter
from render_split_coordinator import render
from split_test_fixture import TEMPLATE, OLD_ROOT

class BoundaryTest(unittest.TestCase):
    def test_preimport_hash_refusal_does_not_execute_tampered_module(self):
        original=TEMPLATE
        canonical='/root/firecontroller-operations/release-proof-new'
        generated=render(original,canonical,hashlib.sha256(original).hexdigest(),OLD_ROOT)
        for mode in ['good','tampered','missing_closure','missing_deploy','tampered_deploy','missing_image',
                     'missing_rollout','missing_proof','missing_binary','tampered_image']:
            with self.subTest(mode=mode),tempfile.TemporaryDirectory() as tmp:
                root=Path(tmp);marker=root/'executed'
                deploy=root/'release/tools/deploy';deploy.mkdir(parents=True)
                def load_marker(module):
                    return ("from pathlib import Path\n"
                            f"Path({str(root / f'loaded-{module}')!r}).touch()\n")
                (deploy/'artifact_retention.py').write_text(load_marker('retention'))
                (root/'coordinator_split_adapter.py').write_text(
                    load_marker('adapter') +
                    "from dataclasses import dataclass\n"
                    "import prepared_release\nimport prepared_image_content\n"
                    "@dataclass(frozen=True, kw_only=True)\n"
                    "class OperationalContext:\n"
                    " root: Path\n"
                    " source: str\n"
                    " release_lease: Path\n"
                    " call: object\n"
                    " preimage: object\n"
                    " window: object\n"
                    " prior_image: str | None = None\n"
                    "def run(operational, mode, manifest_bytes):\n"
                    " assert prepared_release.QUALIFIED == prepared_image_content.QUALIFIED == 'fixture'\n"
                    " assert Path(__file__).parent == operational.root\n"
                    " assert mode == '--prepare-reviewed-image'\n"
                    " (operational.root/'executed').write_text('ran')\n")
                for name in ['prepared_release.py','prepared_image_content.py','owned_group.py','image.py','rollout.py',
                             'canonical-proof.json','release/bin/fcd']:
                    (root/name).parent.mkdir(parents=True,exist_ok=True)
                    (root/name).write_text('# synthetic closure\n')
                for name in ('prepared_release.py','prepared_image_content.py'):
                    (root/name).write_text(load_marker(name) + "QUALIFIED = 'fixture'\n")
                hashes={str(p.relative_to(root)):hashlib.sha256(p.read_bytes()).hexdigest() for p in root.rglob('*') if p.is_file()}
                if mode=='missing_closure':hashes.pop('prepared_release.py')
                if mode=='missing_deploy':hashes.pop('release/tools/deploy/artifact_retention.py')
                omitted={'missing_image':'image.py','missing_rollout':'rollout.py',
                         'missing_proof':'canonical-proof.json','missing_binary':'release/bin/fcd'}
                if mode in omitted:hashes.pop(omitted[mode])
                (root/'execution-hashes.json').write_text(json.dumps(hashes))
                (root/'execution-review.json').write_text(json.dumps({'state':'independently_reviewed','source':'source','hashes':hashes}))
                if mode=='tampered':
                    with (root/'coordinator_split_adapter.py').open('a') as out:out.write("Path("+repr(str(marker))+").write_text('BAD')\n")
                if mode=='tampered_deploy':
                    (deploy/'artifact_retention.py').write_text("from pathlib import Path\nPath("+repr(str(marker))+").write_text('BAD')\n")
                if mode=='tampered_image':(root/'image.py').write_text('# changed fixture\n')
                # The renderer enforces production path syntax; substitute only
                # that fixed path so the actual entrypoint runs in this fixture.
                script=root/'generated.py'
                script.write_text(generated.replace(repr(canonical),repr(tmp),1))
                result=subprocess.run([sys.executable,'-I','-S','-B',str(script),'--prepare-reviewed-image'],
                                      capture_output=True,timeout=5)
                self.assertEqual(result.returncode==0,mode=='good',result.stderr)
                self.assertEqual(marker.exists(),mode=='good')
                expected = {'loaded-adapter', 'loaded-retention', 'loaded-prepared_release.py',
                            'loaded-prepared_image_content.py'} if mode == 'good' else set()
                self.assertEqual({path.name for path in root.glob('loaded-*')}, expected)

    def test_content_reader_bounds_stdout_and_stderr_separately(self):
        for stream, limit in [(1, 16), (2, adapter.MAX_CONTENT_STDERR)]:
            with self.subTest(stream=stream):
                amount = limit + 1
                command = [sys.executable, '-c',
                           f'import os; os.write({stream}, b"x" * {amount})']
                with self.assertRaisesRegex(ValueError, ('stdout' if stream == 1 else 'stderr')):
                    adapter.read_blob(command, (), max_bytes=16)
        command = [sys.executable, '-c', 'import os; os.write(1, b"fixed")']
        self.assertEqual(adapter.read_blob(command, (), max_bytes=5), b'fixed')

    def test_retained_layer_stream_checks_size_and_digest_without_returning_bytes(self):
        command = [sys.executable, '-c',
                   'import sys; sys.stdout.buffer.write(b"fixed" * 30000)']
        content = b'fixed' * 30000
        digest = 'sha256:' + hashlib.sha256(content).hexdigest()
        self.assertIsNone(adapter.read_blob(command, (), max_bytes=len(content),
                                            expected_digest=digest))
        with self.assertRaisesRegex(ValueError, 'size changed'):
            adapter.read_blob(command, (), max_bytes=len(content) + 1,
                              expected_digest=digest)
        with self.assertRaisesRegex(ValueError, 'digest changed'):
            adapter.read_blob(command, (), max_bytes=len(content),
                              expected_digest='sha256:' + '0' * 64)

    def test_content_reader_timeout_kills_inherited_lock_holder(self):
        if not hasattr(os,'pidfd_open') or not hasattr(signal,'pidfd_send_signal'):
            self.skipTest('pidfd support required for timeout containment check')
        try:
            probe=os.pidfd_open(os.getpid())
            try:
                signal.pidfd_send_signal(probe,0)
            finally:
                os.close(probe)
        except OSError as exc:
            if exc.errno in (errno.ENOSYS,errno.ENOTSUP,errno.EPERM):
                self.skipTest('pidfd support unavailable: '+str(exc))
            raise
        with tempfile.TemporaryDirectory() as tmp:
            path=Path(tmp)/'lease';path.touch()
            ready=Path(tmp)/'descendant-ready'
            code="""import subprocess,sys,time
child = """ + repr("""import os,sys,time
from pathlib import Path
os.fstat(int(sys.argv[1]))
ready=Path(sys.argv[2])
temp=ready.with_suffix('.tmp')
temp.write_text(str(os.getpid()))
temp.replace(ready)
time.sleep(30)
""") + """
subprocess.Popen([sys.executable,'-c',child,*sys.argv[1:]],pass_fds=(int(sys.argv[1]),))
time.sleep(30)
"""
            popen=subprocess.Popen
            with path.open('r+') as held:
                fcntl.flock(held,fcntl.LOCK_EX)
                descendant_fd=None
                def start(*args,**kwargs):
                    nonlocal descendant_fd
                    child=popen(*args,**kwargs)
                    try:
                        deadline=time.monotonic()+5
                        while not ready.exists():
                            if time.monotonic()>=deadline or child.poll() is not None:
                                self.fail('descendant did not inherit the lease and become ready')
                            time.sleep(.01)
                        descendant_fd=os.pidfd_open(int(ready.read_text()))
                        self.assertFalse(select.select([descendant_fd],[],[],0)[0])
                        return child
                    except BaseException:
                        try:os.killpg(child.pid,signal.SIGKILL)
                        except ProcessLookupError:pass
                        child.communicate(timeout=5)
                        raise
                try:
                    started = time.monotonic()
                    with patch.object(adapter.subprocess,'Popen',side_effect=start):
                        with self.assertRaises(subprocess.TimeoutExpired):
                            adapter.read_blob([sys.executable,'-c',code,str(held.fileno()),str(ready)],
                                              (held.fileno(),),timeout=.1)
                    self.assertLess(time.monotonic() - started, 12,
                                    'reader cleanup waited for the 30-second natural exit')
                    self.assertIsNotNone(descendant_fd)
                    self.assertTrue(select.select([descendant_fd],[],[],5)[0],
                                    'the lease-holding descendant did not exit')
                finally:
                    if descendant_fd is not None:
                        if not select.select([descendant_fd],[],[],0)[0]:
                            try:signal.pidfd_send_signal(descendant_fd,signal.SIGKILL)
                            except ProcessLookupError:pass
                        os.close(descendant_fd)
            with path.open('r+') as probe:fcntl.flock(probe,fcntl.LOCK_EX|fcntl.LOCK_NB)

if __name__=='__main__':unittest.main()
