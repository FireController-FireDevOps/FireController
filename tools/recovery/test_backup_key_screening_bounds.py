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

    def test_crypt_boolean_does_not_screen_ordinary_settings(self):
        for value in ("true", "false"):
            settings = f"[locked]\ntype = crypt\npass_bad_blocks = {value}\npassword = synthetic\n"
            known = backup_key.rclone_secret_values(settings)
            self.assertIn("synthetic", known)
            self.assertNotIn(value, known)
            self.assertIsNone(backup_key.looks_secret("/bin/" + value, known))
            self.assertIn(value, backup_key.rclone_secret_values(settings + "password2 = " + value))

    def test_array_of_tables_is_plain_text_but_explicit_json_must_parse(self):
        known = {test_backup_key.TOKEN}
        for header in ("[[servers]]", "[[server.names]] # config"):
            text = header + '\nname = "a"'
            self.assertIsNone(backup_key.embedded_json_problem(text, known))
            self.assertTrue(backup_key.embedded_json_problem(text, known, "settings.json"))
            self.assertTrue(backup_key.looks_secret(text + "\n" + test_backup_key.TOKEN, known))
        self.assertTrue(backup_key.embedded_json_problem('[["broken"', known))
        self.assertTrue(backup_key.embedded_json_problem(json.dumps([[{"key": test_backup_key.TOKEN}]]), known))
        self.assertIsNone(backup_key.embedded_json_problem("[[true]]", known))

    def test_repeated_login_and_assignment_fragments_scale_linearly(self):
        for fragment in ("-eyJ", "token:{"):
            def elapsed(n):
                text = fragment * n
                start = time.process_time()
                self.assertIsNone(backup_key.looks_secret(text, set()))
                return time.process_time() - start

            with self.subTest(fragment=fragment):
                scale = 3 if fragment == "-eyJ" else 1
                short = min(elapsed(scale * 350) for _ in range(2))
                long = min(elapsed(scale * 1750) for _ in range(2))
                self.assertLessEqual(long, max(0.025, 12 * short))

    def test_screening_keeps_interior_boundaries_and_digit_rule(self):
        login = "eyJ" + "x" * 10 + "." + "y" * 10 + "."
        self.assertEqual(backup_key.looks_secret("a-" + login, set()), "a login token")
        self.assertIsNone(backup_key.looks_secret("a_" + login, set()))
        self.assertIsNone(backup_key.looks_secret("eyJ" + "x" * 9 + "." + "y" * 10 + ".", set()))
        value = "token\n:" + "x" * 16
        self.assertEqual(backup_key.looks_secret(value + ":1", set()), "a named secret")
        self.assertIsNone(backup_key.looks_secret(value + " 1", set()))

    def test_interrupted_final_health_write_replaces_previous_success(self):
        f = self.fixture
        original = backup_key.os.replace
        for after in (False, True):
            with self.subTest(after=after):
                f.result.write_text('{"version":1}')
                calls = []

                def interrupt(src, dest):
                    calls.append(dest)
                    if len(calls) == 1:
                        if after:
                            original(src, dest)
                        raise backup_key.InterruptedRun(143)
                    original(src, dest)

                with patch.object(backup_key, "attempt", return_value=["destination"]), \
                        patch.object(backup_key.os, "replace", interrupt):
                    with self.assertRaises(backup_key.InterruptedRun) as stopped:
                        backup_key.main(["--root", str(f.host), "--batch", str(f.batch)])
                self.assertEqual(stopped.exception.code, 143)
                self.assertEqual(json.loads(f.result.read_text())["problem"], "interrupted")
                self.assertEqual(list(f.result.parent.glob(".backup-key-*")), [])

    def test_dropbox_note_keeps_selected_namespace_only(self):
        f = self.fixture
        f.conf.write_text(f.conf.read_text().replace("type = drive", "type = dropbox\nroot_namespace = 12345"))
        f.run_tool()
        note = f.stored()[backup_key.NOTE]
        self.assertIn("root_namespace = 12345", note)
        self.assertNotIn("secret-token", note)
        self.assertNotIn("secret-client", note)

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

    def test_url_screening_keeps_query_names_separate_from_values(self):
        public = "https://example.test/?q=keyboard&lang=en"
        for url in (public, "https://example.test/?next=" + public):
            with self.subTest(url=url):
                self.assertFalse(backup_key.address_token(url))
                self.assertIsNone(backup_key.looks_secret(json.dumps({"help": url}), set()))
        for url in (public + "&apiKey=fixture", public + "&next=https://other.test/?token=fixture"):
            with self.subTest(url=url):
                self.assertTrue(backup_key.address_token(url))
                self.assertIsNotNone(backup_key.looks_secret(json.dumps({"help": url}), set()))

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
        self.assertIn("destination-1: FAILED:", said)
        self.assertNotIn("Traceback", said)
        self.assertIn("lsjson", (f.root / "calls").read_text())
        self.assertIn(b"password = second-key", (folder / backup_key.KEY).read_bytes())
        # No setup can be safely republished without every selected
        # destination's comparison data; keep the previously screened copy.
        self.assertEqual((folder / backup_key.SETUP).read_bytes(), previous_setup)
        self.assertEqual(json.loads(f.result.read_text())["problem"], "destination-1")


class UnitContinuations(unittest.TestCase):
    def test_comments_neither_end_nor_start_continuations(self):
        slash = chr(92)
        lines = ["[Service]", "User=nobody", "ExecStart=/bin/true " + slash,
                 "# comment", "  ; another", "User=root", "; ignored " + slash, "Group=root"]
        omitted = []
        result = backup_key.project_unit("\n".join(lines), "unit", omitted)
        self.assertEqual(result, "[Service]\nUser=nobody\nGroup=root\n")
        self.assertEqual(omitted, [f"unit line {i}" for i in range(3, 8)])


if __name__ == "__main__":
    unittest.main()
