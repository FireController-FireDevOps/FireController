"""Inert proof for early content-reader setup cleanup."""
from types import SimpleNamespace
import unittest
from unittest.mock import MagicMock, patch

import coordinator_split_adapter as adapter


class ReaderSetupCleanupTests(unittest.TestCase):
    def test_early_setup_failure_runs_existing_owned_cleanup(self):
        child = MagicMock()
        child.pid = 4321
        error = RuntimeError("fixture setup failed")
        # Replace the module's OS and subprocess boundaries. Nothing is launched
        # or signaled; the test only records calls to the existing cleanup.
        backend = MagicMock()

        def wait_after_termination(**_kwargs):
            backend.killpg.assert_called_once_with(child.pid, adapter.signal.SIGKILL)

        child.wait.side_effect = wait_after_termination
        subprocess = SimpleNamespace(PIPE=object(), Popen=MagicMock(return_value=child))
        with (patch.object(adapter, "subprocess", subprocess),
              patch.object(adapter, "time", SimpleNamespace(monotonic=MagicMock(side_effect=error))),
              patch.object(adapter, "os", backend),
              self.assertRaises(RuntimeError) as caught):
            adapter.read_blob(["inert-fixture"], ())
        self.assertIs(caught.exception, error)
        subprocess.Popen.assert_called_once_with(
            ['inert-fixture'], stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            start_new_session=True, pass_fds=(),
        )
        backend.killpg.assert_called_once_with(child.pid, adapter.signal.SIGKILL)
        child.wait.assert_called_once_with(timeout=5)
        child.stdout.close.assert_called_once()
        child.stderr.close.assert_called_once()
