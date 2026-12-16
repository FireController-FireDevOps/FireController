"""Revalidate the exact prepared OCI graph before deferred admission.

Read-only; get_blob is the operation's bounded containerd content reader.
This verifies stored bytes, not live Kubernetes runtime or image authenticity.
"""
import gzip
import hashlib
import io
import json
import re
import tarfile
import zlib

MAX_CONTENT = 512 * 1024 * 1024
GZIP_LAYER = 'application/vnd.oci.image.layer.v1.tar+gzip'
DIGEST = re.compile(r'sha256:[0-9a-f]{64}')


def checked_blob(get_blob, digest, size=None):
    if not isinstance(digest, str) or not DIGEST.fullmatch(digest):
        raise ValueError('invalid content identity')
    if size is not None and (type(size) is not int or size < 1 or size > MAX_CONTENT):
        raise ValueError('invalid content size')
    raw = get_blob(digest)
    if not isinstance(raw, bytes) or len(raw) > MAX_CONTENT:
        raise ValueError('invalid content bytes')
    if size is not None and len(raw) != size:
        raise ValueError('content size changed')
    if 'sha256:'+hashlib.sha256(raw).hexdigest() != digest:
        raise ValueError('content digest changed')
    return raw


def verify_binary_layer(layer, raw, diff_id, binary_hash):
    """Verify the terminal, single-file overlay produced for this release."""
    if layer.get('mediaType') != GZIP_LAYER:
        raise ValueError('unexpected prepared binary layer format')
    try:
        with gzip.GzipFile(fileobj=io.BytesIO(raw)) as compressed:
            plain = compressed.read(MAX_CONTENT + 1)
        if len(plain) > MAX_CONTENT:
            raise ValueError('prepared binary layer exceeds the content limit')
        if 'sha256:' + hashlib.sha256(plain).hexdigest() != diff_id:
            raise ValueError('prepared binary layer diff identity changed')
        with tarfile.open(fileobj=io.BytesIO(plain), mode='r:') as archive:
            member = archive.next()
            if (member is None or member.name != 'fcd' or not member.isreg()
                    or member.mode != 0o555 or member.size < 1):
                raise ValueError('prepared layer must contain only the qualified fcd')
            payload = archive.extractfile(member)
            actual = hashlib.sha256()
            with payload:
                while chunk := payload.read(1024 * 1024):
                    actual.update(chunk)
            if actual.hexdigest() != binary_hash or archive.next() is not None:
                raise ValueError('prepared layer does not match the qualified fcd')
    except (EOFError, OSError, tarfile.TarError, zlib.error) as exc:
        raise ValueError('invalid prepared binary layer') from exc


def verify_content(report, source, binary_hash, previous_image, archive_hash, get_blob):
    if report['source'] != source or report['binary_sha256'] != binary_hash or report['previous_image'] != previous_image:
        raise ValueError('prepared source/preimage changed')
    if report['archive_sha256'] != archive_hash or report['unchanged_runtime_config'] is not True or report['source_revision_label_only'] is not True or report['added_layer_files'] != ['fcd']:
        raise ValueError('unqualified image producer result')
    image=report['image']
    if not isinstance(image,str) or not image.startswith('localhost/firecontroller@'):
        raise ValueError('unexpected image reference')
    manifest=json.loads(checked_blob(get_blob,image.split('@',1)[1]))
    layers=manifest['layers']
    if manifest['schemaVersion'] != 2 or not isinstance(layers,list) or not 1 <= len(layers) <= 128:
        raise ValueError('unbounded/invalid OCI graph')
    cfg=manifest['config']
    config=json.loads(checked_blob(get_blob,cfg['digest'],cfg['size']))
    if config['config']['Labels']['org.opencontainers.image.revision'] != source:
        raise ValueError('image revision changed')
    diffs = config['rootfs']['diff_ids']
    if not isinstance(diffs, list) or len(diffs) != len(layers):
        raise ValueError('prepared layer/diff identity mismatch')
    for layer in layers[:-1]:
        checked_blob(get_blob,layer['digest'],layer['size'])
    terminal = layers[-1]
    verify_binary_layer(terminal, checked_blob(get_blob, terminal['digest'], terminal['size']),
                        diffs[-1], binary_hash)
    return image
