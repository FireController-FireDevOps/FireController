import ast
from contextlib import contextmanager, nullcontext
from pathlib import Path
import re
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import MagicMock, Mock


class DeployCiSeamTest(unittest.TestCase):
    def test_older_ci_fallback_cannot_start_a_non_skip_rollout(self):
        path = Path(__file__).with_name("deploy.py")
        names = {"run_pinned", "require_forward_ci_fallback"}
        functions = [node for node in ast.parse(path.read_text()).body
                     if isinstance(node, ast.FunctionDef) and node.name in names]
        live_source, selected, requested = "a" * 40, "b" * 40, "c" * 40
        for live, relation in ((None, None), ("unverified", None), (live_source, 1), (live_source, 128)):
            with self.subTest(live=live, relation=relation):
                with TemporaryDirectory() as directory:
                    class Scratch:
                        def __enter__(self):
                            return directory

                        def __exit__(self, *_):
                            return False

                    ancestor = Mock(return_value=SimpleNamespace(returncode=relation))
                    run, phase, queue = Mock(), Mock(), Mock()
                    scope = dict(
                        may_skip_rollout=lambda _: False,
                        develop_after_wait=lambda head: head,
                        read_live_source=Mock(return_value=live),
                        already_live=lambda *_: False,
                        tempfile=SimpleNamespace(TemporaryDirectory=lambda **_: Scratch(), gettempdir=lambda: "/tmp"),
                        Path=Path, REPO=Path(directory), re=__import__("re"),
                        subprocess=SimpleNamespace(run=ancestor, DEVNULL=None),
                        local_machine_lock=lambda: SimpleNamespace(held=lambda _: nullcontext()),
                        require_develop_ci=lambda _: selected,
                        run=run, run_phase=phase,
                    )
                    exec(compile(ast.Module(body=functions, type_ignores=[]), str(path), "exec"), scope)
                    with self.assertRaisesRegex(SystemExit, "refusing CI fallback"):
                        scope["run_pinned"](SimpleNamespace(dry_run=False), requested, [], queue)
                    run.assert_not_called()
                    phase.assert_not_called()
                    queue.assert_not_called()
                    if relation is None:
                        ancestor.assert_not_called()
                    else:
                        self.assertEqual(ancestor.call_args.args[0][-2:], [live_source, selected])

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
                    tempfile=SimpleNamespace(TemporaryDirectory=TemporaryDirectory, gettempdir=lambda: "/tmp"),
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


    def test_only_unmodified_rollout_can_use_already_live_source_proof(self):
        path = Path(__file__).with_name("deploy.py")
        names = {"may_skip_rollout", "run_pinned"}
        functions = [node for node in ast.parse(path.read_text()).body
                     if isinstance(node, ast.FunctionDef) and node.name in names]
        code = compile(ast.Module(body=functions, type_ignores=[]), str(path), "exec")
        source = "a" * 40
        for recover, confirm, managed, page_picture_mode in (
                (False, False, False, None), (True, False, False, None), (False, True, False, None),
                (True, True, False, None), (False, False, True, None),
                (False, False, False, "enable"), (False, False, False, "disable")):
            with self.subTest(recover=recover, confirm=confirm, managed=managed, page_picture_mode=page_picture_mode):
                verify = Mock(side_effect=SystemExit("required CI pending or missing"))
                read_live = Mock(return_value=source)
                run, phase, ensure_queued = Mock(), Mock(), Mock()
                temporary = Mock(return_value=nullcontext("/mock-work"))
                scope = dict(
                    develop_after_wait=lambda head: head,
                    read_live_source=read_live,
                    already_live=lambda candidate, live: candidate == live,
                    postflight_complete=lambda options, live: True,
                    tempfile=SimpleNamespace(TemporaryDirectory=temporary, gettempdir=lambda: "/tmp"),
                    Path=MagicMock(),
                    local_machine_lock=lambda: SimpleNamespace(held=lambda _: nullcontext()),
                    require_develop_ci=verify,
                    run=run,
                    run_phase=phase,
                )
                exec(code, scope)
                options = SimpleNamespace(
                    dry_run=False, recover_crashloop=recover, confirm_prior_outcome=confirm,
                    managed_coderabbit_cli=managed, retention_mode=None, backup_max_bytes=None,
                    remote_mcp_mode=None, page_picture_mode=page_picture_mode, instance_health_mode=None, merge_gate_mode=None,
                    tmp_size_limit=None, detach_coderabbit_mount=None,
                )
                if recover or confirm or managed or page_picture_mode is not None:
                    with self.assertRaisesRegex(SystemExit, "pending or missing"):
                        scope["run_pinned"](options, source, [], ensure_queued)
                    read_live.assert_not_called()
                    verify.assert_called_once_with(source)
                    ensure_queued.assert_not_called()
                else:
                    self.assertEqual(scope["run_pinned"](options, source, [], ensure_queued), 0)
                    read_live.assert_called_once_with(options)
                    verify.assert_not_called()
                    ensure_queued.assert_called_once_with()
                    temporary.assert_not_called()
                run.assert_not_called()
                phase.assert_not_called()


    def test_already_live_selection_checks_receipts_and_recovers_outside_lock(self):
        path = Path(__file__).with_name("deploy.py")
        fn = next(node for node in ast.parse(path.read_text()).body
                  if isinstance(node, ast.FunctionDef) and node.name == "run_pinned")
        code = compile(ast.Module(body=[fn], type_ignores=[]), str(path), "exec")
        proposed, live = "a" * 40, "b" * 40
        for ci_selects_live in (False, True):
            for complete in (False, True):
                with self.subTest(ci_selects_live=ci_selects_live, complete=complete):
                    lock_held = False
                    options = SimpleNamespace(dry_run=False)
                    queued = Mock()
                    args = []

                    @contextmanager
                    def held(_):
                        nonlocal lock_held
                        lock_held = True
                        try:
                            yield
                        finally:
                            lock_held = False

                    def receipt(settings, source):
                        self.assertTrue(lock_held)
                        self.assertIs(settings, options)
                        self.assertEqual(source, live)
                        return complete

                    def recover(settings, source, argv, enqueue):
                        self.assertFalse(lock_held)
                        self.assertIs(settings, options)
                        self.assertEqual(source, live)
                        self.assertIs(argv, args)
                        self.assertIs(enqueue, queued)
                        return 29

                    verify = Mock(return_value=live)
                    deploy_worktree, deploy_phase = Mock(), Mock()
                    inspect_receipts, postflight = Mock(side_effect=receipt), Mock(side_effect=recover)
                    scope = dict(
                        may_skip_rollout=lambda _: True,
                        develop_after_wait=Mock(side_effect=[proposed, proposed if ci_selects_live else live]),
                        read_live_source=lambda _: live,
                        already_live=lambda candidate, running: candidate == running,
                        tempfile=SimpleNamespace(TemporaryDirectory=lambda **_: nullcontext("/mock-work"), gettempdir=lambda: "/tmp"),
                        Path=MagicMock(),
                        local_machine_lock=lambda: SimpleNamespace(held=held),
                        require_develop_ci=verify,
                        postflight_complete=inspect_receipts,
                        run_postflight=postflight,
                        run=deploy_worktree,
                        run_phase=deploy_phase,
                    )
                    exec(code, scope)
                    self.assertEqual(scope["run_pinned"](options, proposed, args, queued), 0 if complete else 29)
                    inspect_receipts.assert_called_once_with(options, live)
                    queued.assert_called_once_with()
                    if ci_selects_live:
                        verify.assert_called_once_with(proposed)
                    else:
                        verify.assert_not_called()
                    if complete:
                        postflight.assert_not_called()
                    else:
                        postflight.assert_called_once_with(options, live, args, queued)
                    deploy_worktree.assert_not_called()
                    deploy_phase.assert_not_called()


