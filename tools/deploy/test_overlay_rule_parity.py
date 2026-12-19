"""Pin one overlay rule: the producer removes exactly what the verifier accepts.

image_layers.py stays standalone (it is published without the verifier), so the
two checks live in separate modules. This table drives both with the same bytes;
any drift fails here instead of after preparation-started.json fences a retry.
"""
import gzip
import hashlib
import io
import tarfile
import unittest
from unittest.mock import patch

import image_layers
from image_layers import PREFIX, replacement_base
from prepared_image_content import verify_binary_layer


def overlay(edit=None, *, extra_before=False, extra_after=False, tar_format=tarfile.USTAR_FORMAT,
            end_blocks=2):
    out = io.BytesIO()
    with tarfile.open(fileobj=out, mode='w', format=tar_format) as archive:
        if extra_before:
            directory = tarfile.TarInfo('etc'); directory.type = tarfile.DIRTYPE; directory.mode = 0o755
            archive.addfile(directory)
        member = tarfile.TarInfo('fcd'); member.size = 6; member.mode = 0o555
        if edit:
            edit(member)
        archive.addfile(member, io.BytesIO(b'daemon') if member.isreg() else None)
        if extra_after:
            other = tarfile.TarInfo('other'); other.size = 1; other.mode = 0o555
            archive.addfile(other, io.BytesIO(b'x'))
    plain = out.getvalue()
    if end_blocks != 2:
        data_end = len(plain.rstrip(b'\0'))
        padded = (data_end + tarfile.BLOCKSIZE - 1) // tarfile.BLOCKSIZE * tarfile.BLOCKSIZE
        plain = plain[:padded + end_blocks * tarfile.BLOCKSIZE]
    packed = gzip.compress(plain, mtime=0)
    layer = {'mediaType': 'application/vnd.oci.image.layer.v1.tar+gzip',
             'digest': 'sha256:' + hashlib.sha256(packed).hexdigest(), 'size': len(packed)}
    return layer, 'sha256:' + hashlib.sha256(plain).hexdigest(), packed


def setter(**fields):
    def edit(member):
        for name, value in fields.items():
            setattr(member, name, value)
    return edit


CASES = {
    'qualified': {},
    'uid': {'edit': setter(uid=1000)},
    'gid': {'edit': setter(gid=1)},
    'uname': {'edit': setter(uname='ben')},
    'gname': {'edit': setter(gname='staff')},
    'mode': {'edit': setter(mode=0o755)},
    'name': {'edit': setter(name='bin/fcd')},
    'empty': {'edit': setter(size=0)},
    'symlink': {'edit': setter(type=tarfile.SYMTYPE, linkname='/bin/sh', size=0)},
    'pax header': {'tar_format': tarfile.PAX_FORMAT, 'edit': setter(pax_headers={'comment': 'x'})},
    'leading member': {'extra_before': True},
    'trailing member': {'extra_after': True},
    'one end block': {'end_blocks': 1},
    'extra zero block': {'end_blocks': 3},
    'pax comment': {'tar_format': tarfile.PAX_FORMAT, 'edit': setter(pax_headers={'comment': 'fixture'})},
    'gnu binary mtime': {'tar_format': tarfile.GNU_FORMAT, 'edit': setter(mtime=1 << 34)},
}
# Whole zero blocks after the two end blocks are ordinary tar record padding.
# GNU's fixed-header binary mtime does not add a record or alter overlay identity.
ACCEPTED = {'qualified', 'extra zero block', 'gnu binary mtime'}


def producer_removals(layer, diff, packed):
    base = {'mediaType': layer['mediaType'], 'digest': 'sha256:' + '0' * 64, 'size': 1}
    manifest = {'layers': [base, layer]}
    config = {'rootfs': {'diff_ids': ['sha256:' + '1' * 64, diff]},
              'history': [{'created_by': 'base'}, {'created_by': PREFIX + '2' * 40}]}
    return replacement_base(manifest, config, {layer['digest']: packed}.__getitem__)[2]


def producer_accepts(layer, diff, packed):
    try:
        return producer_removals(layer, diff, packed) == 1
    except ValueError:
        return False


def verifier_accepts(layer, diff, packed):
    try:
        verify_binary_layer(layer, packed, diff, None)
    except ValueError:
        return False
    return True


class OverlayRuleParityTests(unittest.TestCase):
    def test_producer_reports_decoder_failure_as_value_error(self):
        layer, diff, packed = overlay()
        for failure in (gzip.BadGzipFile("inert"), EOFError("inert"), OSError("inert")):
            with self.subTest(error=type(failure).__name__):
                with patch.object(image_layers.gzip, "GzipFile", side_effect=failure) as decoder:
                    with self.assertRaisesRegex(ValueError, "cannot decode daemon overlay") as caught:
                        producer_removals(layer, diff, packed)
                    self.assertIs(caught.exception.__cause__, failure)
                    decoder.assert_called_once()

    def test_producer_and_verifier_agree_on_every_overlay(self):
        for case, options in CASES.items():
            with self.subTest(case=case):
                built = overlay(**options)
                verifier = verifier_accepts(*built)
                self.assertEqual(producer_accepts(*built), verifier)
                self.assertEqual(verifier, case in ACCEPTED)


if __name__ == '__main__':
    unittest.main()
