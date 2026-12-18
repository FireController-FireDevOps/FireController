from contextlib import contextmanager, nullcontext
import ast
import inspect
import hashlib
import fcntl
import json
from pathlib import Path
import shutil
import subprocess
import unittest
from unittest.mock import patch
import coordinator_split_adapter as adapter
from prepared_image_content import MAX_METADATA
from test_image_layers import layer as build_layer
from artifact_test_fixtures import temporary_directory

class AdapterTest(unittest.TestCase):
    def test_existing_call_contract_prepare_defer_admit_and_content_loss(self):
        with temporary_directory() as tmp:
            root=Path(tmp);lease=root/'release.lock';lease.touch(mode=0o600)
            (root/'image-artifact.lock').touch(mode=0o600)
            helpers=root/'release/tools/deploy';helpers.mkdir(parents=True)
            original=Path(__file__).parent
            for name in ['artifact_retention.py']:
                shutil.copyfile(original/name,helpers/name)
            (root/'release/bin').mkdir();(root/'release/bin/fcd').write_bytes(b'synthetic binary')
            (root/'canonical-proof.json').write_text(json.dumps({'state':'passed','source':'source'}))
            names=['release/bin/fcd','release/tools/deploy/artifact_retention.py','canonical-proof.json']
            for name in ['coordinator_split_adapter.py','prepared_release.py','prepared_image_content.py','image.py','rollout.py']:
                (root/name).write_text('# synthetic independently reviewed fixture\n')
                names.append(name)
            hashes={n:hashlib.sha256((root/n).read_bytes()).hexdigest() for n in names}
            (root/'execution-hashes.json').write_text(json.dumps(hashes))
            (root/'execution-review.json').write_text(json.dumps({'state':'independently_reviewed','source':'source','hashes':hashes}))
            blobs={};events=[];ready=[False]
            attempt = []
            generation=[1]; touch_next_window=[False]; advance_on_final_read=[False]
            def blob(raw):
                digest='sha256:'+hashlib.sha256(raw).hexdigest();blobs[digest]=raw
                return {'digest':digest,'size':len(raw)}
            layer,diff,packed=build_layer(data=(root/'release/bin/fcd').read_bytes())
            blobs[layer['digest']]=packed
            base_layer={'mediaType':'application/vnd.oci.image.layer.v1.tar',**blob(b'prior fixture')}
            prior_cfg=blob(json.dumps({'config':{'Labels':{'org.opencontainers.image.revision':'prior'}},
                                      'rootfs':{'type':'layers','diff_ids':[base_layer['digest']]}}).encode())
            prior_mf=blob(json.dumps({'schemaVersion':2,'config':dict(prior_cfg, mediaType='application/vnd.oci.image.config.v1+json'),'layers':[base_layer]}).encode())
            prior='localhost/firecontroller@'+prior_mf['digest']
            cfg=blob(json.dumps({'config':{'Labels':{'org.opencontainers.image.revision':'source'}},
                                 'rootfs':{'type':'layers','diff_ids':[base_layer['digest'],diff]}}).encode())
            manifest=blob(json.dumps({'schemaVersion':2,'config':dict(cfg, mediaType='application/vnd.oci.image.config.v1+json'),'layers':[base_layer,layer]}).encode())
            def call(args,**kw):
                if args[0]=='python3':
                    self.assertEqual(kw['timeout'],180);self.assertEqual(len(kw['fds']),2)
                    events.append('image')
                    (root/'image.tar').write_bytes(b'prepared archive')
                    report=dict(source='source',binary_sha256=hashes['release/bin/fcd'],previous_image=prior,archive_sha256=hashlib.sha256(b'prepared archive').hexdigest(),unchanged_runtime_config=True,source_revision_label_only=True,added_layer_files=['fcd'],image='localhost/firecontroller@'+manifest['digest'])
                    (root/'image-manifest.json').write_text(json.dumps(report))
                    return subprocess.CompletedProcess(args,0,'ok','')
                self.assertEqual(args,['systemctl','is-active','firecontroller-offsite-batch.timer'])
                return subprocess.CompletedProcess(args,0,'active\n','')
            def window():
                attempt.append('window')
                if touch_next_window[0]:
                    advance_on_final_read[0] = True
                    touch_next_window[0] = False
                if not ready[0]:raise ValueError('original20m window closed')
            def rollout(path,**kw):
                assert_artifact_held()
                self.assertEqual(Path(path),root/'rollout.py');events.append('rollout')
                attempt.append('rollout')
                (root/'live-proof.json').write_text(json.dumps({'source':'source','state':'verified_deployed'}))
            def preimage():
                attempt.append('preimage')
                return {'metadata':{'uid':'same','generation':generation[0],
                                    'annotations':{'deployment.kubernetes.io/revision':'334'}},
                        'spec':{'exact':'original'}}
            ns=dict(R=root,RELEASE_LEASE=lease,SOURCE='source',IMAGE=prior,call=call,
                    window=window,preimage=preimage)
            def content(args,fds,timeout=30,*,max_bytes,expected_digest):
                assert_artifact_held()
                attempt.append('content')
                self.assertEqual(args[:6],['k3s','ctr','-n','k8s.io','content','get'])
                self.assertEqual(timeout,30);self.assertEqual(len(fds),2)
                if advance_on_final_read[0]:
                    generation[0] += 1
                    advance_on_final_read[0] = False
                raw = blobs[args[-1]]
                if args[-1] == base_layer['digest']:
                    self.assertEqual(max_bytes, len(raw))
                    self.assertEqual(expected_digest, base_layer['digest'])
                    return None
                self.assertIsNone(expected_digest)
                expected_limits = {
                    layer['digest']: layer['size'],
                    manifest['digest']: MAX_METADATA,
                    prior_mf['digest']: MAX_METADATA,
                    cfg['digest']: cfg['size'],
                    prior_cfg['digest']: prior_cfg['size'],
                }
                self.assertEqual(max_bytes, expected_limits[args[-1]])
                return raw
            def assert_artifact_held():
                with (root/'image-artifact.lock').open('r+') as competing:
                    with self.assertRaises(BlockingIOError):
                        fcntl.flock(competing,fcntl.LOCK_EX|fcntl.LOCK_NB)
            def start_attempt():
                attempt.clear()
                return adapter.run(ns,'--admit-reviewed-operation',(root/'execution-hashes.json').read_bytes())
            def assert_order(*checks):
                remaining = iter(attempt)
                for check in checks:
                    self.assertIn(check, remaining, attempt)

            with patch.object(adapter,'read_blob',content),patch.object(adapter.runpy,'run_path',rollout):
                read_bytes = Path.read_bytes
                manifest_reads = []
                def changing_manifest(path):
                    body = read_bytes(path)
                    if path.name == 'execution-hashes.json':
                        manifest_reads.append(path)
                        if len(manifest_reads) == 2:
                            return body + b' '
                    return body
                with patch.object(Path, 'read_bytes', changing_manifest):
                    with self.assertRaisesRegex(ValueError, 'manifest changed under custody'):
                        adapter.run(ns,'--prepare-reviewed-image',(root/'execution-hashes.json').read_bytes())
                self.assertEqual(len(manifest_reads), 2)
                self.assertEqual(events, [])
                custody = adapter.prepared_release.custody
                marker = root/'coordinator-started.json'

                @contextmanager
                def historical_marker_during_acquisition(path):
                    marker.touch()
                    with custody(path) as fd:
                        yield fd

                with patch.object(adapter.prepared_release, 'custody', historical_marker_during_acquisition):
                    with self.assertRaisesRegex(ValueError, 'historical operation'):
                        adapter.run(ns,'--prepare-reviewed-image',(root/'execution-hashes.json').read_bytes())
                self.assertEqual(events, [])
                marker.unlink()
                with (root/'image-artifact.lock').open('rb') as reader:
                    fcntl.flock(reader, fcntl.LOCK_SH | fcntl.LOCK_NB)
                    with self.assertRaises(BlockingIOError):
                        adapter.run(ns,'--prepare-reviewed-image',(root/'execution-hashes.json').read_bytes())
                    self.assertFalse((root/'preparation-started.json').exists())
                    self.assertEqual(events, [])
                adapter.run(ns,'--prepare-reviewed-image',(root/'execution-hashes.json').read_bytes())
                self.assertEqual(events,['image'])
                with patch.object(adapter.prepared_release, 'custody', historical_marker_during_acquisition):
                    with self.assertRaisesRegex(ValueError, 'historical operation'):
                        start_attempt()
                self.assertFalse((root/'admission-started.json').exists())
                self.assertNotIn('rollout', attempt)
                marker.unlink()
                with (root/'image-artifact.lock').open('r+') as competing:
                    fcntl.flock(competing,fcntl.LOCK_EX|fcntl.LOCK_NB)
                    with self.assertRaises(BlockingIOError):
                        start_attempt()
                self.assertFalse((root/'admission-started.json').exists())
                self.assertNotIn('rollout', attempt)
                with self.assertRaisesRegex(ValueError, 'original20m window closed'):
                    start_attempt()
                assert_order('content', 'preimage', 'window')
                self.assertFalse((root/'admission-started.json').exists())
                self.assertNotIn('rollout', attempt)
                saved=blobs.pop(layer['digest']);ready[0]=True
                with self.assertRaises(KeyError):
                    start_attempt()
                self.assertFalse((root/'admission-started.json').exists())
                self.assertNotIn('rollout', attempt)
                blobs[layer['digest']]=saved
                # Model a deployment update while the post-window OCI read is in progress.
                touch_next_window[0] = True
                with self.assertRaisesRegex(ValueError, 'admission observation changed'):
                    start_attempt()
                assert_order('content', 'preimage', 'window', 'content', 'preimage')
                self.assertFalse((root/'admission-started.json').exists())
                self.assertNotIn('rollout', attempt)
                generation[0] = 1
                start_attempt()
                assert_order('content', 'preimage', 'window', 'content', 'preimage', 'rollout')
                with self.assertRaises(FileExistsError):
                    start_attempt()
                self.assertEqual(events.count('image'),1);self.assertEqual(events.count('rollout'),1)

