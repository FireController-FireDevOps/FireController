"""Inert checks for executable-mount qualification, without a launcher."""
from pathlib import Path
import unittest

import rehearsal_storage as storage


class RehearsalMountAdmissionTests(unittest.TestCase):
    def test_noexec_refused_only_for_launch(self):
        root = Path("/fixture/rehearsal")
        plain = f"71 22 8:12 / {root} rw,nodev,nosuid - ext4 /dev/fixture rw"
        restricted = plain.replace("rw,nodev,nosuid", "rw,nodev,nosuid,noexec")

        def topology(line, **options):
            return storage.require_topology(storage.parse_mounts([line]), root, 71,
                                            (8, 12), (8, 11), **options)

        self.assertEqual(topology(restricted).id, 71)
        with self.assertRaisesRegex(storage.StorageRefusal, "executable rehearsal mount"):
            topology(restricted, require_exec=True)
        self.assertEqual(topology(plain, require_exec=True).id, 71)
