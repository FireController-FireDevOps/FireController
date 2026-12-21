import copy
import gzip
import hashlib
import io
import json
import tarfile
import unittest
from prepared_image_content import GZIP_LAYER, validate_tar_end, verify_binary_layer, verify_content

class ContentTest(unittest.TestCase):
    def test_unqualified_archive_metadata_refused(self):
        output = io.BytesIO()
        with tarfile.open(fileobj=output, mode='w') as archive:
            member = tarfile.TarInfo('fcd')
            member.size, member.mode = 1, 0o555
            member.pax_headers = {'comment': 'benign extra metadata'}
            archive.addfile(member, io.BytesIO(b'x'))
        plain = output.getvalue()
        with self.assertRaisesRegex(ValueError, 'only the qualified fcd'):
            verify_binary_layer({'mediaType': GZIP_LAYER}, gzip.compress(plain),
                                'sha256:' + hashlib.sha256(plain).hexdigest(), None)

    def setUp(self):
        self.binary = b'qualified build fixture'
        self.binary_hash = hashlib.sha256(self.binary).hexdigest()
        self.prepare(self.binary)

    def prepare(self, binary, *, diff_id=None, prior_diff=None, command=None, replace=False, qualified=True, terminal_blocks=None):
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
        if terminal_blocks is not None:
            plain = plain[:terminal_blocks * tarfile.BLOCKSIZE]
        self.layer = {'mediaType': GZIP_LAYER, **add(gzip.compress(plain, mtime=0))}
        base = {'mediaType': 'application/vnd.oci.image.layer.v1.tar', **add(b'trusted prior base bytes')}
        base_diff = base['digest']
        base_layers, base_diffs = [base], [base_diff]
        history = [{'created_by': 'base'}]
        if replace:
            old = io.BytesIO()
            with tarfile.open(fileobj=old, mode='w') as archive:
                member = tarfile.TarInfo('fcd')
                prior_binary = b'distinct prior overlay executable'
                member.size, member.mode = len(prior_binary), 0o555
                archive.addfile(member, io.BytesIO(prior_binary))
            old_plain = old.getvalue()
            self.removed_layer = {'mediaType': GZIP_LAYER, **add(gzip.compress(old_plain, mtime=0))}
            base_layers.append(self.removed_layer)
            base_diffs.append('sha256:' + hashlib.sha256(old_plain).hexdigest())
            history.append({'created_by': ('Install qualified FireController ' + 'a' * 40) if qualified else 'unknown'})
        prior_cfg = add(json.dumps({
            'config': {'Entrypoint': ['/fcd'], 'Labels': {'org.opencontainers.image.revision': 'old'}},
            'rootfs': {'type': 'layers', 'diff_ids': base_diffs}, 'history': history,
        }).encode())
        prior_mf = add(json.dumps({'schemaVersion': 2, 'config':dict(prior_cfg, mediaType='application/vnd.oci.image.config.v1+json'), 'layers': base_layers}).encode())
        self.prior = 'localhost/firecontroller@' + prior_mf['digest']
        cfg = add(json.dumps({
            'config': {'Entrypoint': command or ['/fcd'], 'Labels': {'org.opencontainers.image.revision': 'source'}},
            'rootfs': {'type': 'layers', 'diff_ids': [prior_diff or base_diff, diff_id or 'sha256:' + hashlib.sha256(plain).hexdigest()]},
        }).encode())
        mf = add(json.dumps({'schemaVersion': 2, 'config':dict(cfg, mediaType='application/vnd.oci.image.config.v1+json'), 'layers': [base, self.layer]}).encode())
        self.report = {'source': 'source', 'binary_sha256': self.binary_hash, 'previous_image': self.prior,
                       'archive_sha256': 'archive', 'unchanged_runtime_config': True,
                       'source_revision_label_only': True, 'added_layer_files': ['fcd'],
                       'image': 'localhost/firecontroller@' + mf['digest']}

    def verify(self):
        return verify_content(self.report, 'source', self.binary_hash, self.prior, 'archive',
                              self.blobs.__getitem__)

    def test_qualified_tar_requires_two_blocks_and_zero_record_padding(self):
        self.assertEqual(self.verify(), self.report['image'])
        # Test the pure structural validator without building a malformed archive.
        block = tarfile.BLOCKSIZE
        data = b'header' + bytes(block - 6) + b'payload'
        end = len(data)
        aligned = data + bytes(2 * block - end)
        validate_tar_end(aligned + bytes(3 * block), end)
        for label, tail in (
            ('single end block', bytes(block)),
            ('partial record padding', bytes(2 * block + 1)),
            ('nonzero record padding', bytes(2 * block) + b'x' * block),
        ):
            with self.subTest(label=label), self.assertRaisesRegex(ValueError, 'tar termination'):
                validate_tar_end(aligned + tail, end)
        with self.assertRaisesRegex(ValueError, 'tar termination'):
            validate_tar_end(data + bytes(block - 8) + b'x' + bytes(2 * block), end)

    def test_public_verifier_rejects_overlay_with_one_tar_end_block(self):
        self.assertEqual(self.verify(), self.report['image'])
        self.prepare(self.binary, terminal_blocks=3)
        with self.assertRaisesRegex(ValueError, 'tar termination'):
            self.verify()

    def test_expected_build_does_not_match_a_different_build_fixture(self):
        self.prepare(b'different ordinary build fixture')
        with self.assertRaisesRegex(ValueError, 'qualified fcd'):
            self.verify()

    def test_terminal_build_is_verified_before_retained_blobs(self):
        retained = []

        def verify_retained(digest, size):
            retained.append((digest, size))
            self.assertEqual(len(self.blobs[digest]), size)

        def verify():
            return verify_content(self.report, 'source', self.binary_hash, self.prior, 'archive',
                                  self.blobs.__getitem__, verify_retained=verify_retained)

        self.assertEqual(verify(), self.report['image'])
        self.assertEqual(len(retained), 1)
        retained.clear()
        self.prepare(b'different ordinary build fixture')
        with self.assertRaisesRegex(ValueError, 'qualified fcd'):
            verify()
        self.assertEqual(retained, [])

    def test_image_config_diff_must_match_uncompressed_layer(self):
        self.prepare(self.binary, diff_id='sha256:' + '0' * 64)
        with self.assertRaisesRegex(ValueError, 'diff identity'):
            self.verify()

    def test_runtime_config_cannot_change_with_the_same_producer_flags(self):
        self.prepare(self.binary, command=['/different'])
        with self.assertRaisesRegex(ValueError, 'runtime configuration changed'):
            self.verify()

    def test_earlier_diffid_must_match_the_pinned_prior_graph(self):
        self.prepare(self.binary, prior_diff='sha256:' + '1' * 64)
        with self.assertRaisesRegex(ValueError, 'inherited layer/diff'):
            self.verify()

    def test_only_verified_binary_overlays_can_be_replaced(self):
        self.prepare(self.binary, replace=True)
        self.assertEqual(self.verify(), self.report['image'])
        self.assertNotEqual(self.removed_layer['digest'], self.layer['digest'])
        del self.blobs[self.removed_layer['digest']]
        with self.assertRaises(KeyError):
            self.verify()
        self.prepare(self.binary, replace=True, qualified=False)
        with self.assertRaisesRegex(ValueError, 'removed unqualified layers'):
            self.verify()

    def test_metadata_only_history_after_verified_overlay_does_not_hide_it(self):
        self.prepare(self.binary, replace=True)
        def append_metadata(manifest, config, store):
            config['history'].append({'created_by': 'image metadata', 'empty_layer': True})
            manifest['config'].update(store(config))
        self.replace_graph_metadata(True, append_metadata)
        self.assertEqual(self.verify(), self.report['image'])

    def replace_graph_metadata(self, prior, edit):
        def store(doc):
            raw = json.dumps(doc).encode()
            digest = 'sha256:' + hashlib.sha256(raw).hexdigest()
            self.blobs[digest] = raw
            return {'digest': digest, 'size': len(raw)}
        key = 'previous_image' if prior else 'image'
        manifest = json.loads(self.blobs[self.report[key].split('@')[1]])
        config = json.loads(self.blobs[manifest['config']['digest']])
        edit(manifest, config, store)
        self.report[key] = 'localhost/firecontroller@' + store(manifest)['digest']
        self.prior = self.report['previous_image']

    def test_both_configs_require_layers_rootfs(self):
        for prior in (False, True):
            for kind in (None, 'unsupported'):
                with self.subTest(prior=prior, kind=kind):
                    self.prepare(self.binary)
                    def edit(manifest, config, store):
                        if kind is None:
                            config['rootfs'].pop('type')
                        else:
                            config['rootfs']['type'] = kind
                        manifest['config'] = dict(manifest['config'], **store(config))
                    self.replace_graph_metadata(prior, edit)
                    with self.assertRaisesRegex(ValueError, 'rootfs type'):
                        self.verify()

    def test_both_graphs_require_integer_descriptor_sizes(self):
        for prior in (False, True):
            for role in ('config', 'layer'):
                for size in (None, True, 1.0, '1024', 'missing'):
                    with self.subTest(prior=prior, role=role, size=size):
                        self.prepare(self.binary)
                        def edit(manifest, config, store):
                            desc = manifest['config'] if role == 'config' else manifest['layers'][-1]
                            if size == 'missing':
                                desc.pop('size')
                            else:
                                desc['size'] = size
                        self.replace_graph_metadata(prior, edit)
                        with self.assertRaisesRegex(ValueError, 'invalid content size'):
                            self.verify()

    def test_config_media_type_is_checked_in_both_graphs(self):
        for prior in (False, True):
            for media_type in (None, 'application/octet-stream',
                               'application/vnd.docker.container.image.v1+json'):
                with self.subTest(prior=prior, media_type=media_type):
                    self.prepare(self.binary)
                    def edit(manifest, config, store):
                        manifest['config']['mediaType'] = media_type
                    self.replace_graph_metadata(prior, edit)
                    if media_type is None or media_type == 'application/octet-stream':
                        with self.assertRaisesRegex(ValueError, 'config media type'):
                            self.verify()
                    else:
                        self.assertEqual(self.verify(), self.report['image'])

    def test_both_images_require_provable_runtime_configuration(self):
        self.assertEqual(self.verify(), self.report['image'])
        for prior in (False, True):
            for runtime in ('missing', None, [], False):
                with self.subTest(prior=prior, runtime=runtime):
                    self.prepare(self.binary)

                    def edit(manifest, config, store):
                        if runtime == 'missing':
                            del config['config']
                        else:
                            config['config'] = runtime
                        manifest['config'].update(store(config))

                    self.replace_graph_metadata(prior, edit)
                    role = 'prior' if prior else 'prepared'
                    with self.assertRaisesRegex(ValueError, f'{role} image requires a runtime configuration object'):
                        self.verify()

    def test_null_prior_labels_are_an_absent_optional_map(self):
        def edit(manifest, config, store):
            config['config']['Labels'] = None
            manifest['config'].update(store(config))
        self.replace_graph_metadata(True, edit)
        self.assertEqual(self.verify(), self.report['image'])

    def test_exact_graph(self):self.assertEqual(self.verify(),self.report['image'])
    def test_same_report_missing_or_changed_layer_refuses(self):
        original=dict(self.blobs)
        for mode in ['missing','changed']:
            self.blobs=dict(original)
            if mode=='missing':del self.blobs[self.layer['digest']]
            else:self.blobs[self.layer['digest']]=b'changed'
            with self.assertRaises((KeyError,ValueError)):self.verify()
    def test_same_size_corruption_of_retained_base_refuses(self):
        self.assertEqual(self.verify(), self.report['image'])
        manifest = json.loads(self.blobs[self.report['image'].split('@')[1]])
        digest = manifest['layers'][0]['digest']
        original = self.blobs[digest]
        self.blobs[digest] = bytes([original[0] ^ 1]) + original[1:]
        self.assertEqual(len(self.blobs[digest]), len(original))
        with self.assertRaises(ValueError):
            self.verify()

    def test_changed_source_archive_and_preimage_refuse(self):
        original=copy.deepcopy(self.report)
        for key in ['source','archive_sha256','binary_sha256','previous_image']:
            self.report=dict(original);self.report[key]='changed'
            with self.assertRaises(ValueError):self.verify()

if __name__=='__main__':unittest.main()
