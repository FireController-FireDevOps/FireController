"""Opt-in adapter for a newly rendered, independently reviewed coordinator.

Not installed. The renderer retains original call/preimage/window functions.
Existing operation directories must never be converted/adopted with this code.
"""
from collections.abc import Callable
from dataclasses import dataclass
import hashlib
import json
import os
import runpy
import selectors
import stat
import subprocess
import sys
import time
from pathlib import Path
import fcntl

import owned_group
import prepared_release
from prepared_image_content import DIGEST, MAX_CONTENT, verify_content



MAX_CONTENT_STDERR = 64 * 1024
CONTENT_CHUNK = 64 * 1024


def read_blob(args, fds, timeout=30, *, max_bytes=MAX_CONTENT, expected_digest=None):
    """Read content under one deadline; stream descriptor checks without retaining bytes."""
    with owned_group.deferred_interrupt() as interrupt:
        child = subprocess.Popen(args, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                 start_new_session=True, pass_fds=tuple(fds))
        try:
            deadline = time.monotonic() + timeout
            size = 0
            out = bytearray()
            err = bytearray()
            digest = hashlib.sha256() if expected_digest is not None else None

            def remaining():
                left = deadline - time.monotonic()
                if left <= 0:
                    raise subprocess.TimeoutExpired(args, timeout)
                return left

            with selectors.DefaultSelector() as streams:
                streams.register(child.stdout, selectors.EVENT_READ, True)
                streams.register(child.stderr, selectors.EVENT_READ, False)
                while streams.get_map():
                    if interrupt.pending():
                        raise owned_group.Cancelled()
                    for key, _ in streams.select(min(remaining(), 0.1)):
                        allowance = max_bytes - size if key.data else MAX_CONTENT_STDERR - len(err)
                        block = os.read(key.fd, min(CONTENT_CHUNK, allowance + 1))
                        if not block:
                            streams.unregister(key.fileobj)
                        elif len(block) > allowance:
                            raise ValueError('content reader stdout exceeds its byte limit' if key.data
                                             else 'content reader stderr exceeds its byte limit')
                        elif key.data:
                            size += len(block)
                            if digest is None:
                                out.extend(block)
                            else:
                                digest.update(block)
                        else:
                            err.extend(block)
            _, left = owned_group.wait(child, timeout=remaining(), cancelled=interrupt.pending)
        except BaseException:
            # Stop the group without waiting for EOF on pipes descendants may hold.
            owned_group.settle(child, grace=5)
            raise
        finally:
            child.stdout.close()
            child.stderr.close()
    if left:
        raise RuntimeError('content reader left descendants; they were stopped')
    if child.returncode:
        raise subprocess.CalledProcessError(child.returncode, args, stderr=bytes(err))
    if digest is not None:
        if size != max_bytes:
            raise ValueError('content size changed')
        if 'sha256:' + digest.hexdigest() != expected_digest:
            raise ValueError('content digest changed')
        return None
    return bytes(out)


