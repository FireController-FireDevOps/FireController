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
MAX_METADATA = 4 * 1024 * 1024
MAX_OVERLAY = 64 * 1024 * 1024
GZIP_LAYER = 'application/vnd.oci.image.layer.v1.tar+gzip'
DIGEST = re.compile(r'sha256:[0-9a-f]{64}')
REVISION = 'org.opencontainers.image.revision'
OVERLAY_PREFIXES = ('Install qualified clean develop FireController ',
                    'Install qualified FireController ')


def check_descriptor(digest, size, limit, *, allow_unknown_size=False):
    if not isinstance(digest, str) or not DIGEST.fullmatch(digest):
        raise ValueError('invalid content identity')
    if not (allow_unknown_size and size is None) and (type(size) is not int or not 1 <= size <= limit):
        raise ValueError('invalid content size')


def checked_blob(get_blob, digest, size=None, *, allow_unknown_size=False, limit=MAX_CONTENT, read_bounded=None):
    check_descriptor(digest, size, limit, allow_unknown_size=allow_unknown_size)
    raw = get_blob(digest) if read_bounded is None else read_bounded(digest, size or limit)
    if not isinstance(raw, bytes) or len(raw) > limit:
        raise ValueError('invalid content bytes')
    if size is not None and len(raw) != size:
        raise ValueError('content size changed')
    if 'sha256:'+hashlib.sha256(raw).hexdigest() != digest:
        raise ValueError('content digest changed')
    return raw


def validate_tar_end(plain, member_end):
    """Require zero member padding, two end blocks, and only whole zero padding blocks."""
    block = tarfile.BLOCKSIZE
    padded_end = (member_end + block - 1) // block * block
    if (len(plain) % block or len(plain) < padded_end + 2 * block
            or plain.count(0, member_end) != len(plain) - member_end):
        raise ValueError('invalid prepared binary tar termination')


def verify_binary_layer(layer, raw, diff_id, binary_hash):
    """Verify the terminal, single-file overlay produced for this release."""
    if layer.get('mediaType') != GZIP_LAYER:
        raise ValueError('unexpected prepared binary layer format')
    try:
        with gzip.GzipFile(fileobj=io.BytesIO(raw)) as compressed:
            plain = compressed.read(MAX_OVERLAY + 1)
        if len(plain) > MAX_OVERLAY:
            raise ValueError('prepared binary layer exceeds the content limit')
        if 'sha256:' + hashlib.sha256(plain).hexdigest() != diff_id:
            raise ValueError('prepared binary layer diff identity changed')
        with tarfile.open(fileobj=io.BytesIO(plain), mode='r:') as archive:
            member = archive.next()
            if (member is None or member.name != 'fcd' or not member.isreg()
                    or member.type != tarfile.REGTYPE or member.mode != 0o555
                    or member.offset != 0 or member.offset_data != tarfile.BLOCKSIZE
                    or member.pax_headers or member.sparse is not None
                    or member.uid != 0 or member.gid != 0
                    or member.uname not in ('', 'root') or member.gname not in ('', 'root')
                    or member.linkname or member.devmajor or member.devminor
                    or not 1 <= member.size <= MAX_OVERLAY):
                raise ValueError('prepared layer must contain only the qualified fcd')
            validate_tar_end(plain, member.offset_data + member.size)
            payload = archive.extractfile(member)
            actual = hashlib.sha256()
            with payload:
                while chunk := payload.read(1024 * 1024):
                    actual.update(chunk)
            if ((binary_hash is not None and actual.hexdigest() != binary_hash)
                    or archive.next() is not None):
                raise ValueError('prepared layer does not match the qualified fcd')
    except (EOFError, OSError, tarfile.TarError, zlib.error) as exc:
        raise ValueError('invalid prepared binary layer') from exc


