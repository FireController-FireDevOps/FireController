"""Verify the isolated helper fixture inventory without launching a rehearsal."""
import hashlib
import json
from pathlib import Path
import tempfile
import unittest

import prepare_rehearsal as prepare


def write_fixture_helper_package(package, source):
    required = prepare.SCOPED_HELPERS | prepare.FAILED_HELPERS
    names = required | {'prepare_rehearsal.py', 'prepare_successor.py'}
    hashes = {}
    for name in sorted(names):
        body = (source / name).read_bytes()
        (package / name).write_bytes(body)
        hashes[name] = hashlib.sha256(body).hexdigest()
    (package / 'manifest.json').write_text(
        json.dumps({'sha256': hashes, 'kind': 'isolated-qualified-helper-package'})
    )


class PackagedHelperInventoryTests(unittest.TestCase):
    def test_fixture_contains_complete_scoped_and_failed_cleanup_inventory(self):
        scoped_required = {
            'rehearsal_storage.py', 'rehearsal_storage_contract.py',
            'rehearsal_launch_contract.py',
        }
        self.assertLessEqual(scoped_required, prepare.SCOPED_HELPERS)
        required = prepare.SCOPED_HELPERS | prepare.FAILED_HELPERS
        names = required | {'prepare_rehearsal.py', 'prepare_successor.py'}
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp)
            source, package = base / 'source', base / 'package'
            source.mkdir()
            package.mkdir()
            for name in names:
                (source / name).write_bytes(name.encode('ascii'))
            write_fixture_helper_package(package, source)
            manifest = json.loads((package / 'manifest.json').read_text())
            self.assertEqual(set(manifest['sha256']), names)
            prepare.verify_failed_helpers(package, required, checked_manifest=manifest)


if __name__ == "__main__":
    unittest.main()
