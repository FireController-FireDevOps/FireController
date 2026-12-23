"""Local durability checks using ordinary, already-existing publication entries."""

from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import helper_generation as generation


class ExistingPublicationDurability(unittest.TestCase):
    def test_valid_existing_names_are_synced_after_validation_without_replacement(self):
        publications = (
            (generation.lease_path, generation.ensure_generation_lease, "validate_generation_lease"),
            (generation.manager_fence_path, generation.write_manager_fence, "manager_fenced"),
        )
        for publication_path, provision, check in publications:
            with self.subTest(check=check), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                selector = root / "helper-generation.json"
                phase = root / "phase.lock"
                phase.touch()
                provision(selector, phase)
                publication = publication_path(selector)
                before = publication.stat()
                content = publication.read_bytes()
                events = []
                validate = getattr(generation, check)
                sync = generation._fsync_publication_directory

                def on_validate(*args, **kwargs):
                    result = validate(*args, **kwargs)
                    events.append(("validated", publication))
                    return result

                def on_sync(path):
                    events.append(("directory_synced", path))
                    sync(path)

                with patch.object(generation, check, side_effect=on_validate), patch.object(
                    generation, "_fsync_publication_directory", side_effect=on_sync
                ):
                    provision(selector, phase)

                self.assertEqual(events, [("validated", publication), ("directory_synced", publication)])
                after = publication.stat()
                self.assertEqual((before.st_dev, before.st_ino), (after.st_dev, after.st_ino))
                self.assertEqual(before.st_mode, after.st_mode)
                self.assertEqual(before.st_gid, after.st_gid)
                self.assertEqual(publication.read_bytes(), content)


if __name__ == "__main__":
    unittest.main()
