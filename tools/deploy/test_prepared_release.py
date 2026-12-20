from contextlib import nullcontext
import fcntl
import os
import stat
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock, patch

import prepared_release as p


class PreparedWitnessOrderingTest(unittest.TestCase):
    def test_completion_witness_file_sync_precedes_parent_sync(self):
        witness = Path('fixture/preparation-complete.json')
        for fail_parent in (False, True):
            with self.subTest(fail_parent=fail_parent):
                trace = []
                writer = Mock()
                writer.fileno.return_value = 11
                writer.write.side_effect = lambda _data: trace.append('write-witness')
                writer.flush.side_effect = lambda: trace.append('flush-witness')

                def sync(fd):
                    if fd == 11:
                        trace.append('file-sync')
                    else:
                        self.assertEqual(fd, 10)
                        if fail_parent and 'parent-sync-refused' not in trace:
                            trace.append('parent-sync-refused')
                            raise OSError('synthetic directory sync refusal')
                        trace.append('parent-sync')

                fake_os = Mock(
                    O_RDONLY=os.O_RDONLY, O_DIRECTORY=os.O_DIRECTORY, O_NOFOLLOW=os.O_NOFOLLOW,
                    O_WRONLY=os.O_WRONLY, O_CREAT=os.O_CREAT, O_EXCL=os.O_EXCL,
                )
                fake_os.open.side_effect = [10, 11]
                fake_os.fdopen.return_value = nullcontext(writer)
                fake_os.fsync.side_effect = sync
                fake_os.unlink.side_effect = lambda *_args, **_kwargs: trace.append('remove-witness')
                fake_os.close.side_effect = lambda _fd: trace.append('close-parent')
                with patch.object(p, 'os', fake_os):
                    if fail_parent:
                        with self.assertRaisesRegex(OSError, 'synthetic directory sync refusal'):
                            p.durable_new(witness, {'receipt_sha256': 'a' * 64}, completion=True)
                    else:
                        p.durable_new(witness, {'receipt_sha256': 'a' * 64}, completion=True)

                expected = ['write-witness', 'flush-witness', 'file-sync']
                if fail_parent:
                    expected += ['parent-sync-refused', 'remove-witness']
                    fake_os.unlink.assert_called_once_with(witness.name, dir_fd=10)
                else:
                    fake_os.unlink.assert_not_called()
                self.assertEqual(trace, expected + ['parent-sync', 'close-parent'])
                fake_os.close.assert_called_once_with(10)


class PreparedReleaseTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.lease = self.root / 'release.lock'
        self.lease.touch(mode=0o600)
        self.identity = {'source': 'exact-reviewed-source', 'inputs': 'exact-digest'}
        self.current = {'uid': 'deployment', 'generation': 1}
        self.events = []

    def verify(self, fd):
        self.assertEqual(os.fstat(fd).st_ino, self.lease.stat().st_ino)
        return dict(self.current)

    def build(self, fd):
        self.events.append('build')
        (self.root / 'image-manifest.json').write_text('{"image":"qualified"}')

    def prepare(self):
        return p.prepare(self.root, self.lease, self.identity, self.verify, self.build)

    def admit(self, window=lambda: None):
        return p.admit(self.root, self.lease, self.identity, self.verify, window,
                       lambda fd: self.events.append('rollout'), observe_preimage=self.verify)

    def test_prepare_then_defer_and_prompt_admission_builds_once(self):
        self.prepare()
        def closed():
            raise ValueError('existing 20m window closed')
        with self.assertRaises(ValueError):
            self.admit(closed)
        self.assertFalse((self.root/'admission-started.json').exists())
        self.admit()
        self.assertEqual(self.events, ['build', 'rollout'])
        with self.assertRaises(FileExistsError):
            self.admit()
        self.assertEqual(self.events, ['build', 'rollout'])

    def test_persisted_incomplete_preparation_refuses_without_reentry(self):
        # Model only ordinary retained prefixes. Do not simulate storage faults
        # or build/roll out while exercising the public consumer entry point.
        for checkpoint in ("started", "producer-output", "prepared-without-completion"):
            with self.subTest(checkpoint=checkpoint):
                root = self.root / checkpoint
                root.mkdir(mode=0o700)
                p.durable_new(root / "preparation-started.json", {"identity": self.identity})
                if checkpoint != "started":
                    (root / "image-manifest.json").write_text('{"image":"qualified"}')
                if checkpoint == "prepared-without-completion":
                    p.durable_new(root / "prepared-image.json", {
                        "identity": self.identity, "preimage": self.current,
                        "manifest_sha256": p.manifest_hash(root),
                    })
                retained = {path.name: path.read_bytes() for path in root.iterdir()}
                never = lambda fd: self.fail("incomplete state authorized an operation")
                with self.assertRaises(FileNotFoundError):
                    p.admit(root, self.lease, self.identity, never,
                            lambda: self.fail("window was reached"), never, observe_preimage=never)
                with self.assertRaises(FileExistsError):
                    p.prepare(root, self.lease, self.identity, never, never)
                self.assertEqual({path.name: path.read_bytes() for path in root.iterdir()}, retained)

    def test_no_replay_fences_precede_verifier_and_window(self):
        self.prepare()
        self.admit()
        with patch.object(self, 'verify', side_effect=AssertionError('verification replayed')):
            with self.assertRaisesRegex(ValueError, 'admission already started'):
                self.prepare()
            with self.assertRaises(FileExistsError):
                self.admit(lambda: self.fail('window replayed'))
        self.assertEqual(self.events, ['build', 'rollout'])

    def test_preparation_start_entry_fences_before_verification(self):
        (self.root / 'preparation-started.json').symlink_to(self.root / 'absent')
        with patch.object(self, 'verify', side_effect=AssertionError('verification replayed')):
            with self.assertRaises(FileExistsError):
                self.prepare()
        self.assertEqual(self.events, [])

    def test_unknown_preparation_never_replayed(self):
        def failed(fd):
            self.build(fd)
            raise RuntimeError('producer outcome unknown')
        with self.assertRaises(RuntimeError):
            p.prepare(self.root,self.lease,self.identity,self.verify,failed)
        self.assertFalse((self.root/'prepared-image.json').exists())
        with self.assertRaises(FileExistsError):
            self.prepare()
        with self.assertRaises(FileNotFoundError):
            self.admit()
        self.assertEqual(self.events,['build'])

    def test_receipt_size_is_reserved_before_fencing_or_building(self):
        self.current['payload'] = 'x' * p.RECEIPT_LIMIT
        with self.assertRaisesRegex(ValueError, 'receipt too large'):
            self.prepare()
        self.assertEqual(self.events, [])
        self.assertFalse((self.root/'preparation-started.json').exists())
        del self.current['payload']
        self.prepare()
        self.admit()
        self.assertEqual(self.events, ['build', 'rollout'])

    def test_failed_completion_directory_sync_keeps_start_fence(self):
        real_sync = os.fsync
        failed = False
        def fail_completion(fd):
            nonlocal failed
            if stat.S_ISDIR(os.fstat(fd).st_mode) and (self.root/'prepared-image.json').exists():
                failed = True
                raise OSError('completion directory sync failed')
            return real_sync(fd)
        with patch.object(p.os, 'fsync', side_effect=fail_completion):
            with self.assertRaisesRegex(OSError, 'completion directory sync failed'):
                self.prepare()
        self.assertTrue(failed)
        self.assertTrue((self.root/'preparation-started.json').exists())
        self.assertFalse((self.root/'prepared-image.json').exists())
        with self.assertRaises(FileNotFoundError):
            self.admit()
        with self.assertRaises(FileExistsError):
            self.prepare()
        self.assertEqual(self.events, ['build'])

    def test_final_oci_verification_can_outlast_window(self):
        self.prepare()
        calls = 0
        checks = 0
        def verify(fd):
            nonlocal checks
            checks += 1
            return self.verify(fd)
        def window():
            nonlocal calls
            calls += 1
            if checks == 2:
                raise ValueError('window closed during final verification')
        with self.assertRaisesRegex(ValueError, 'window closed during final verification'):
            p.admit(self.root, self.lease, self.identity, verify, window,
                    lambda fd: self.events.append('rollout'), observe_preimage=self.verify)
        self.assertEqual(calls, 2)
        self.assertFalse((self.root/'admission-started.json').exists())
        self.admit()
        self.assertEqual(self.events, ['build', 'rollout'])

    def test_final_window_preimage_change_refuses_without_consuming_preparation(self):
        self.prepare()
        steps = []
        change_on_last_window = True
        def verify(fd):
            steps.append('full OCI verification')
            return self.verify(fd)
        def window():
            steps.append('window')
            if change_on_last_window and steps.count('window') == 2:
                self.current['generation'] += 1
        def observe(fd):
            steps.append('exact preimage refresh')
            return self.verify(fd)
        def rollout(fd):
            self.assertTrue((self.root/'admission-started.json').is_file())
            steps.append('rollout')
        args = (self.root, self.lease, self.identity, verify, window, rollout)
        with self.assertRaisesRegex(ValueError, 'admission observation changed'):
            p.admit(*args, observe_preimage=observe)
        self.assertFalse((self.root/'admission-started.json').exists())
        self.assertTrue((self.root/'prepared-image.json').exists())
        self.assertNotIn('rollout', steps)

        self.current['generation'] -= 1
        steps.clear()
        change_on_last_window = False
        p.admit(*args, observe_preimage=observe)
        self.assertEqual(steps.count('rollout'), 1)
        rollout_index = steps.index('rollout')
        final_window = max(index for index, step in enumerate(steps) if step == 'window')
        self.assertIn('exact preimage refresh', steps[final_window + 1:rollout_index])

    def test_window_closes_during_last_read_without_consuming_preparation(self):
        self.prepare()
        retained = {name: (self.root / name).read_bytes() for name in (
            'prepared-image.json', 'preparation-complete.json',
        )}
        observations = []
        windows = []
        def observe(fd):
            observations.append(fd)
            return self.verify(fd)
        def window():
            windows.append(len(observations))
            if len(observations) == 3:
                raise ValueError('window elapsed during last read')
        with self.assertRaisesRegex(ValueError, 'elapsed during last read'):
            p.admit(self.root, self.lease, self.identity, self.verify, window,
                    lambda fd: self.fail('unexpected rollout'), observe_preimage=observe)
        self.assertEqual(windows, [0, 0, 1, 3])
        self.assertFalse((self.root/'admission-started.json').exists())
        self.assertEqual({name: (self.root / name).read_bytes() for name in retained}, retained)
        self.admit()
        self.assertEqual(self.events, ['build', 'rollout'])

    def test_changed_preimage_output_or_identity_refuses(self):
        for change in ['preimage','output','identity','during_window']:
            with self.subTest(change=change), tempfile.TemporaryDirectory() as tmp:
                oldroot=self.root;self.root=Path(tmp)
                try:
                    self.prepare()
                    if change=='preimage': self.current['generation']+=1
                    if change=='output': (self.root/'image-manifest.json').write_text('different')
                    if change=='identity': self.identity['source']='changed'
                    def window():
                        if change=='during_window':self.current['generation']+=1
                    with self.assertRaises(ValueError):self.admit(window)
                    self.assertFalse((self.root/'admission-started.json').exists())
                finally:self.root=oldroot

    def test_active_release_refuses_before_production(self):
        with self.lease.open('r+') as held:
            fcntl.flock(held,fcntl.LOCK_EX|fcntl.LOCK_NB)
            with self.assertRaises(BlockingIOError):self.prepare()
        self.assertEqual(self.events,[])
        self.assertFalse((self.root/'preparation-started.json').exists())

    def test_preparation_does_not_acquire_backup_lease(self):
        backup=self.root/'backup.lock';backup.touch()
        with backup.open('r+') as held:
            fcntl.flock(held,fcntl.LOCK_EX|fcntl.LOCK_NB)
            self.prepare()
        self.assertEqual(self.events,['build'])

    def test_window_replaced_lease_refuses_before_rollout(self):
        self.prepare()
        def window():
            self.lease.rename(self.root/'old-release.lock')
            self.lease.touch(mode=0o600)
        # verify's documented contract returns preimage; the helper itself must
        # enforce lease identity rather than relying on this callback to do it.
        with self.assertRaises(ValueError):
            p.admit(self.root,self.lease,self.identity,lambda fd:dict(self.current),window,
                    lambda fd:self.events.append('rollout'), observe_preimage=self.verify)
        self.assertEqual(self.events,['build'])
        self.assertFalse((self.root/'admission-started.json').exists())

    def test_lease_replacement_only_during_final_window(self):
        self.prepare()
        calls = []
        def window():
            calls.append('window')
            if len(calls) == 4:
                self.lease.rename(self.root/'old-release.lock')
                self.lease.touch(mode=0o600)
        with self.assertRaisesRegex(ValueError, 'release lease replaced'):
            self.admit(window)
        self.assertEqual(len(calls), 4)
        self.assertEqual(self.events, ['build'])
        self.assertFalse((self.root/'admission-started.json').exists())

    def test_special_metadata_refused_before_read(self):
        for name, reader in [('image-manifest.json', lambda path: p.manifest_hash(path.parent)),
                             ('prepared-image.json', p.read_receipt)]:
            entry = self.root/name
            entry.mkdir()
            with self.subTest(name=name), self.assertRaisesRegex(ValueError, 'invalid metadata file'):
                reader(entry)

    def test_changed_lease_before_build_or_receipt_fences(self):
        def replace():
            self.lease.rename(self.root/'old-release.lock')
            self.lease.touch(mode=0o600)
        def verify(fd):
            replace()
            return dict(self.current)
        with self.assertRaises(ValueError):
            p.prepare(self.root,self.lease,self.identity,verify,self.build)
        self.assertEqual(self.events,[])
        self.assertFalse((self.root/'preparation-started.json').exists())



