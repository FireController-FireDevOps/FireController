import json
import subprocess
from textwrap import dedent
from pathlib import Path
import tempfile
import sys
from unittest.mock import Mock, patch
from types import SimpleNamespace
import contextlib
import io
import unittest
import prepare_rehearsal as prepare
from rehearsal_storage_test_fixture import supply_scoped_policy
import artifact_retention
from artifact_retention import Refuse

class PreparerCleanupTests(unittest.TestCase):
    def fixture(self,root):
        policy={name:('/synthetic/'+name) for name in prepare.FIELDS}
        policy['source_lease_uid']=policy['source_owner_uid']=0
        config = dict(mode='bounded', source='/synthetic/source', runner='/synthetic/runner',
                      source_sha256='a'*64, runner_sha256='b'*64,
                      revision='c'*40, operation='rehearsal')
        hashes = supply_scoped_policy(root, policy, config['runner_sha256'])
        return config,policy,hashes
    def execute_generated(self, text):
        execute = Mock(return_value={"state": "fixture"})
        with (patch.dict(sys.modules, {"bounded_rehearsal": SimpleNamespace(execute=execute)}),
              patch.object(artifact_retention, "require_entrypoint_report"),
              patch.object(sys, "path", list(sys.path)), contextlib.redirect_stdout(io.StringIO())):
            exec(compile(text, "rehearse.py", "exec"), {"__name__": "__main__"})
        execute.assert_called_once()
        return execute.call_args.kwargs

    def test_noncanonical_bound_paths_are_not_rendered(self):
        for field in ('root', 'budget_lease', 'source_lease', 'lease', 'source', 'runner',
                      'storage_policy.launcher', 'storage_policy.protected_root'):
            with self.subTest(field=field), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp).resolve()
                cfg, policy, _ = self.fixture(root)
                if field.startswith('storage_policy.'):
                    target, name = policy['storage_policy'], field.split('.')[1]
                else:
                    target, name = (cfg if field in ('source','runner') else policy), field
                original = Path(target[name])
                target[name] = str(original.parent / 'unused' / '..' / original.name)
                with self.assertRaisesRegex(Refuse, 'canonical bounded rehearsal path required'):
                    prepare.render(cfg, policy, root)

    def test_default_has_no_observation_or_cleanup_opt_in(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp).resolve();c,p,_=self.fixture(root)
            options = self.execute_generated(prepare.render(c,p,root))
            self.assertFalse(options.get("observe_supervised_failure", False))
            self.assertIs(options.get("discard_failed_equivalent", False), False)

    def test_disabled_cleanup_imports_only_the_complete_hashed_helper_package(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            config, policy, hashes = self.fixture(root)
            expected = prepare.SCOPED_HELPERS | prepare.FAILED_HELPERS
            self.assertEqual(set(hashes), expected)
            probe = dedent("""
                import importlib, json, sys
                from pathlib import Path
                root = Path(sys.argv[1]).resolve()
                sys.path.insert(0, str(root))
                owner = importlib.import_module("bounded_rehearsal")
                assert Path(owner.__file__).resolve() == root / "bounded_rehearsal.py"
                called = []
                def record(*args, **kwargs):
                    called.append(kwargs)
                    return {"state": "fixture"}
                owner.execute = record
                exec(compile(sys.stdin.read(), "generated_rehearsal.py", "exec"), {"__name__": "__main__"})
                assert len(called) == 1
                assert not called[0].get("observe_supervised_failure", False)
                assert not called[0].get("discard_failed_equivalent", False)
                for filename in json.loads(sys.argv[2]):
                    module = importlib.import_module(Path(filename).stem)
                    assert Path(module.__file__).resolve() == root / filename
            """)
            result = subprocess.run(
                [sys.executable, "-I", "-B", "-c", probe, str(root), json.dumps(sorted(expected))],
                input=prepare.render(config, policy, root), text=True, cwd=root,
                capture_output=True, timeout=10, check=False,
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            (root / "supervised_failure.py").unlink()
            with self.assertRaisesRegex(Refuse, "unsafe failed-cleanup helper"):
                prepare.render(config, policy, root)

    def test_explicit_true_with_complete_hashed_package_enables_both(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp).resolve();c,p,_=self.fixture(root);c['failed_equivalent_cleanup']=True
            options = self.execute_generated(prepare.render(c,p,root))
            self.assertIs(options["observe_supervised_failure"], True)
            self.assertIs(options["discard_failed_equivalent"], True)

    def test_missing_or_changed_dependency_refuses(self):
        for change,reason in (('missing','incomplete failed-cleanup helper manifest'),('changed','failed-cleanup helper hash mismatch')):
            with self.subTest(change=change),tempfile.TemporaryDirectory() as tmp:
                root=Path(tmp).resolve();c,p,h=self.fixture(root);c['failed_equivalent_cleanup']=True
                if change=='missing':del h['supervised_equivalent.py'];(root/'manifest.json').write_text(json.dumps({'sha256':h}))
                else:(root/'supervised_equivalent.py').write_text('# changed')
                with self.assertRaisesRegex(Refuse, reason):prepare.render(c,p,root)
    def test_observation_requires_supervisor_hash_even_if_helper_exists(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            config, policy, hashes = self.fixture(root)
            config['failed_equivalent_cleanup'] = True
            self.assertIs(self.execute_generated(prepare.render(config, policy, root))[
                'observe_supervised_failure'], True)
            del hashes['supervised_failure.py']
            (root/'manifest.json').write_text(json.dumps({'sha256': hashes}))
            self.assertTrue((root/'supervised_failure.py').is_file())
            with self.assertRaisesRegex(Refuse, 'incomplete failed-cleanup helper manifest'):
                prepare.render(config, policy, root)

    def test_truthy_nonboolean_refused(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp).resolve();c,p,_=self.fixture(root);c['failed_equivalent_cleanup']=1
            with self.assertRaisesRegex(Refuse, "explicit failed cleanup boolean required"):prepare.render(c,p,root)