class AdapterBoundaryContractTest(unittest.TestCase):
    def test_artifact_env_update_is_inside_cleanup_scope(self):
        tree = ast.parse(inspect.getsource(adapter.run))
        build = next(node for node in ast.walk(tree)
                     if isinstance(node, ast.FunctionDef) and node.name == 'build')
        update = ast.parse('os.environ.update(inherited)').body[0]
        guarded = [stmt for stmt in build.body if isinstance(stmt, ast.Try)
                   and any(ast.dump(node) == ast.dump(update) for node in stmt.body)]
        self.assertEqual(len(guarded), 1)
        self.assertTrue(guarded[0].finalbody)

    def test_final_boundary_refusals_leave_preparation_reusable(self):
        p = adapter.prepared_release
        identity = {'source': 'inert'}
        receipt = {'identity': identity, 'preimage': {'generation': 1}, 'manifest_sha256': '0' * 64}
        completed = {'receipt_sha256': hashlib.sha256(p.encode_receipt(receipt)).hexdigest()}

        def exercise(mode, final_window=None):
            trace = []
            generation = 1

            def read_receipt(path):
                return completed if path.name == 'preparation-complete.json' else receipt

            def observe(_fd):
                trace.append('preimage')
                return {'generation': generation}

            def window():
                nonlocal generation
                # Discover the final window from the good callback trace, not
                # from a pinned observation count in the production helper.
                is_final = len(trace) == final_window
                trace.append('window')
                if is_final and mode == 'closed':
                    raise ValueError('inert window closed')
                if is_final and mode == 'changed':
                    generation += 1

            def fence(path, _value):
                self.assertEqual(path.name, 'admission-started.json')
                trace.append('fence')

            with (
                patch.object(p, 'custody', return_value=nullcontext(7)),
                patch.object(p, 'validate_custody'),
                patch.object(p, 'refuse_existing_start'),
                patch.object(p, 'read_receipt', side_effect=read_receipt),
                patch.object(p, 'manifest_hash', return_value=receipt['manifest_sha256']),
                patch.object(p, 'durable_new', side_effect=fence),
            ):
                def invoke():
                    return p.admit(Path('inert'), 'inert-lock', identity, observe, window,
                                   lambda fd: trace.append('rollout'), observe_preimage=observe)

                if mode in {'closed', 'changed'}:
                    reason = 'inert window closed' if mode == 'closed' else 'admission observation changed'
                    with self.assertRaisesRegex(ValueError, reason):
                        invoke()
                else:
                    invoke()
            return trace

        reference = exercise('open')
        final_window = max(index for index, event in enumerate(reference) if event == 'window')
        self.assertIn('preimage', reference[final_window + 1:reference.index('fence')])
        for mode in ('closed', 'changed'):
            with self.subTest(mode=mode):
                refused = exercise(mode, final_window)
                self.assertIn('window', refused)
                self.assertNotIn('fence', refused)
                self.assertNotIn('rollout', refused)
        self.assertEqual(receipt['preimage'], {'generation': 1})
        self.assertEqual(exercise('open')[-2:], ['fence', 'rollout'])


if __name__=='__main__':unittest.main()
