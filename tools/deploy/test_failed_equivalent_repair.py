import json
import os
from pathlib import Path
import subprocess
import sys
import unittest
from unittest.mock import patch
from test_bounded_rehearsal import BoundedFixture
import bounded_rehearsal as bounded
import rehearsal_operation as operation
import failed_equivalent_repair as repair
from artifact_retention import Refuse


class InterruptedFailureTests(BoundedFixture, unittest.TestCase):
    def run_crash(self, boundary):
        self.set_runner("from pathlib import Path; Path('tmp').mkdir(); raise SystemExit(7)")
        args={k:str(v) if isinstance(v,Path) else v for k,v in self.args.items()}
        args.update(budget_lease=str(self.budget),source_lease=str(self.source_lock),discard_failed_equivalent=True)
        record=self.base/'args.json';record.write_text(json.dumps(args))
        result=subprocess.run([sys.executable,__file__,'crash',str(record),boundary],capture_output=True,timeout=10)
        self.assertEqual(result.returncode,73,result.stderr)

    def settle(self):
        return repair.settle_absent(self.args,budget_lease=self.budget,source_lease=self.source_lock)

    def test_supervised_request_refuses_before_opening_any_custody(self):
        with patch.object(bounded, 'bounded_custody') as custody:
            with self.assertRaisesRegex(Refuse, 'supervised failure'):
                repair.settle_absent(dict(self.args, supervised=True),
                                     budget_lease=self.budget, source_lease=self.source_lock)
        custody.assert_not_called()

    def test_crash_after_unlink_settles_without_deleting_anything(self):
        self.run_crash('unlinked')
        work=self.root/'first'
        self.assertFalse((work/'data/firecontroller.sqlite').exists())
        self.assertFalse((work/'failed-equivalent-disposal.json').exists())
        before={p:p.read_bytes() for p in work.iterdir() if p.is_file()}
        lease = Path(self.args['lease'])
        lease.chmod(0o400)
        with patch.object(bounded, 'open_lease', wraps=bounded.open_lease) as open_custody:
            result = self.settle()
        open_custody.assert_any_call(self.args['lease'], readonly=True)
        self.assertTrue(result['failure_preserved'])
        self.assertEqual({p:p.read_bytes() for p in before},before)
        self.assertEqual(self.source.read_bytes(),self.original)
        receipt = work / 'failed-equivalent-disposal.json'
        retained_inode = receipt.stat().st_ino
        with patch.object(operation, 'new_json') as publish:
            self.assertEqual(self.settle(), result)
        publish.assert_not_called()
        self.assertEqual(receipt.stat().st_ino, retained_inode)
        bounded.admit(self.root)

    def test_crash_before_unlink_retains_output_and_fences(self):
        self.run_crash('intent')
        output=self.root/'first/data/firecontroller.sqlite'
        with self.assertRaisesRegex(Refuse,'never removes'):self.settle()
        self.assertEqual(output.read_bytes(),self.original)
        self.assertFalse((self.root/'first/failed-equivalent-disposal.json').exists())

    def test_boolean_intent_version_refused(self):
        self.run_crash('unlinked')
        path=self.root/'first/failed-disposal-intent.json'
        body=json.loads(path.read_text());body['version']=True;path.write_text(json.dumps(body))
        with self.assertRaisesRegex(Refuse,'unqualified interrupted'):self.settle()
        self.assertFalse((self.root/'first/failed-equivalent-disposal.json').exists())

    def test_repair_changed_source_refuses(self):
        self.run_crash('unlinked');self.source.write_bytes(b'changed')
        with self.assertRaisesRegex(Refuse,'identity mismatch'):self.settle()
        self.assertFalse((self.root/'first/failed-equivalent-disposal.json').exists())

    def test_repair_invalid_retained_report_refuses_before_settlement(self):
        self.run_crash('unlinked')
        work = self.root / 'first'
        (work / 'rehearsal.json').mkdir()
        with self.assertRaisesRegex(Refuse, "unsafe retained failure report"):
            self.settle()
        self.assertFalse((work / 'failed-equivalent-disposal.json').exists())

    def test_repair_normalized_source_path_cannot_bypass_sidecar_guard(self):
        self.run_crash('unlinked')
        self.args['source'] = f"{self.source.parent}/./{self.source.name}"
        wal = Path(str(self.source) + '-wal')
        wal.write_bytes(b'wal')
        with self.assertRaisesRegex(Refuse, 'repair source sidecar'):
            self.settle()
        self.assertFalse((self.root / 'first/failed-equivalent-disposal.json').exists())
        wal.unlink()
        self.assertTrue(self.settle()['failure_preserved'])
        self.assertEqual(self.source.read_bytes(), self.original)

    def test_settled_failure_with_nonempty_tmp_still_blocks_admission(self):
        self.run_crash('unlinked')
        self.settle()
        work = self.root / 'first'
        (work / 'tmp' / 'unexpected').write_text('preserve')
        with self.assertRaisesRegex(Refuse, "unexpected retained failure artifact"):
            bounded.admit(self.root)
        self.assertEqual((work / 'tmp' / 'unexpected').read_text(), 'preserve')


if __name__=='__main__':
    if len(sys.argv)>1 and sys.argv[1]=='crash':
        args=json.loads(Path(sys.argv[2]).read_text());boundary=sys.argv[3]
        original_json=operation.new_json;original_unlink=Path.unlink
        def record(path,body):
            original_json(path,body)
            if boundary=='intent' and path.name=='failed-disposal-intent.json':os._exit(73)
        def unlink(path,*a,**kw):
            original_unlink(path,*a,**kw)
            if boundary=='unlinked' and path.name=='firecontroller.sqlite':os._exit(73)
        with patch.object(operation,'new_json',record),patch.object(Path,'unlink',unlink):bounded.execute(**args)
    else:unittest.main()
