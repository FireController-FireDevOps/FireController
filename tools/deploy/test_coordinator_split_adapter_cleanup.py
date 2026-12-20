"""Inert proof for early content-reader setup cleanup."""
from types import SimpleNamespace
import unittest
from unittest.mock import MagicMock, patch

import coordinator_split_adapter as adapter


class ReaderSetupCleanupTests(unittest.TestCase):
    def test_early_setup_failure_runs_existing_owned_cleanup(self):
        child = MagicMock()
        error = RuntimeError("fixture setup failed")
        # Nothing is launched or signaled; the test records the owned cleanup.
        subprocess = SimpleNamespace(PIPE=object(), Popen=MagicMock(return_value=child))
        with (patch.object(adapter, "subprocess", subprocess),
              patch.object(adapter, "time", SimpleNamespace(monotonic=MagicMock(side_effect=error))),
              patch.object(adapter.owned_group, "settle") as settle,
              self.assertRaises(RuntimeError) as caught):
            adapter.read_blob(["inert-fixture"], ())
        self.assertIs(caught.exception, error)
        subprocess.Popen.assert_called_once_with(
            ['inert-fixture'], stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            start_new_session=True, pass_fds=(),
        )
        settle.assert_called_once_with(child, grace=5)
        child.stdout.close.assert_called_once()
        child.stderr.close.assert_called_once()
