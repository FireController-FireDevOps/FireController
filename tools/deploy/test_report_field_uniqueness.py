"""In-memory checks for the strict report decoder."""
import hashlib
import json
import unittest
from unittest.mock import patch

import rehearsal_operation as operation
from artifact_retention import Refuse


class ReportFieldUniquenessTest(unittest.TestCase):
    def test_report_hashes_and_semantics_for_unique_fields_are_unchanged(self):
        revision = "a" * 40
        tables = {
            "fixture": {"rows": 0, "sha256": "b" * 64},
            "sibling": {"rows": 1, "sha256": "c" * 64},
        }
        report = {
            "state": "passed", "source_revision": revision,
            "harness": "candidate-specific-schema-init-v1",
            "existing_table_counts_unchanged": True,
            "existing_table_logical_digests_unchanged": True,
            "provider_workers_constructed": False, "tables": tables,
        }
        body = json.dumps(report).encode()
        raw = hashlib.sha256(body).hexdigest()
        semantic = hashlib.sha256(json.dumps(tables, sort_keys=True, separators=(",", ":")).encode()).hexdigest()
        with patch.object(operation, "verified_file", return_value=(raw, None, body)):
            self.assertEqual(operation.checked_report("unused", revision), (raw, semantic))

    def test_duplicate_benign_field_rejects_at_every_object_boundary(self):
        for body in (b'{"label": 1, "label": 1}', b'{"nested": {"label": 1, "label": 1}}'):
            with (self.subTest(body=body),
                  patch.object(operation, "verified_file", return_value=("unused", None, body)),
                  self.assertRaisesRegex(Refuse, "duplicate rehearsal report field")):
                operation.checked_report("unused", "a" * 40)
