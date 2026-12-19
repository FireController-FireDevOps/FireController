import copy
import gzip
import hashlib
import io
import tarfile
import unittest

from image_layers import replacement_base, PREFIX, LEGACY_PREFIX, overlay_history


def layer(name='fcd', data=b'daemon', extra=False, *, blocks=None):
    out = io.BytesIO()
    with tarfile.open(fileobj=out, mode='w') as archive:
        entry = tarfile.TarInfo(name); entry.size = len(data); entry.mode = 0o555
        archive.addfile(entry, io.BytesIO(data))
        if extra:
            entry = tarfile.TarInfo('other'); entry.size = 1
            archive.addfile(entry, io.BytesIO(b'x'))
    plain = out.getvalue()
    if blocks is not None:
        plain = plain[:blocks * tarfile.BLOCKSIZE]
    packed = gzip.compress(plain, mtime=0)
    digest = 'sha256:' + hashlib.sha256(packed).hexdigest()
    return {'mediaType': 'application/vnd.oci.image.layer.v1.tar+gzip', 'digest': digest, 'size': len(packed)}, 'sha256:' + hashlib.sha256(plain).hexdigest(), packed


class ReplacementTests(unittest.TestCase):
    def fixture(self, count=3):
        base, diff, packed = layer('base', b'base')
        blobs = {base['digest']: packed}
        mf = {'layers': [base]}; cfg = {'rootfs': {'diff_ids': [diff]}, 'history': [{'created_by': 'base'}], 'config': {'Env': ['keep=1']}}
        for i in range(count):
            desc, diff, packed = layer(data=str(i).encode())
            mf['layers'].append(desc); cfg['rootfs']['diff_ids'].append(diff)
            cfg['history'].append({'created_by': PREFIX + format(i, '040x')})
            blobs[desc['digest']] = packed
        return mf, cfg, blobs

    def test_replace_chain_without_changing_input_or_runtime(self):
        mf, cfg, blobs = self.fixture(20)
        original = copy.deepcopy((mf, cfg, blobs))
        result, config, removed = replacement_base(mf, cfg, blobs.__getitem__)
        self.assertEqual(removed, 20)
        self.assertEqual(len(result['layers']), 1)
        self.assertEqual(config['config'], cfg['config'])
        self.assertEqual((mf, cfg, blobs), original)
        self.assertEqual(config['rootfs']['diff_ids'], cfg['rootfs']['diff_ids'][:1])

    def test_unknown_filesystem_history_never_removed(self):
        mf, cfg, _ = self.fixture()
        cfg['history'][-1] = {'created_by': 'other'}
        cfg['history'].append({'created_by': 'LABEL keep=1', 'empty_layer': True})
        self.assertEqual(replacement_base(mf, cfg, self.unexpected_blob)[2], 0)

    def unexpected_blob(self, _):
        self.fail('unexpected overlay content read')

    def test_terminal_filesystem_overlays_preserve_interleaved_and_trailing_metadata(self):
        mf, cfg, blobs = self.fixture()
        base, boundary, first, second = cfg['history']
        boundary['created_by'] = 'unknown filesystem producer'
        a = {'created_by': 'ENV keep=1', 'empty_layer': True}
        b = {'created_by': LEGACY_PREFIX + 'f' * 40, 'empty_layer': True}
        c = {'comment': 'metadata remains in order', 'empty_layer': True}
        cfg['history'] = [base, boundary, first, a, second, b, c]
        original = copy.deepcopy((mf, cfg))
        reads = []

        def blob(digest):
            reads.append(digest)
            return blobs[digest]

        result, config, removed = replacement_base(mf, cfg, blob)
        self.assertEqual(removed, 2)
        self.assertEqual(reads, [layer['digest'] for layer in reversed(mf['layers'][2:])])
        self.assertEqual(result['layers'], mf['layers'][:2])
        self.assertEqual(config['rootfs']['diff_ids'], cfg['rootfs']['diff_ids'][:2])
        self.assertEqual(config['history'], [base, boundary, a, b, c])
        self.assertEqual(config['config'], cfg['config'])
        self.assertEqual((mf, cfg), original)

    def test_nonstring_history_is_an_unknown_boundary(self):
        for value in (None, 1, ['unknown'], {'description': 'unknown'}):
            with self.subTest(value=value):
                mf, cfg, blobs = self.fixture()
                cfg['history'][-2]['created_by'] = value
                result, config, removed = replacement_base(mf, cfg, blobs.__getitem__)
                self.assertEqual(removed, 1)
                self.assertEqual(result['layers'], mf['layers'][:-1])
                self.assertEqual(config['history'], cfg['history'][:-1])

    def test_content_and_diff_corruption_refused(self):
        mf, cfg, blobs = self.fixture()
        cfg['history'].append({'created_by': 'LABEL keep=1', 'empty_layer': True})
        blobs[mf['layers'][-1]['digest']] += b'x'
        with self.assertRaises(ValueError): replacement_base(mf, cfg, blobs.__getitem__)
        mf, cfg, blobs = self.fixture(); cfg['rootfs']['diff_ids'][-1] = 'sha256:wrong'
        with self.assertRaises(ValueError): replacement_base(mf, cfg, blobs.__getitem__)

    def test_rejects_overlay_missing_second_end_block_before_replacement(self):
        mf, cfg, blobs = self.fixture(1)
        desc, diff, packed = layer(blocks=3)  # header, payload, one end block
        mf['layers'][-1] = desc
        cfg['rootfs']['diff_ids'][-1] = diff
        blobs[desc['digest']] = packed
        original = copy.deepcopy((mf, cfg))
        with self.assertRaisesRegex(ValueError, 'tar termination'):
            replacement_base(mf, cfg, blobs.__getitem__)
        self.assertEqual((mf, cfg), original)

    def test_mixed_content_must_not_be_lost(self):
        for name, extra in [('other', False), ('fcd', True)]:
            mf, cfg, blobs = self.fixture()
            desc, diff, packed = layer(name, extra=extra)
            mf['layers'][-1] = desc; cfg['rootfs']['diff_ids'][-1] = diff; blobs[desc['digest']] = packed
            with self.assertRaises(ValueError): replacement_base(mf, cfg, blobs.__getitem__)

    def test_producer_history_round_trip_and_legacy_terminal_chain(self):
        mf, cfg, blobs = self.fixture(3)
        cfg['history'][-1] = overlay_history('a' * 40)
        cfg['history'][-2] = {'created_by': LEGACY_PREFIX + 'a' * 40}
        original = copy.deepcopy((mf, cfg, blobs))
        result, config, removed = replacement_base(mf, cfg, blobs.__getitem__)
        self.assertEqual(removed, 3)
        self.assertEqual(len(result['layers']), 1)
        self.assertEqual(config['config'], cfg['config'])
        self.assertEqual((mf, cfg, blobs), original)
        for revision in ('', '7a788e57', 'A' * 40, 'a' * 39, 'a' * 40 + '\n', None):
            with self.assertRaises(ValueError): overlay_history(revision)

    def test_legacy_marker_never_replaces_unknown_boundary_or_mixed_layer(self):
        mf, cfg, blobs = self.fixture(3)
        cfg['history'][-1] = {'created_by': LEGACY_PREFIX + 'a' * 40}
        cfg['history'][-2] = {'created_by': 'unknown producer'}
        result, config, removed = replacement_base(mf, cfg, blobs.__getitem__)
        self.assertEqual(removed, 1)
        self.assertEqual(result['layers'], mf['layers'][:-1])
        self.assertEqual(config['history'][-1]['created_by'], 'unknown producer')
        desc, diff, packed = layer(extra=True)
        mf['layers'][-1] = desc; cfg['rootfs']['diff_ids'][-1] = diff
        blobs[desc['digest']] = packed
        with self.assertRaises(ValueError): replacement_base(mf, cfg, blobs.__getitem__)

    def test_repeated_producer_replacement_keeps_one_overlay_and_same_final_files(self):
        mf, cfg, blobs = self.fixture(0)
        def files(manifest):
            result = {}
            for desc in manifest['layers']:
                with tarfile.open(fileobj=io.BytesIO(gzip.decompress(blobs[desc['digest']]))) as archive:
                    for member in archive.getmembers():
                        result[member.name] = (member.mode, archive.extractfile(member).read())
            return result
        for i in range(10):
            uncompressed_base = copy.deepcopy(mf)
            mf, cfg, removed = replacement_base(mf, cfg, blobs.__getitem__)
            self.assertEqual(removed, 0 if i == 0 else 1)
            desc, diff, packed = layer(data=('binary-' + str(i)).encode())
            blobs[desc['digest']] = packed
            mf['layers'].append(desc); cfg['rootfs']['diff_ids'].append(diff)
            cfg['history'].append(overlay_history(format(i, '040x')))
            uncompressed_base['layers'].append(desc)
            self.assertEqual(files(mf), files(uncompressed_base))
            self.assertEqual(len(mf['layers']), 2)

    def test_historyless_initial_layers_keep_their_positions(self):
        for present in (False, True):
            with self.subTest(present=present):
                mf, cfg, blobs = self.fixture(0)
                original_layers = mf['layers'].copy()
                if present:
                    cfg['history'] = []
                else:
                    del cfg['history']
                for i in range(2):
                    mf, cfg, removed = replacement_base(mf, cfg, blobs.__getitem__)
                    self.assertEqual(removed, i)
                    self.assertEqual(mf['layers'], original_layers)
                    self.assertEqual(cfg['history'], [{}])
                    desc, diff, packed = layer(data=f'binary-{i}'.encode())
                    blobs[desc['digest']] = packed
                    mf['layers'].append(desc)
                    cfg['rootfs']['diff_ids'].append(diff)
                    cfg['history'].append(overlay_history(format(i, '040x')))


    def test_initial_base_with_no_overlays_is_preserved(self):
        mf, cfg, blobs = self.fixture(0)
        result, config, removed = replacement_base(mf, cfg, blobs.__getitem__)
        self.assertEqual((result, config, removed), (mf, cfg, 0))

    def test_unqualified_marker_and_misaligned_history_do_not_read_overlay(self):
        mf, cfg, _ = self.fixture(1)
        def unexpected(_):
            self.fail('unqualified overlay content read')

        cfg['history'][-1]['created_by'] = PREFIX + 'invalid'
        self.assertEqual(replacement_base(mf, cfg, unexpected)[2], 0)
        cfg['history'] = [overlay_history('a' * 40), {'empty_layer': True}]
        with self.assertRaisesRegex(ValueError, 'history/layer'):
            replacement_base(mf, cfg, unexpected)
