import copy
import gzip
import hashlib
import io
import json
import tarfile
import unittest
from prepared_image_content import GZIP_LAYER, verify_content

class ContentTest(unittest.TestCase):
    def setUp(self):
        self.binary = b'qualified build fixture'
        self.binary_hash = hashlib.sha256(self.binary).hexdigest()
        self.prepare(self.binary)

    def prepare(self, binary, *, diff_id=None):
        self.blobs = {}
        def add(raw):
            digest = 'sha256:' + hashlib.sha256(raw).hexdigest()
            self.blobs[digest] = raw
            return {'digest': digest, 'size': len(raw)}
        out = io.BytesIO()
        with tarfile.open(fileobj=out, mode='w') as archive:
            member = tarfile.TarInfo('fcd')
            member.size, member.mode = len(binary), 0o555
            archive.addfile(member, io.BytesIO(binary))
        plain = out.getvalue()
        self.layer = {'mediaType': GZIP_LAYER, **add(gzip.compress(plain, mtime=0))}
        cfg = add(json.dumps({
            'config': {'Labels': {'org.opencontainers.image.revision': 'source'}},
            'rootfs': {'diff_ids': [diff_id or 'sha256:' + hashlib.sha256(plain).hexdigest()]},
        }).encode())
        mf = add(json.dumps({'schemaVersion': 2, 'config': cfg, 'layers': [self.layer]}).encode())
        self.report = {'source': 'source', 'binary_sha256': self.binary_hash, 'previous_image': 'old',
                       'archive_sha256': 'archive', 'unchanged_runtime_config': True,
                       'source_revision_label_only': True, 'added_layer_files': ['fcd'],
                       'image': 'localhost/firecontroller@' + mf['digest']}

    def verify(self):
        return verify_content(self.report, 'source', self.binary_hash, 'old', 'archive',
                              self.blobs.__getitem__)

    def test_expected_build_does_not_match_a_different_build_fixture(self):
        self.prepare(b'different ordinary build fixture')
        with self.assertRaisesRegex(ValueError, 'qualified fcd'):
            self.verify()

    def test_image_config_diff_must_match_uncompressed_layer(self):
        self.prepare(self.binary, diff_id='sha256:' + '0' * 64)
        with self.assertRaisesRegex(ValueError, 'diff identity'):
            self.verify()

    def test_exact_graph(self):self.assertEqual(self.verify(),self.report['image'])
    def test_same_report_missing_or_changed_layer_refuses(self):
        original=dict(self.blobs)
        for mode in ['missing','changed']:
            self.blobs=dict(original)
            if mode=='missing':del self.blobs[self.layer['digest']]
            else:self.blobs[self.layer['digest']]=b'changed'
            with self.assertRaises((KeyError,ValueError)):self.verify()
    def test_changed_source_archive_and_preimage_refuse(self):
        original=copy.deepcopy(self.report)
        for key in ['source','archive_sha256','binary_sha256','previous_image']:
            self.report=dict(original);self.report[key]='changed'
            with self.assertRaises(ValueError):self.verify()

if __name__=='__main__':unittest.main()
