"""Synthetic bounded-name screening and malformed JSON input recovery."""
import json
import re
import time
import unittest
from pathlib import Path
from unittest.mock import patch

import backup_key
import test_backup_key


def excessive_nesting():
    # CPython 3.12+ can decode deeper than getrecursionlimit() before
    # rejecting C-parser nesting. This remains only a 20 KiB fixture.
    depth = 10000
    return "[" * depth + "0" + "]" * depth


class BackupKeyScreeningBounds(unittest.TestCase):
    def setUp(self):
        self.fixture = test_backup_key.BackupKey()
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)

    def test_long_hyphenated_nonsecret_is_screened_without_quadratic_rescan(self):
        # Use only small, inert synthetic strings. CPU time avoids wall-clock
        # scheduler noise, and minimum-of-two reduces one-time setup effects.
        def elapsed(characters):
            text = "-a" * (characters // 2)
            start = time.process_time()
            self.assertIsNone(backup_key.looks_secret(text, set()))
            return time.process_time() - start

        short = min(elapsed(1000) for _ in range(2))
        long = min(elapsed(4000) for _ in range(2))
        self.assertLessEqual(long, max(0.08, 9 * short),
                             f"screening CPU grew from {short:.5f}s to {long:.5f}s")

    def test_scheme_prefix_has_one_attempt_per_run(self):
        pattern = dict(backup_key.LOOKS_SECRET)["a password in an address"]

        def elapsed(characters):
            text = "-a" * (characters // 2)
            start = time.process_time()
            self.assertIsNone(re.search(pattern, text))
            return time.process_time() - start

        short = min(elapsed(4000) for _ in range(2))
        long = min(elapsed(16000) for _ in range(2))
        self.assertLessEqual(long, max(0.02, 9 * short),
                             f"scheme scanning CPU grew from {short:.5f}s to {long:.5f}s")

    def test_url_screening_scales_with_span_length(self):
        def elapsed(n):
            text = "https://a/" * n
            start = time.process_time()
            self.assertIsNone(backup_key.looks_secret(text, set()))
            return time.process_time() - start

        short = min(elapsed(200) for _ in range(2))
        long = min(elapsed(1000) for _ in range(2))
        self.assertLessEqual(long, max(0.08, 12 * short))

    def test_url_screening_preserves_nested_and_adjacent_addresses(self):
        for suffix in ("http://n.ntfy.sh/topic", "https://hc-ping.com/test",
                       "https://a/path?x=1&ApiKEY=value", "https://a/?sig=x",
                       "https://a/b/" + "abc1" * 6):
            for separator in ("", " ", '"'):
                with self.subTest(suffix=suffix, separator=separator):
                    text = "https://example.test/" + separator + suffix
                    self.assertTrue(backup_key.address_token(text))
                    self.assertIsNotNone(backup_key.looks_secret(text, set()))
        self.assertIsNone(backup_key.looks_secret("https://example.test/help?key=&x=y", set()))

    def test_guarded_names_and_address_still_detect_literal_secrets(self):
        for text in (
            "--fixture-token\n: synthetic0123456789",
            '"prefix-with-api_key"\n = "synthetic0123456789"',
            "nested._prefix-password\n: synthetic0123456789",
            "--https://fixture-user:fixture-password@invalid.example/",
            "+123.demo://fixture-user:fixture-password@invalid.example/",
        ):
            with self.subTest(text=text):
                self.assertIsNotNone(backup_key.looks_secret(text, set()))

    def test_guarded_name_preserves_original_unicode_word_boundary(self):
        self.assertIsNone(backup_key.looks_secret("étoken\n: synthetic0123456789", set()))
        self.assertIsNone(backup_key.looks_secret("éprivate-key\n: synthetic0123456789", set()))
        self.assertIsNotNone(backup_key.looks_secret("éprefix-token\n: synthetic0123456789", set()))

    def test_excessive_structured_screening_is_not_plaintext_fallback(self):
        self.assertEqual(backup_key.looks_secret(excessive_nesting(), set()),
                         "unreadable structured data")

    def test_excessive_credential_json_and_listing_fail_at_input_boundary(self):
        nested = '{"token":' + excessive_nesting() + '}'
        with self.assertRaisesRegex(backup_key.Failed, "credential JSON exceeds"):
            backup_key.secret_file_values(Path("auth.json"), nested)
        with self.assertRaisesRegex(backup_key.Failed, "credential JSON exceeds"):
            backup_key.rclone_secret_values("[cloud]\ntoken = " + nested)
        f = self.fixture
        folder = backup_key.Folder(str(f.root / "rclone"), f.conf, "cloud:place", f.root)
        with patch.object(folder, "run", return_value=excessive_nesting().encode()):
            with self.assertRaisesRegex(backup_key.Failed, "rclone listing (exceeds|is invalid)"):
                folder.names()
        with patch.object(folder, "run", return_value=b'[[0]]'):
            with self.assertRaisesRegex(backup_key.Failed, "rclone listing is invalid"):
                folder.names()

    def test_excessive_batch_nesting_replaces_success_without_traceback(self):
        f = self.fixture
        f.run_tool()
        self.assertNotIn("problem", json.loads(f.result.read_text()))
        f.batch.write_text(excessive_nesting())
        said = f.run_tool(code=1)
        self.assertIn("batch settings: FAILED: configuration could not be read", said)
        self.assertNotIn("Traceback", said)
        result = json.loads(f.result.read_text())
        self.assertEqual(result["problem"], "batch settings")
        self.assertIn("failing_since", result)

    def test_excessive_existing_report_nesting_cannot_block_failure_record(self):
        f = self.fixture
        f.result.write_text(excessive_nesting())
        f.batch.write_text("{")
        said = f.run_tool(code=1)
        self.assertNotIn("Traceback", said)
        report = json.loads(f.result.read_text())
        self.assertEqual(report["problem"], "batch settings")
        self.assertIn("failing_since", report)

    def test_invalid_previous_failure_since_shape_is_replaced(self):
        f = self.fixture
        f.result.write_text(json.dumps({"failing_since": ["not a timestamp"]}))
        f.batch.write_text("{")
        f.run_tool(code=1)
        report = json.loads(f.result.read_text())
        self.assertEqual(report["problem"], "batch settings")
        self.assertIsInstance(report["failing_since"], str)

    def test_excessive_destination_nesting_does_not_block_other_keys(self):
        f = self.fixture
        f.run_tool()
        folder = f.cloud / "place" / backup_key.FOLDER
        previous_setup = (folder / backup_key.SETUP).read_bytes()
        f.key("second-key")
        bad = f.root / "offsite-bad.json"
        bad.write_text(excessive_nesting())
        separate = f.root / "offsite.json"
        f.batch.write_text(json.dumps({"configs": [str(bad), str(separate)]}))
        (f.root / "calls").unlink()

        said = f.run_tool(code=1)
        self.assertIn("offsite-bad: FAILED:", said)
        self.assertNotIn("Traceback", said)
        self.assertIn("lsjson", (f.root / "calls").read_text())
        self.assertIn(b"password = second-key", (folder / backup_key.KEY).read_bytes())
        # No setup can be safely republished without every selected
        # destination's comparison data; keep the previously screened copy.
        self.assertEqual((folder / backup_key.SETUP).read_bytes(), previous_setup)
        self.assertEqual(json.loads(f.result.read_text())["problem"], "offsite-bad")


if __name__ == "__main__":
    unittest.main()