class PreparedReleaseCallbackTest(unittest.TestCase):
    def mock_admission(self, receipt, identity, verify, observe, *, error=None):
        completed = {'receipt_sha256': p.hashlib.sha256(p.encode_receipt(receipt)).hexdigest()}
        rollout = Mock(return_value='inert rollout callback')
        with (
            patch.object(p, 'custody', return_value=nullcontext(7)),
            patch.object(p, 'validate_custody'),
            patch.object(p, 'refuse_existing_start'),
            patch.object(p, 'read_receipt', side_effect=[completed, receipt]),
            patch.object(p, 'manifest_hash', return_value=receipt['manifest_sha256']),
            patch.object(p, 'durable_new') as durable_new,
        ):
            def admit():
                return p.admit(Path('unused'), 'unused-lock', identity, verify,
                               lambda: None, rollout, observe_preimage=observe)

            if error:
                with self.assertRaisesRegex(ValueError, error):
                    admit()
                durable_new.assert_not_called()
                rollout.assert_not_called()
            else:
                self.assertEqual(admit(), 'inert rollout callback')
                durable_new.assert_called_once_with(Path('unused/admission-started.json'), {'identity': identity})
                rollout.assert_called_once_with(7)

    def test_admission_accepts_values_equivalent_to_the_recorded_json(self):
        identity = {'selection': ('current', 'rollback'), 'generation': 1}
        preimage = {'slots': ('current', 'rollback'), 'generation': 1}
        receipt = p.json.loads(p.encode_receipt(
            {'identity': identity, 'preimage': preimage, 'manifest_sha256': '0' * 64}))
        verify, observe = Mock(return_value=preimage), Mock(return_value=preimage)
        self.mock_admission(receipt, identity, verify, observe)
        self.assertEqual((verify.call_count, observe.call_count), (2, 4))

    def test_admission_refuses_other_json_types_at_each_comparison(self):
        identity = {'generation': 1}
        preimage = {'generation': 1}
        changed = {'generation': True}
        receipt = {'identity': identity, 'preimage': preimage, 'manifest_sha256': '0' * 64}
        self.mock_admission(receipt, changed, Mock(return_value=preimage),
                            Mock(return_value=preimage), error='prepared identity/output changed')
        for phase in range(6):
            with self.subTest(phase=phase):
                observations = [preimage] * 6
                observations[phase] = changed
                self.mock_admission(
                    receipt, identity, Mock(side_effect=observations[:2]),
                    Mock(side_effect=observations[2:]),
                    error='current preimage changed' if phase == 0 else 'admission observation changed',
                )

    def test_final_window_preimage_change_preserves_preparation_and_refuses_fence(self):
        identity = {'source': 'reviewed-source'}
        current = {'uid': 'deployment', 'generation': 1}
        receipt = {'identity': identity, 'preimage': dict(current), 'manifest_sha256': '0' * 64}
        completed = {'receipt_sha256': p.hashlib.sha256(p.encode_receipt(receipt)).hexdigest()}
        windows = []
        observations = []

        def window():
            windows.append(len(observations))
            if len(windows) == 4:
                current['generation'] += 1

        def observe(fd):
            self.assertEqual(fd, 7)
            observations.append(current['generation'])
            return dict(current)

        rollout = lambda fd: self.fail('rollout must not run')
        with (
            patch.object(p, 'custody', return_value=nullcontext(7)),
            patch.object(p, 'validate_custody'),
            patch.object(p, 'refuse_existing_start'),
            patch.object(p, 'read_receipt', side_effect=[completed, receipt]),
            patch.object(p, 'manifest_hash', return_value=receipt['manifest_sha256']),
            patch.object(p, 'durable_new') as durable_new,
        ):
            with self.assertRaisesRegex(ValueError, 'admission observation changed'):
                p.admit(Path('unused'), 'unused-lock', identity, lambda _: dict(current),
                        window, rollout, observe_preimage=observe)
            durable_new.assert_not_called()

        self.assertEqual(windows, [0, 0, 1, 3])
        self.assertEqual(observations, [1, 1, 1, 2])
        self.assertEqual(receipt['preimage']['generation'], 1)


if __name__=='__main__':unittest.main()