class GoSDKLookupTest(unittest.TestCase):
    def test_prefers_explicit_path_then_PATH_then_supports_both_sdk_layouts(self):
        path = Path(__file__).with_name("deploy.py")
        fn = next(node for node in ast.parse(path.read_text()).body
                  if isinstance(node, ast.FunctionDef) and node.name == "find_go")
        code = compile(ast.Module(body=[fn], type_ignores=[]), str(path), "exec")
        with TemporaryDirectory() as work:
            home = Path(work)
            direct = home / "sdk/go1.27.0/bin/go"
            nested = home / "sdk/go1.26.0/go/bin/go"
            nested_same_version = home / "sdk/go1.27.0/go/bin/go"
            for binary in (direct, nested):
                binary.parent.mkdir(parents=True)
                binary.touch()
            which = Mock(return_value="/synthetic/path/go")
            home_path = Mock(return_value=home)
            scope = dict(shutil=SimpleNamespace(which=which), Path=SimpleNamespace(home=home_path), re=re)
            exec(code, scope)
            find_go = scope["find_go"]

            self.assertEqual(find_go({"go": "/synthetic/explicit/go"}), "/synthetic/explicit/go")
            which.assert_not_called()
            self.assertEqual(find_go(), "/synthetic/path/go")
            which.assert_called_once_with("go")
            home_path.assert_not_called()
            which.return_value = None
            self.assertEqual(find_go(), str(direct))
            nested_same_version.parent.mkdir(parents=True)
            nested_same_version.touch()
            self.assertEqual(find_go(), str(nested_same_version))
            direct.unlink()
            nested_same_version.unlink()
            self.assertEqual(find_go(), str(nested))


if __name__ == "__main__":
    unittest.main()
