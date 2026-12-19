import ast
from contextlib import nullcontext
from pathlib import Path
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import Mock


class DeployCiSeamTest(unittest.TestCase):
    def test_unchanged_production_source_is_refused_before_worktree(self):
        # Load the actual orchestration function without importing any host machinery.
        path = Path(__file__).with_name("deploy.py")
        fn = next(node for node in ast.parse(path.read_text()).body
                  if isinstance(node, ast.FunctionDef) and node.name == "run_pinned")
        source = "a" * 40
        for recover, confirm in ((False, False), (True, False), (False, True), (True, True)):
            with self.subTest(recover_crashloop=recover, confirm_prior_outcome=confirm):
                verify = Mock(side_effect=SystemExit("required CI pending or missing"))
                run = Mock()
                phase = Mock()
                ensure_queued = Mock()
                scope = dict(
                    may_skip_rollout=lambda a: not (a.recover_crashloop or a.confirm_prior_outcome),
                    develop_after_wait=lambda head: head,
                    read_live_source=lambda _: None,
                    already_live=lambda *_: False,
                    tempfile=SimpleNamespace(TemporaryDirectory=TemporaryDirectory),
                    Path=Path,
                    local_machine_lock=lambda: SimpleNamespace(held=lambda _: nullcontext()),
                    require_develop_ci=verify,
                    run=run,
                    run_phase=phase,
                )
                exec(compile(ast.Module(body=[fn], type_ignores=[]), str(path), "exec"), scope)
                with self.assertRaisesRegex(SystemExit, "pending or missing"):
                    scope["run_pinned"](
                        SimpleNamespace(dry_run=False, recover_crashloop=recover, confirm_prior_outcome=confirm),
                        source, [], ensure_queued,
                    )
                verify.assert_called_once_with(source)
                run.assert_not_called()
                phase.assert_not_called()
                ensure_queued.assert_not_called()


if __name__ == "__main__":
    unittest.main()
