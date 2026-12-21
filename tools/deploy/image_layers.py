"""Replace only verified terminal single-binary development overlays.

This changes newly built manifests; it never removes containerd content or tags.
"""
import copy
import gzip
import hashlib
import io
import re
import tarfile
import zlib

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
    history = config.get('history')
    if history is None:
        history = []
    if layers and history == []:
        # Keep positions without claiming provenance for unannotated layers.
        history = config['history'] = [{} for _ in layers]
    if (not isinstance(history, list)
            or any(not isinstance(entry, dict) or (entry.get('empty_layer') is not None and type(entry['empty_layer']) is not bool)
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
        try:
            with gzip.GzipFile(fileobj=io.BytesIO(compressed)) as stream:
                plain = stream.read(MAX_OVERLAY + 1)
            if len(plain) > MAX_OVERLAY:
                raise ValueError('daemon overlay expanded size exceeds bounds')
            if 'sha256:' + hashlib.sha256(plain).hexdigest() != diffs[-1]:
                raise ValueError('daemon overlay diff identity mismatch')
            with tarfile.open(fileobj=io.BytesIO(plain), mode='r:') as archive:
                # Same rule as prepared_image_content.verify_binary_layer; the
                # standalone producer cannot import it. test_overlay_rule_parity
                # drives both with one table so the copies cannot drift.
                member = archive.next()
                if (member is None or member.name != 'fcd' or not member.isreg()
                        or member.type != tarfile.REGTYPE or member.mode != 0o555
                        or member.offset != 0 or member.offset_data != tarfile.BLOCKSIZE
                        or member.pax_headers or member.sparse is not None
                        or member.uid != 0 or member.gid != 0
                        or member.uname not in ('', 'root') or member.gname not in ('', 'root')
                        or member.linkname or member.devmajor or member.devminor
                        or not 1 <= member.size <= MAX_OVERLAY or archive.next() is not None):
                    raise ValueError('daemon overlay is not exclusively the replaced binary')
                member_end = member.offset_data + member.size
                block = tarfile.BLOCKSIZE
                padded_end = (member_end + block - 1) // block * block
                if (len(plain) % block or len(plain) < padded_end + 2 * block
                        or plain.count(0, member_end) != len(plain) - member_end):
                    raise ValueError('invalid daemon overlay tar termination')
        except (EOFError, OSError, tarfile.TarError, zlib.error) as exc:
            raise ValueError('cannot decode daemon overlay') from exc
        layers.pop()
        diffs.pop()
        del history[index]
        index -= 1
        removed += 1
    return manifest, config, removed
