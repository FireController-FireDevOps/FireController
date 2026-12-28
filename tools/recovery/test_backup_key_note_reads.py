"""Verify bounded remote note reads using a strictly local fake rclone."""
import json
import unittest

import backup_key
import test_backup_key


class BackupKeyNoteReads(unittest.TestCase):
    def setUp(self):
        f = self.fixture = test_backup_key.BackupKey()
        f.setUp()
        self.addCleanup(f.doCleanups)
        self.folder = f.cloud / "place" / backup_key.FOLDER
        self.note = self.folder / backup_key.NOTE
        self.reads = f.root / "note-reads"
        fake = f.root / "rclone"
        script = fake.read_text().replace(
            'elif command == "cat": sys.stdout.buffer.write(at(args[0]).read_bytes())',
            '''elif command == "cat":
    if args[0].endswith("/HOW-TO-RESTORE.txt"):
        with open(root.parent / "note-reads", "a") as log:
            log.write(json.dumps(args[1:]) + "\\n")
        if (root.parent / "note-down").exists():
            sys.exit("secret-token refused")
    with at(args[0]).open("rb") as src:
        if len(args) == 3 and args[1] == "--head":
            sys.stdout.buffer.write(src.read(int(args[2])))
        elif len(args) == 1:
            sys.stdout.buffer.write(src.read())
        else:
            sys.exit(2)''')
        self.assertNotEqual(script, fake.read_text())
        fake.write_text(script)
        f.run_tool()
        self.reads.unlink()

    def limit(self):
        return ["--head", str(backup_key.MAX_NOTE_BYTES + 1)]

    def read_args(self):
        return [json.loads(line) for line in self.reads.read_text().splitlines()]

    def test_oversized_valid_note_rejected_before_any_remote_write(self):
        f = self.fixture
        initial = self.note.read_bytes()
        padded = initial + b"x" * (2 * backup_key.MAX_NOTE_BYTES - len(initial))
        self.note.write_bytes(padded)
        before = {p.name: p.read_bytes() for p in self.folder.iterdir()}
        f.key("second-key")
        (f.root / "calls").unlink()
        f.run_tool("--only", str(f.root / "offsite.json"), code=1)
        self.assertEqual(self.read_args(), [self.limit()])
        self.assertNotIn("copyto", (f.root / "calls").read_text())
        self.assertEqual({p.name: p.read_bytes() for p in self.folder.iterdir()}, before)

    def test_exact_limit_valid_note_and_bounded_readback(self):
        initial = self.note.read_bytes()
        self.note.write_bytes(initial + b"x" * (backup_key.MAX_NOTE_BYTES - len(initial)))
        self.fixture.run_tool("--only", str(self.fixture.root / "offsite.json"))
        self.assertEqual(self.note.read_bytes(), initial)
        self.assertEqual(self.read_args(), [self.limit(), self.limit()])

    def test_generated_oversized_note_fails_before_publication(self):
        f = self.fixture
        config = json.loads((f.root / "offsite.json").read_text())
        settings = backup_key.sections(f.conf.read_text())
        base, key, note = backup_key.documents(config, settings)
        oversized = note + "x" * (backup_key.MAX_NOTE_BYTES + 1 - len(note.encode()))
        with self.assertRaisesRegex(backup_key.Failed, "generated recovery note exceeds"):
            backup_key.shared_note(None, oversized, config, settings, base, key)

    def test_remote_note_read_failure_does_not_mutate_remote(self):
        f = self.fixture
        before = {p.name: p.read_bytes() for p in self.folder.iterdir()}
        (f.root / "note-down").touch()
        f.key("second-key")
        (f.root / "calls").unlink()
        said = f.run_tool("--only", str(f.root / "offsite.json"), code=1)
        self.assertIn("rclone cat failed", said)
        self.assertNotIn("copyto", (f.root / "calls").read_text())
        self.assertEqual({p.name: p.read_bytes() for p in self.folder.iterdir()}, before)
        self.assertTrue(self.read_args())
        self.assertTrue(all(args == self.limit() for args in self.read_args()))


if __name__ == "__main__":
    unittest.main()
