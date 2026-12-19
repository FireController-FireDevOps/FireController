import unittest
import hashlib
import json
from unittest.mock import patch
from test_bounded_rehearsal import BoundedFixture
import bounded_rehearsal as bounded
import rehearsal_operation as operation
from artifact_retention import Refuse


class FailureTimestampTests(unittest.TestCase):
    def test_overflow_is_a_typed_failure_identity_refusal(self):
        from failed_equivalent import START_FIELDS, validate_proof

        started = dict.fromkeys(START_FIELDS)
        started.update(version=1, kind="replayable-rehearsal-not-enrolled",
                       source_sha256="a" * 64, runner_sha256="b" * 64,
                       source_revision="c" * 40, operation="fixture", root="/fixture",
                       source_path="/fixture/source", runner_path="/fixture/runner",
                       lease_identity=[1, 4])
        proof = dict(started, state="failed_foreground_reaped", exit_code=45,
                     finished_at=100, work_identity=[1, 2], output_identity=[1, 3],
                     output_sha256="d" * 64)
        validate_proof(proof, started)
        with self.assertRaisesRegex(Refuse, "invalid complete failure identity"):
            validate_proof(dict(proof, finished_at=10**400), started)


    def test_start_version_must_be_an_integer_even_when_equal(self):
        from failed_equivalent import START_FIELDS, validate_proof

        started = dict.fromkeys(START_FIELDS)
        started.update(version=1, kind="replayable-rehearsal-not-enrolled",
                       source_sha256="a" * 64, runner_sha256="b" * 64,
                       source_revision="c" * 40, operation="fixture", root="/fixture",
                       source_path="/fixture/source", runner_path="/fixture/runner",
                       lease_identity=[1, 4])
        proof = dict(started, state="failed_foreground_reaped", exit_code=45,
                     finished_at=100, work_identity=[1, 2], output_identity=[1, 3],
                     output_sha256="d" * 64)
        validate_proof(proof, started)
        for value in (True, 1.0):
            with self.subTest(value=value), self.assertRaisesRegex(Refuse, "invalid complete failure identity"):
                validate_proof(proof, dict(started, version=value))


