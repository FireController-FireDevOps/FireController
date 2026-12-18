"""Replace only verified terminal single-binary development overlays.

This changes newly built manifests; it never removes containerd content or tags.
"""
import copy
import gzip
import hashlib
import io
import re
import tarfile

PREFIX = 'Install qualified clean develop FireController '
LEGACY_PREFIX = 'Install qualified FireController '
# Match the stored and expanded limits of prepared_image_content.MAX_OVERLAY.
MAX_OVERLAY = 64 * 1024 * 1024


def overlay_history(source_revision):
    """Single producer marker shared with verified overlay recognition."""
    if not isinstance(source_revision, str) or not re.fullmatch(r'[0-9a-f]{40}', source_revision):
        raise ValueError('exact source revision required')
    return {'created_by': PREFIX + source_revision}


def replacement_base(manifest, config, get_blob):
    manifest, config = copy.deepcopy(manifest), copy.deepcopy(config)
    layers = manifest['layers']
    diffs = config['rootfs']['diff_ids']
    if len(layers) != len(diffs):
        raise ValueError('layer/diff identity mismatch')
    history = config.get('history', [])
    if layers and history == []:
        # Keep positions without claiming provenance for unannotated layers.
        history = config['history'] = [{} for _ in layers]
    if (not isinstance(history, list)
            or any(not isinstance(entry, dict) or type(entry.get('empty_layer', False)) is not bool
                   for entry in history)
            or sum(not entry.get('empty_layer', False) for entry in history) != len(layers)):
        raise ValueError('history/layer identity mismatch')
    removed = 0
    # OCI history rows marked empty_layer do not have a corresponding
    # filesystem layer. Preserve those rows and stop at the first unverified
    # filesystem layer, even when later metadata rows are present.
    index = len(history) - 1
    while layers and index >= 0:
        entry = history[index]
        if entry.get('empty_layer'):
            index -= 1
            continue
        created_by = entry.get('created_by')
        if (not isinstance(created_by, str)
                or not any(re.fullmatch(re.escape(prefix) + r'[0-9a-f]{40}', created_by)
                           for prefix in (PREFIX, LEGACY_PREFIX))):
            break
        layer = layers[-1]
        if layer.get('mediaType') != 'application/vnd.oci.image.layer.v1.tar+gzip':
            raise ValueError('unexpected daemon overlay format')
        if type(layer.get('size')) is not int or not 1 <= layer['size'] <= MAX_OVERLAY:
            raise ValueError('daemon overlay stored size exceeds bounds')
        compressed = get_blob(layer['digest'])
        if len(compressed) != layer['size'] or 'sha256:' + hashlib.sha256(compressed).hexdigest() != layer['digest']:
            raise ValueError('daemon overlay content identity mismatch')
        with gzip.GzipFile(fileobj=io.BytesIO(compressed)) as stream:
            plain = stream.read(MAX_OVERLAY + 1)
        if len(plain) > MAX_OVERLAY:
            raise ValueError('daemon overlay expanded size exceeds bounds')
        if 'sha256:' + hashlib.sha256(plain).hexdigest() != diffs[-1]:
            raise ValueError('daemon overlay diff identity mismatch')
        with tarfile.open(fileobj=io.BytesIO(plain), mode='r:') as archive:
            entries = archive.getmembers()
            if len(entries) != 1 or entries[0].name != 'fcd' or not entries[0].isreg() or entries[0].mode != 0o555 or not 1 <= entries[0].size <= MAX_OVERLAY:
                raise ValueError('daemon overlay is not exclusively the replaced binary')
            # Match the independent prepared-image reader without importing
            # its operation-scoped module into the standalone producer.
            member_end = entries[0].offset_data + entries[0].size
            block = tarfile.BLOCKSIZE
            padded_end = (member_end + block - 1) // block * block
            if (len(plain) % block or len(plain) < padded_end + 2 * block
                    or plain.count(0, member_end) != len(plain) - member_end):
                raise ValueError('invalid daemon overlay tar termination')
        layers.pop()
        diffs.pop()
        del history[index]
        index -= 1
        removed += 1
    return manifest, config, removed
