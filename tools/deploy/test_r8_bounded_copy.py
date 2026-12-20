import io
from pathlib import Path
import tempfile
import unittest

import rehearsal_operation as operation
from supervised_failure import require_normal_exit


class SourceCopyTest(unittest.TestCase):
    def test_replaced_source_is_refused_before_copying_any_bytes(self):
        with tempfile.TemporaryDirectory() as directory:
            source = Path(directory) / 'source'
            source.write_bytes(b'good')
            expected = source.stat()
            source.rename(source.with_suffix('.old'))
            source.write_bytes(b'evil')
            output = io.BytesIO()
            with self.assertRaisesRegex(operation.Refuse, 'changed before copy'):
                operation.copy_verified_input(source, expected, output, 4)
            self.assertEqual(output.getvalue(), b'')

    def test_growth_during_copy_never_writes_more_than_budgeted(self):
        with tempfile.TemporaryDirectory() as directory:
            runner = Path(directory) / 'runner'
            runner.write_bytes(b'good')
            expected = runner.stat()

            class GrowingOutput(io.BytesIO):
                grew = False

                def write(self, chunk):
                    if not self.grew:
                        self.grew = True
                        with runner.open('ab') as original:
                            original.write(b'x' * 8192)
                    return super().write(chunk)

            output = GrowingOutput()
            with self.assertRaisesRegex(operation.Refuse, 'verified input changed during copy'):
                operation.copy_verified_input(runner, expected, output, 16384)
            self.assertEqual(output.getvalue(), b'good')
            self.assertEqual(runner.stat().st_size, 4 + 8192)

    def test_exact_source_is_copied(self):
        with tempfile.TemporaryDirectory() as directory:
            source = Path(directory) / 'source'
            source.write_bytes(b'good')
            output = io.BytesIO()
            operation.copy_verified_input(source, source.stat(), output, 4)
            self.assertEqual(output.getvalue(), b'good')


class NormalExitTest(unittest.TestCase):
    def test_horizontal_padding_keeps_strict_normal_exit_contract(self):
        success = b'  Finished with result: success\n'
        status = b'\t Main processes terminated with: code=exited, status=0/SUCCESS\n'
        require_normal_exit(success + status, 4096)
        for body in (success + status * 2,
                     success + status.replace(b'exited', b'killed'),
                     success + status.replace(b'0/SUCCESS', b'1/FAILURE')):
            with self.subTest(body=body), self.assertRaisesRegex(operation.Refuse, "normal supervised exit unproven"):
                require_normal_exit(body, 4096)
