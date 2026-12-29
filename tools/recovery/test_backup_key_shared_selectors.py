"""Fake-cloud recovery note coverage for distinct selectors of one crypt remote."""
import json
import unittest
from unittest.mock import patch

import backup_key
import test_backup_key


class BackupKeySharedSelectors(unittest.TestCase):
    def setUp(self):
        f = self.fixture = test_backup_key.BackupKey()
        f.setUp()
        self.addCleanup(f.doCleanups)
        self.first = f.root / "offsite.json"
        self.second = f.root / "other" / "offsite.json"
        self.second.parent.mkdir()
        self.second.write_text(json.dumps(dict(json.loads(self.first.read_text()),
                                               remote="locked:other", max_bundle_bytes=32 << 20)))
        self.note = f.cloud / "place" / backup_key.FOLDER / backup_key.NOTE

    def batch(self, *paths):
        self.fixture.batch.write_text(json.dumps({"configs": [str(path) for path in paths]}))

    def fetches(self, note):
        # Independently read the visible fetch JSON, one object for the legacy
        # single-selector note, a list of choices for the combined note.
        start = note.index("/PRIVATE/offsite.json:", note.index("\n4. "))
        raw = note[start + len("/PRIVATE/offsite.json:"):].split("Then fetch", 1)[0]
        data = json.loads(raw)
        return data if isinstance(data, list) else [data]

    def test_batch_and_manual_only_keep_both_selector_instructions(self):
        f = self.fixture
        f.run_tool()
        _, _, expected = backup_key.documents(json.loads(self.first.read_text()),
                                               backup_key.sections(f.conf.read_text()))
        self.assertEqual(self.note.read_text(), expected)
        self.batch(self.first, self.second)
        f.run_tool()
        combined = self.note.read_bytes()
        records = self.fetches(combined.decode())
        self.assertEqual([row["remote"] for row in records], ["locked:bundles", "locked:other"])
        self.assertEqual([row["max_bundle_bytes"] for row in records], [16 << 30, 32 << 20])
        self.assertEqual(set(path.name for path in self.note.parent.iterdir()),
                         {backup_key.KEY, backup_key.NOTE, backup_key.SETUP})
        self.batch(self.second, self.first)
        f.run_tool()
        self.assertEqual(self.note.read_bytes(), combined)
        f.run_tool("--only", str(self.first))
        self.assertEqual(self.note.read_bytes(), combined)
        self.second.write_text(json.dumps(dict(json.loads(self.second.read_text()), max_bundle_bytes=64 << 20)))
        f.run_tool("--only", str(self.second))
        records = self.fetches(self.note.read_text())
        self.assertEqual([(row["remote"], row["max_bundle_bytes"]) for row in records],
                         [("locked:bundles", 16 << 30), ("locked:other", 64 << 20)])

    def test_retry_reconstructs_combined_note_without_losing_selector(self):
        failures = []
        original = backup_key.Folder.write

        def write(folder, name, body, **kwargs):
            if name == backup_key.NOTE and b"locked:other" in body and not failures:
                failures.append(True)
                raise backup_key.RetryableFailed("synthetic note write failure")
            return original(folder, name, body, **kwargs)

        with patch.object(backup_key.Folder, "write", write):
            self.assertEqual(backup_key.attempt([self.first, self.second], None, tries=2, pause=0), [])
        self.assertEqual(failures, [True])
        self.assertEqual([row["remote"] for row in self.fetches(self.note.read_text())],
                         ["locked:bundles", "locked:other"])

    def test_nonshared_remote_has_its_own_single_note(self):
        f = self.fixture
        f.conf.write_text(f.conf.read_text() +
                          "\n[separate]\ntype = crypt\nremote = cloud:another\npassword = second-fixture-key\n")
        (f.cloud / "another").mkdir()
        self.second.write_text(json.dumps(dict(json.loads(self.second.read_text()), remote="separate:other")))
        self.batch(self.first, self.second)
        f.run_tool()
        other = f.cloud / "another" / backup_key.FOLDER / backup_key.NOTE
        self.assertEqual([row["remote"] for row in self.fetches(self.note.read_text())], ["locked:bundles"])
        self.assertEqual([row["remote"] for row in self.fetches(other.read_text())], ["separate:other"])

    def test_ambiguous_shared_chain_does_not_overwrite_note_or_key(self):
        f = self.fixture
        f.run_tool()
        previous = self.note.read_bytes()
        key = self.note.with_name(backup_key.KEY)
        previous_key = key.read_bytes()
        f.conf.write_text(f.conf.read_text() + "\n[via]\ntype = alias\nremote = locked:sub\n")
        self.second.write_text(json.dumps(dict(json.loads(self.second.read_text()), remote="via:other")))
        self.assertIn("FAILED", f.run_tool("--only", str(self.second), code=1))
        self.assertEqual(self.note.read_bytes(), previous)
        self.assertEqual(key.read_bytes(), previous_key)

    def test_malformed_prior_note_is_not_copied_or_overwritten(self):
        f = self.fixture
        f.run_tool()
        prior = b"malformed private-fixture-text"
        self.note.write_bytes(prior)
        said = f.run_tool("--only", str(self.second), code=1)
        self.assertNotIn(prior.decode(), said)
        self.assertEqual(self.note.read_bytes(), prior)

    def test_prior_records_must_match_local_identity_and_known_field_shape(self):
        f = self.fixture
        f.run_tool()
        original = self.note.read_text()
        for changed in (
            original.replace('"remote": "locked:bundles"', '"remote": "unknown:bundles"'),
            original.replace('"instance_id": "instance_0123456789abcdef0123456789abcdef"', '"instance_id": "instance_1123456789abcdef0123456789abcdef"'),
            original.replace('"version": 1', '"version": true'),
            original.replace('"state_dir": "/PRIVATE/state"', '"state_dir": "/arbitrary/fixture"'),
        ):
            with self.subTest(record=changed != original):
                self.assertNotEqual(changed, original)
                self.note.write_text(changed)
                self.assertIn("FAILED", f.run_tool("--only", str(self.second), code=1))
                self.assertEqual(self.note.read_text(), changed)

    def test_merge_bounds_do_not_accept_oversized_or_excess_records(self):
        f = self.fixture
        config = json.loads(self.first.read_text())
        settings = backup_key.sections(f.conf.read_text())
        base, key, note = backup_key.documents(config, settings)
        # The parser accepts this padding as discarded historical prose. The
        # records and formatting are otherwise identical at the byte boundary.
        valid = note.encode() + b"x" * (backup_key.MAX_NOTE_BYTES - len(note.encode()))
        self.assertEqual(len(valid), backup_key.MAX_NOTE_BYTES)
        self.assertEqual(backup_key.shared_note(valid, note, config, settings, base, key), note)
        oversized = valid + b"x"
        with self.assertRaises(backup_key.Failed):
            backup_key.shared_note(oversized, note, config, settings, base, key)
        records = [backup_key.recovery_fetch(dict(config, remote="locked:selector" + str(i)))
                   for i in range(backup_key.MAX_NOTE_SELECTORS + 1)]
        prefix, _, suffix = note.partition(backup_key.NOTE_SINGLE_FETCH)
        _, end, tail = suffix.partition(backup_key.NOTE_FETCH_END)
        prior = (prefix + backup_key.NOTE_SHARED_FETCH + backup_key.indent(json.dumps(records, indent=2))
                 + "\n" + end + tail).encode()
        with self.assertRaises(backup_key.Failed):
            backup_key.shared_note(prior, note, config, settings, base, key)

    def test_fetch_requires_production_identity_before_publication(self):
        config = json.loads(self.first.read_text())
        f = self.fixture
        for bad in ("instance_1", "instance_" + "A" * 32, "instance_" + "0" * 33):
            with self.subTest(identity=bad):
                self.first.write_text(json.dumps(dict(config, instance_id=bad)))
                f.run_tool(code=1)
                self.assertFalse(self.note.parent.exists())

    def test_fetch_bytes_round_trip_single_and_shared_at_loader_boundary(self):
        f = self.fixture
        settings = backup_key.sections(f.conf.read_text())
        config = json.loads(self.first.read_text())
        # Leave room for the newline when saving the compact object.
        record = backup_key.recovery_fetch(config)
        space = (16 << 10) - 1 - len(json.dumps(record, separators=(",", ":")).encode())
        config["remote"] += "x" * space
        self.first.write_text(json.dumps(config))
        f.run_tool()
        single = self.note.read_text()
        body = single.split(backup_key.NOTE_SINGLE_FETCH)[1].split(backup_key.NOTE_FETCH_END)[0]
        self.assertEqual(len(body.rstrip("\n").encode()) + 1, 16 << 10)
        self.assertEqual(json.loads(body)["remote"], config["remote"])
        # Upgrade older notes that indented this same record past the loader limit.
        old_body = backup_key.indent(json.dumps(json.loads(body), indent=2)) + "\n"
        self.note.write_text(single.replace(body, old_body))
        f.run_tool()
        self.assertEqual(self.note.read_text(), single)
        self.batch(self.first, self.second)
        f.run_tool()
        shared = self.note.read_text()
        choices = self.fetches(shared)
        self.assertEqual({choice["remote"] for choice in choices}, {config["remote"], "locked:other"})
        for choice in choices:
            line = json.dumps(choice, separators=(",", ":"))
            self.assertIn(line, shared)
            self.assertLessEqual(len(line.encode()) + 1, 16 << 10)
        f.run_tool()
        self.assertEqual(self.note.read_text(), shared)
        config["remote"] += "x"
        self.first.write_text(json.dumps(config))
        f.key("second-key")
        before = f.stored()
        f.run_tool("--only", str(self.first), code=1)
        self.assertEqual(f.stored(), before)
        with self.assertRaises(backup_key.Failed):
            backup_key.documents(config, settings)

    def test_invalid_new_selector_does_not_poison_shared_note(self):
        f = self.fixture
        f.run_tool()
        previous = self.note.read_bytes()
        self.second.write_text(json.dumps(dict(json.loads(self.second.read_text()), remote="locked:other//path")))
        self.assertIn("FAILED", f.run_tool("--only", str(self.second), code=1))
        self.assertEqual(self.note.read_bytes(), previous)