def _manifest_member_digest(target):
    """Hash ordinary package input from one verified read-only descriptor."""
    def identity(info):
        return (info.st_dev, info.st_ino, info.st_mode, info.st_size, info.st_mtime_ns, info.st_ctime_ns)

    changed = 'operation input changed: ' + str(target)
    before = target.lstat()
    if not stat.S_ISREG(before.st_mode):
        raise ValueError(changed)
    fd = os.open(target, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    try:
        if identity(os.fstat(fd)) != identity(before):
            raise ValueError(changed)
        digest = hashlib.sha256()
        remaining = before.st_size
        while block := os.read(fd, min(CONTENT_CHUNK, remaining + 1)):
            remaining -= len(block)
            if remaining < 0:
                raise ValueError(changed)
            digest.update(block)
        if remaining or identity(os.fstat(fd)) != identity(before) or identity(target.lstat()) != identity(before):
            raise ValueError(changed)
        return digest.hexdigest()
    finally:
        os.close(fd)


@dataclass(frozen=True, kw_only=True)
class OperationalContext:
    """Explicit bindings from the independently reviewed coordinator template."""

    root: Path
    source: str
    release_lease: str | Path
    call: Callable[..., subprocess.CompletedProcess[str]]
    preimage: Callable[[], dict[str, object]]
    window: Callable[[], None]
    prior_image: str | None = None


def run(operational: OperationalContext, mode, manifest_bytes):
    if mode not in ('--prepare-reviewed-image', '--admit-reviewed-operation'):
        raise ValueError('explicit split operation mode required')
    if type(operational) is not OperationalContext:
        raise ValueError('explicit coordinator operational context required')
    root, source = operational.root, operational.source
    call, preimage, window = operational.call, operational.preimage, operational.window
    release_lease = Path(operational.release_lease)
    def reject_original_coordinator():
        if os.path.lexists(root/'coordinator-started.json'):
            raise ValueError('historical operation cannot be adopted')

    reject_original_coordinator()
    manifest_path = root/'execution-hashes.json'
    hashes=json.loads(manifest_bytes)
    if not {'coordinator_split_adapter.py','prepared_release.py','prepared_image_content.py','owned_group.py',
         'release/tools/deploy/artifact_retention.py','image.py','rollout.py',
         'canonical-proof.json','release/bin/fcd'} <= set(hashes):
        raise ValueError('execution manifest is incomplete')
    prior_image = operational.prior_image
    if not isinstance(prior_image, str):
        raise ValueError('coordinator requires a digest-pinned prior IMAGE binding')
    reference, separator, digest = prior_image.rpartition('@')
    if not reference or not separator or not DIGEST.fullmatch(digest):
        raise ValueError('coordinator requires a digest-pinned prior IMAGE binding')
    identity={'source':source,'inputs_sha256':hashlib.sha256(manifest_bytes).hexdigest()}
    artifact_held=[None]

    def reviewed_inputs(fd):
        prepared_release.validate_custody(fd,release_lease)
        reject_original_coordinator()
        if manifest_path.read_bytes() != manifest_bytes:
            raise ValueError('execution manifest changed under custody')
        review=json.loads((root/'execution-review.json').read_text())
        if review['state']!='independently_reviewed' or review['source']!=source or review['hashes']!=hashes:
            raise ValueError('unreviewed operation')
        for name,digest in hashes.items():
            target=root/name
            if target.is_symlink() or not target.is_file() or _manifest_member_digest(target)!=digest:
                raise ValueError('operation input changed: '+name)
        proof=json.loads((root/'canonical-proof.json').read_text())
        if proof['state']!='passed' or proof['source']!=source or proof['binary_sha256']!=hashes['release/bin/fcd']:
            raise ValueError('canonical proof mismatch')
        prepared_release.validate_custody(fd,release_lease)
        os.environ['FC_PREP_ROLLOUT_FD']=str(fd)
        os.environ['FC_ROLLOUT_FD']=str(fd)
    def current_preimage():
        current=preimage() # Original exact source/image/readiness validation.
        return {'uid':current['metadata']['uid'],'generation':current['metadata']['generation'],
                'revision':current['metadata']['annotations']['deployment.kubernetes.io/revision'],
                'spec':current['spec']}

    def inputs(fd):
        reviewed_inputs(fd)
        return current_preimage()

    def image_content(fd):
        if artifact_held[0] is None:raise ValueError('artifact custody missing')
        validate_lease(artifact_held[0])
        report=prepared_release.read_receipt(root/'image-manifest.json')
        archive=root/'image.tar'
        if archive.is_symlink() or not archive.is_file() or archive.stat().st_size>512*1024*1024:
            raise ValueError('invalid prepared archive')
        digest=hashlib.sha256()
        with archive.open('rb') as src:
            while block:=src.read(1024*1024):digest.update(block)
        def get_blob(value, max_bytes=MAX_CONTENT, expected_digest=None):
            # The existing trusted content-store reader keeps both leases during
            # bounded reads and during streaming verification of retained layers.
            return read_blob(['k3s','ctr','-n','k8s.io','content','get',value],
                             (fd,artifact_held[0].fileno()),max_bytes=max_bytes,
                             expected_digest=expected_digest)

        def verify_retained(value, size):
            get_blob(value, size, expected_digest=value)

        binary=hashes['release/bin/fcd']
        return verify_content(report,source,binary,prior_image,digest.hexdigest(),get_blob,
                              read_bounded=get_blob,verify_retained=verify_retained)

    def build(fd):
        artifact=artifact_held[0]
        validate_lease(artifact)
        inherited=lease_environment(artifact,exclusive=True)
        previous={key:os.environ.get(key) for key in inherited}
        try:
            os.environ.update(inherited)
            result=call(['python3','-I',str(root/'image.py')],timeout=180,check=False,fds=(fd,artifact.fileno()))
        finally:
            for key,value in previous.items():
                if value is None:os.environ.pop(key,None)
                else:os.environ[key]=value
        (root/'image.stdout').write_text(result.stdout)
        (root/'image.stderr').write_text(result.stderr)
        if result.returncode!=0:raise ValueError('producer failed; never replay')
        image_content(fd)

    def observed_admission_preimage(fd):
        validate_lease(artifact_held[0])
        prepared_release.validate_custody(fd,release_lease)
        observed = current_preimage()
        reject_original_coordinator()
        validate_lease(artifact_held[0])
        return observed

    def admission_inputs(fd):
        reviewed_inputs(fd)
        image_content(fd)
        # Keep the exact current deployment observation after the slow content
        # reads; the final window then needs only another preimage read.
        return observed_admission_preimage(fd)

    def rollout(fd):
        reject_original_coordinator()
        validate_lease(artifact_held[0])
        # No outer timeout may bypass original reaping/reconciliation.
        try:runpy.run_path(str(root/'rollout.py'),run_name='__main__')
        except SystemExit as end:
            if end.code not in (None,0):raise ValueError('inspect unresolved operation; never replay')
        proof=json.loads((root/'live-proof.json').read_text())
        if proof['source']!=source or proof['state']!='verified_deployed':
            raise ValueError('live proof missing')
        if call(['systemctl','is-active','firecontroller-offsite-batch.timer']).stdout.strip()!='active':
            raise ValueError('timer is not active')
        prepared_release.durable_new(root/'coordinator-result.json',{'source':source,'state':'verified_timer_active'},completion=True)
        return proof

    # Both modes take artifact custody inside the release custody callback,
    # before either irreversible start marker, and retain it through return.
    def acquire_artifact():
        if artifact_held[0] is None:
            artifact=open_lease(root/'image-artifact.lock')
            try:fcntl.flock(artifact,fcntl.LOCK_EX|fcntl.LOCK_NB)
            except BaseException:artifact.close();raise
            artifact_held[0]=artifact

    def held_prepare_inputs(fd):
        acquire_artifact()
        return inputs(fd)

    def held_inputs(fd):
        acquire_artifact()
        return admission_inputs(fd)
    prior_path = list(sys.path)
    lease_keys = ('FC_PREP_ROLLOUT_FD', 'FC_ROLLOUT_FD')
    prior_env = {key: os.environ.get(key) for key in lease_keys}
    try:
        sys.path.insert(0, str(root/'release/tools/deploy'))
        from artifact_retention import lease_environment, open_lease, validate_lease
        if mode=='--prepare-reviewed-image':
            return prepared_release.prepare(root,release_lease,identity,held_prepare_inputs,build)
        return prepared_release.admit(root,release_lease,identity,held_inputs,window,rollout,
                                      observe_preimage=observed_admission_preimage)
    finally:
        try:
            if artifact_held[0] is not None:
                artifact_held[0].close()
        finally:
            sys.path[:] = prior_path
            for key, value in prior_env.items():
                if value is None:
                    os.environ.pop(key, None)
                else:
                    os.environ[key] = value
