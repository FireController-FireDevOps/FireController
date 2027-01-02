"""Pure path-building tests for the trial's opaque project addresses."""
import json
import unittest
from unittest.mock import Mock

import trial_start


class TrialProjectPathsTest(unittest.TestCase):
    def test_project_segment_preserves_normal_and_retained_unicode_ids(self):
        self.assertEqual(trial_start.project_segment("project_1"), "project_1")
        self.assertEqual(trial_start.project_segment("café"), "caf%C3%A9")

    def test_project_reads_encode_the_path_but_keep_original_queue_keys(self):
        reader = Mock()
        project = "café"

        def get(path):
            if path == "/":
                return b'<script src="/assets/main.js"></script>'
            if path == "/api/v1/instance":
                return b'{"instance_id":"instance_1"}'
            if path == "/api/v1/projects":
                return json.dumps({"items": [{"id": project}], "has_more": False}).encode()
            return b'{}'

        reader.get.side_effect = get
        self.assertEqual(trial_start.use(reader, "instance_1"), {project: []})
        paths = [call.args[0] for call in reader.get.call_args_list]
        self.assertIn("/api/v1/projects/caf%C3%A9", paths)
        self.assertIn("/api/v1/projects/caf%C3%A9/reviews/queue", paths)

    def test_browser_pages_encode_the_path_but_keep_original_binding(self):
        project = "café"
        binding = {"projectID": project}
        pages = trial_start.pages_to_open({project: [7]}, {project: {"binding": binding}})
        self.assertEqual(pages[0], {"path": "/projects/caf%C3%A9", "binding": binding})
        self.assertEqual(pages[-1], {"path": "/projects/caf%C3%A9/reviews/pulls/7", "binding": binding})
        self.assertTrue(all(page["binding"]["projectID"] == project for page in pages))


if __name__ == "__main__":
    unittest.main()
