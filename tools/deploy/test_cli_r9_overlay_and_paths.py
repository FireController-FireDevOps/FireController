import unittest
from unittest.mock import patch

import image_layers
import prepare_successor
import test_image_layers


class CliR9OverlayAndPaths(unittest.TestCase):
    def test_overlay_producer_rejects_oversized_expansion(self):
        manifest, config, blobs = test_image_layers.ReplacementTests().fixture(count=1)
        self.assertEqual(image_layers.replacement_base(manifest, config, blobs.__getitem__)[2], 1)
        with patch.object(image_layers, 'MAX_OVERLAY', 256):
            with self.assertRaisesRegex(ValueError, 'expanded size exceeds bounds'):
                image_layers.replacement_base(manifest, config, blobs.__getitem__)

    def test_shell_assignment_preserves_path_containing_equals(self):
        for code, expected in [
            ("os.system('OPERATION_DIR=/srv/old /usr/bin/tool')", True),
            ("subprocess.run('OPERATION_DIR=/srv/old /usr/bin/tool', shell=True)", True),
            ("subprocess.run('OPERATION_DIR=/srv/old=sibling/data /usr/bin/tool', shell=True)", False),
            ("os.system('OPERATION_DIR=/srv/old/file=name /usr/bin/tool')", True),
            ("p='/srv/old=sibling/data'", False),
            ("p='/srv/old/file=name'", True),
        ]:
            with self.subTest(code=code):
                self.assertIs(prepare_successor.references_root(code, '/srv/old'), expected)