def verify_content(report, source, binary_hash, previous_image, archive_hash, get_blob, *,
                   read_bounded=None, verify_retained=None):
    if report['source'] != source or report['binary_sha256'] != binary_hash or report['previous_image'] != previous_image:
        raise ValueError('prepared source/preimage changed')
    if report['archive_sha256'] != archive_hash or report['unchanged_runtime_config'] is not True or report['source_revision_label_only'] is not True or report['added_layer_files'] != ['fcd']:
        raise ValueError('unqualified image producer result')
    image=report['image']
    if not isinstance(image, str) or not re.fullmatch(r'localhost/firecontroller@sha256:[0-9a-f]{64}', image):
        raise ValueError('unexpected image reference')
    cfg, layers, diffs = read_graph(image, get_blob, read_bounded=read_bounded)
    prior_cfg, prior_layers, prior_diffs = read_graph(previous_image, get_blob, read_bounded=read_bounded)
    runtime = cfg.get('config')
    if not isinstance(runtime, dict):
        raise ValueError('prepared image requires a runtime configuration object')
    labels = runtime.get('Labels')
    if not isinstance(labels, dict) or labels.get(REVISION) != source:
        raise ValueError('image revision changed')
    # The OCI config object is optional, but this proof attests that
    # the exact prior runtime configuration has been preserved.
    expected_runtime = prior_cfg.get('config')
    if not isinstance(expected_runtime, dict):
        raise ValueError('prior image requires a runtime configuration object')
    prior_labels = expected_runtime.get('Labels')
    if prior_labels is None:
        prior_labels = {}
    if not isinstance(prior_labels, dict):
        raise ValueError('invalid prior image labels')
    expected_runtime = dict(expected_runtime, Labels=dict(prior_labels, **{REVISION: source}))
    if canonical_json(runtime) != canonical_json(expected_runtime):
        raise ValueError('prepared runtime configuration changed')
    if any(canonical_json(cfg.get(key)) != canonical_json(prior_cfg.get(key))
           for key in ('architecture', 'variant', 'os', 'os.version', 'os.features')):
        raise ValueError('prepared runtime platform changed')

    # Retained layers must be the unchanged ordered descriptor/DiffID pairs
    # in the digest-pinned prior image. Do not decompress retained base layers.
    retained = len(layers) - 1
    if (canonical_json(layers[:-1]) != canonical_json(prior_layers[:retained])
            or diffs[:-1] != prior_diffs[:retained]):
        raise ValueError('prepared inherited layer/diff identity changed')
    if len(prior_layers) > retained:
        history = prior_cfg.get('history')
        if history is None:
            history = []
        if not isinstance(history, list) or any(
            not isinstance(entry, dict) or (entry.get('empty_layer') is not None and type(entry['empty_layer']) is not bool)
            for entry in history
        ):
            raise ValueError('prepared image removed unqualified layers')
        layer_history = [entry for entry in history if not entry.get('empty_layer', False)]
        if len(layer_history) != len(prior_layers):
            raise ValueError('prepared image removed unqualified layers')
        for entry, layer, diff in zip(layer_history[retained:], prior_layers[retained:], prior_diffs[retained:]):
            marker = entry.get('created_by')
            if not isinstance(marker, str) or not any(re.fullmatch(re.escape(prefix) + r'[0-9a-f]{40}', marker)
                                                   for prefix in OVERLAY_PREFIXES):
                raise ValueError('prepared image removed unqualified layers')
            verify_binary_layer(layer, checked_blob(get_blob, layer['digest'], layer['size'],
                                                       limit=MAX_OVERLAY, read_bounded=read_bounded),
                                diff, None)
    terminal = layers[-1]
    verify_binary_layer(terminal, checked_blob(get_blob, terminal['digest'], terminal['size'],
                                              limit=MAX_OVERLAY, read_bounded=read_bounded),
                        diffs[-1], binary_hash)
    for layer in layers[:-1]:
        digest, size = layer['digest'], layer['size']
        if verify_retained is None:
            checked_blob(get_blob, digest, size, read_bounded=read_bounded)
        else:
            verify_retained(digest, size)
    return image


def canonical_json(value):
    return json.dumps(value, sort_keys=True, allow_nan=False)


def read_graph(reference, get_blob, *, read_bounded=None):
    if not isinstance(reference, str) or '@' not in reference:
        raise ValueError('digest-pinned image reference required')
    manifest = json.loads(checked_blob(get_blob, reference.rsplit('@', 1)[1],
                                       allow_unknown_size=True, limit=MAX_METADATA, read_bounded=read_bounded))
    layers = manifest['layers']
    if manifest['schemaVersion'] != 2 or not isinstance(layers, list) or not 1 <= len(layers) <= 128:
        raise ValueError('unbounded/invalid OCI graph')
    for layer in layers:
        check_descriptor(layer['digest'], layer.get('size'), MAX_CONTENT)
    cfg = manifest['config']
    if cfg.get('mediaType') not in ('application/vnd.oci.image.config.v1+json',
                                    'application/vnd.docker.container.image.v1+json'):
        raise ValueError('unsupported OCI config media type')
    check_descriptor(cfg['digest'], cfg.get('size'), MAX_METADATA)
    config = json.loads(checked_blob(get_blob, cfg['digest'], cfg['size'],
                                     limit=MAX_METADATA, read_bounded=read_bounded))
    rootfs = config.get('rootfs')
    if not isinstance(rootfs, dict) or rootfs.get('type') != 'layers':
        raise ValueError('invalid OCI rootfs type')
    diffs = rootfs.get('diff_ids')
    if (not isinstance(diffs, list) or len(diffs) != len(layers)
            or not all(isinstance(diff, str) and DIGEST.fullmatch(diff) for diff in diffs)):
        raise ValueError('prepared layer/diff identity mismatch')
    return config, layers, diffs
