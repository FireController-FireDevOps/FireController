from contextlib import contextmanager
import hashlib
import fcntl
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch
import coordinator_split_adapter as adapter
from prepared_image_content import MAX_METADATA
from test_image_layers import layer as build_layer

class AdapterTest(unittest.TestCase):
    def test_existing_call_contract_prepare_defer_admit_and_content_loss(self):
        with tempfile.TemporaryDirectory() as tmp:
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
            change_at_final_window = [False]
            close_at_final_window = [False]
            mutate_at_third_window = [False]
            mutate_at_fourth_window = [False]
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
                # The final window guards the rollout after a new OCI read.
                if change_at_final_window[0] and 'window' in attempt:
                    if 'content' in attempt[attempt.index('window') + 1:]:
                        generation[0] += 1
                        change_at_final_window[0] = False
                attempt.append('window')
                if mutate_at_third_window[0] and attempt.count('window') == 3:
                    generation[0] += 1
                if mutate_at_fourth_window[0] and attempt.count('window') == 4:
                    generation[0] += 1
                if close_at_final_window[0] and attempt.count('window') == 3:
                    raise ValueError('last window closed')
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
                # Change the deployment at the final window after OCI re-verification.
                change_at_final_window[0] = True
                with self.assertRaisesRegex(ValueError, 'admission observation changed'):
                    start_attempt()
                assert_order('content', 'preimage', 'window', 'content', 'preimage', 'window', 'preimage')
                self.assertFalse((root/'admission-started.json').exists())
                self.assertNotIn('rollout', attempt)
                generation[0] = 1
                close_at_final_window[0] = True
                with self.assertRaisesRegex(ValueError, 'last window closed'):
                    start_attempt()
                self.assertFalse((root/'admission-started.json').exists())
                self.assertNotIn('rollout', attempt)
                close_at_final_window[0] = False
                mutate_at_third_window[0] = True
                with self.assertRaisesRegex(ValueError, 'admission observation changed'):
                    start_attempt()
                self.assertFalse((root/'admission-started.json').exists())
                self.assertNotIn('rollout', attempt)
                mutate_at_third_window[0] = False
                generation[0] = 1
                mutate_at_fourth_window[0] = True
                with self.assertRaisesRegex(ValueError, 'admission observation changed'):
                    start_attempt()
                self.assertEqual(attempt.count('window'), 4)
                self.assertEqual(attempt[-2:], ['window', 'preimage'])
                self.assertFalse((root/'admission-started.json').exists())
                self.assertNotIn('rollout', attempt)
                mutate_at_fourth_window[0] = False
                generation[0] = 1
                start_attempt()
                assert_order('content', 'preimage', 'window', 'content', 'preimage',
                             'window', 'preimage', 'window', 'preimage', 'window', 'preimage', 'rollout')
                with self.assertRaises(FileExistsError):
                    start_attempt()
                self.assertEqual(events.count('image'),1);self.assertEqual(events.count('rollout'),1)

if __name__=='__main__':unittest.main()