class FailedEquivalentTests(BoundedFixture, unittest.TestCase):
    def test_bounded_record_accepts_escaped_unicode_producer_paths(self):
        from failed_equivalent import read_record

        from pathlib import Path
        record = Path(self.base / 'identity.json')
        pathname = '/' + '/'.join(['å' * 100] * 10)
        identity = dict(source_path=pathname, runner_path=pathname, root=pathname)
        with record.open('x', encoding='ascii') as fixture:
            record.chmod(0o600)
            json.dump(identity, fixture, ensure_ascii=True)
        self.assertGreater(record.stat().st_size, 16384)
        self.assertEqual(read_record(record), identity)

    def test_supervised_empty_receipt_requires_empty_digest_and_positive_runner(self):
        import supervised_equivalent as supervised

        work = self.root / 'receipt'
        work.mkdir(mode=0o700)
        operation.new_json(work / 'started.json', {})
        data = work / 'data'
        data.mkdir(mode=0o700)
        for digest, runner_bytes, valid in ((hashlib.sha256(b'').hexdigest(), 1, True),
                                            ('f' * 64, 1, False),
                                            (hashlib.sha256(b'').hexdigest(), 0, False)):
            proof = {'output_sha256': digest, 'source_sha256': digest}
            receipt = dict(version=1, state='verified_supervised_equivalents_removed',
                           evidence=proof, database_bytes=0, runner_bytes=runner_bytes,
                           runner_identity=[1, 2])
            files = {supervised.RECEIPT: receipt,
                     supervised.INTENT: dict(receipt, state='prepared'),
                     'supervised-failure.json': proof}
            with self.subTest(digest=digest, runner_bytes=runner_bytes),                  patch.object(supervised.common, 'read_record', side_effect=lambda p: files[p.name]),                  patch.object(supervised, 'validate_record'):
                if valid:
                    supervised.verify_disposed(work)
                else:
                    with self.assertRaisesRegex(Refuse, "invalid supervised byte counts" if runner_bytes == 0
                                                else "invalid supervised equivalence"):
                        supervised.verify_disposed(work)

    def test_failed_identical_opt_in_preserves_failure_and_source_frees_slot(self):
        self.set_runner('raise SystemExit(7)')
        for name in ('first','second'):
            with self.assertRaises(operation.KnownForegroundFailure):
                self.bounded(operation=name, discard_failed_equivalent=True)
            work=self.root/name
            self.assertFalse((work/'data/firecontroller.sqlite').exists())
            self.assertTrue((work/'failure.json').exists())
            self.assertTrue((work/'failed-disposal-intent.json').exists())
            receipt=json.loads((work/'failed-equivalent-disposal.json').read_text())
            self.assertEqual(receipt['bytes'],len(self.original))
            self.assertEqual(receipt['evidence']['exit_code'],7)
            bounded.failed_equivalent.verify_disposed(work)
            dev, ino = bounded.failed_equivalent.identity(work)
            with patch.object(bounded.failed_equivalent, 'identity', return_value=[dev, ino + 1]):
                with self.assertRaisesRegex(Refuse, 'unproven failed disposition'):
                    bounded.failed_equivalent.verify_disposed(work)
            self.assertEqual(self.source.read_bytes(),self.original)
            self.assertFalse((work/'terminal.json').exists())

    def test_failed_empty_equivalent_receipt_does_not_hold_admission(self):
        self.source.write_bytes(b'')
        self.args['source_sha256']=hashlib.sha256(b'').hexdigest()
        self.set_runner('raise SystemExit(7)')
        for name in ('first','second'):
            with self.assertRaises(operation.KnownForegroundFailure):
                self.bounded(operation=name, discard_failed_equivalent=True)
            work=self.root/name
            self.assertFalse((work/'data/firecontroller.sqlite').exists())
            receipt=json.loads((work/'failed-equivalent-disposal.json').read_text())
            self.assertEqual(receipt['bytes'],0)
            self.assertEqual(self.source.read_bytes(),b'')

    def test_failed_unique_retained_even_opt_in(self):
        self.set_runner(self.code+'\nraise SystemExit(7)')
        with self.assertRaises(operation.KnownForegroundFailure):
            self.bounded(discard_failed_equivalent=True)
        self.assertTrue((self.root/'first/data/firecontroller.sqlite').exists())
        self.assertFalse((self.root/'first/failed-disposal-intent.json').exists())
        with self.assertRaisesRegex(Refuse,'explicit disposition'):
            self.bounded(operation='second',discard_failed_equivalent=True)

    def test_failed_identical_default_retained(self):
        self.set_runner('raise SystemExit(7)')
        with self.assertRaises(operation.KnownForegroundFailure):self.bounded()
        self.assertTrue((self.root/'first/data/firecontroller.sqlite').exists())
        self.assertFalse((self.root/'first/failed-equivalent-disposal.json').exists())

    def test_replaced_budget_lease_refuses_before_intent(self):
        self.set_runner('raise SystemExit(7)')
        original=bounded.operation.execute
        def run(**args):
            try:return original(**args)
            finally:self.budget.unlink();self.budget.touch(mode=0o600)
        with patch.object(bounded.operation,'execute',side_effect=run):
            with self.assertRaises(operation.KnownForegroundFailure) as failure:
                self.bounded(discard_failed_equivalent=True)
            self.assertIsInstance(failure.exception.__cause__, Refuse)
            self.assertRegex(str(failure.exception.__cause__), 'lease replaced')
        self.assertTrue((self.root/'first/data/firecontroller.sqlite').exists())
        self.assertFalse((self.root/'first/failed-disposal-intent.json').exists())

    def test_source_change_after_failure_refuses_before_intent(self):
        self.set_runner('raise SystemExit(7)')
        original=bounded.operation.execute
        def run(**args):
            try:return original(**args)
            finally:self.source.write_bytes(b'changed')
        with patch.object(bounded.operation,'execute',side_effect=run):
            with self.assertRaises(operation.KnownForegroundFailure) as failure:
                self.bounded(discard_failed_equivalent=True)
            self.assertIsInstance(failure.exception.__cause__, Refuse)
            self.assertRegex(str(failure.exception.__cause__), 'identity mismatch')
        self.assertEqual((self.root/'first/data/firecontroller.sqlite').read_bytes(),self.original)
        self.assertFalse((self.root/'first/failed-disposal-intent.json').exists())

    def test_empty_start_after_real_failure_refuses_before_delete(self):
        self.set_runner('raise SystemExit(7)')
        original=bounded.operation.execute
        def run(**args):
            try:return original(**args)
            finally:(self.root/'first/started.json').write_text('{}')
        with patch.object(bounded.operation,'execute',side_effect=run):
            with self.assertRaises(operation.KnownForegroundFailure) as failure:
                self.bounded(discard_failed_equivalent=True)
            self.assertIsInstance(failure.exception.__cause__, Refuse)
            self.assertRegex(str(failure.exception.__cause__), 'complete failure')
        self.assertEqual((self.root/'first/data/firecontroller.sqlite').read_bytes(),self.original)
        self.assertFalse((self.root/'first/failed-disposal-intent.json').exists())

    def test_missing_both_digests_cannot_free_admission(self):
        self.set_runner('raise SystemExit(7)')
        with self.assertRaises(operation.KnownForegroundFailure):self.bounded(discard_failed_equivalent=True)
        work=self.root/'first'
        for name in ('failure.json','failed-disposal-intent.json','failed-equivalent-disposal.json'):
            p=work/name;body=json.loads(p.read_text());proof=body if name=='failure.json' else body['evidence']
            del proof['source_sha256'];del proof['output_sha256'];p.write_text(json.dumps(body))
        before={p.name:p.read_bytes() for p in work.iterdir() if p.is_file()}
        with self.assertRaisesRegex(Refuse,'complete failure'):
            self.bounded(operation='second',discard_failed_equivalent=True)
        self.assertFalse((self.root/'second').exists())
        self.assertEqual({p.name:p.read_bytes() for p in work.iterdir() if p.is_file()},before)
