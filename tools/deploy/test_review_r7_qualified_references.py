import unittest
from unittest.mock import Mock

import prepare_successor
from prepared_image_content import verify_content


class QualifiedReferenceTests(unittest.TestCase):
    def test_recovery_paths_compare_complete_decoded_components(self):
        root = '/srv/slot'
        for source, matches in [
            ("where = '/srv/slot:next'", False),
            ("where = '/srv/slot:next/data'", False),
            ("where = '/srv/slot/data'", True),
            ("where = '/srv/slot'", True),
            (r"where = '/srv/slo\x74/data'", True),
            ("where = 'read --flag=/srv/slot/data'", True),
            ("where = 'cd /srv/slot; echo done'", True),
            ("where = '/srv/slot name/data'", False),
        ]:
            with self.subTest(source=source):
                self.assertIs(prepare_successor.references_root(source, root), matches)

    def test_prepared_ref_is_qualified_before_reading_graph(self):
        report = {
            'source': 'source', 'binary_sha256': 'binary', 'previous_image': 'previous',
            'archive_sha256': 'archive', 'unchanged_runtime_config': True,
            'source_revision_label_only': True, 'added_layer_files': ['fcd'],
        }
        reader = Mock()
        for ref in (
            'localhost/firecontroller@@sha256:' + 'a' * 64,
            'localhost/firecontroller@sha256:' + 'a' * 63,
            'localhost/firecontroller@sha256:' + 'A' * 64,
            'localhost/firecontroller@sha256:' + 'a' * 64 + '\n',
        ):
            with self.subTest(ref=ref), self.assertRaisesRegex(ValueError, 'unexpected image reference'):
                verify_content(dict(report, image=ref), 'source', 'binary', 'previous',
                               'archive', reader)
        reader.assert_not_called()
