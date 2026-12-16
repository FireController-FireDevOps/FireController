import hashlib
import json
from pathlib import Path
import tempfile
import sys
from unittest.mock import Mock, patch
from types import SimpleNamespace
import contextlib
import io
import unittest
import prepare_rehearsal as prepare
from artifact_retention import Refuse

class PreparerCleanupTests(unittest.TestCase):
    def fixture(self,root):
        policy={name:('/synthetic/'+name) for name in prepare.FIELDS}
        policy['source_lease_uid']=policy['source_owner_uid']=0
        config = dict(mode='bounded', source='/synthetic/source', runner='/synthetic/runner',
                      source_sha256='a'*64, runner_sha256='b'*64,
                      revision='c'*40, operation='rehearsal')
        hashes={}
        for name in prepare.FAILED_HELPERS:
            body=(Path(prepare.__file__).parent/name).read_bytes();(root/name).write_bytes(body);hashes[name]=hashlib.sha256(body).hexdigest()
        (root/'manifest.json').write_text(json.dumps({'sha256':hashes}))
        return config,policy,hashes
    def execute_generated(self, text):
        execute = Mock(return_value={"state": "fixture"})
        with (patch.dict(sys.modules, {"bounded_rehearsal": SimpleNamespace(execute=execute)}),
              patch.object(sys, "path", list(sys.path)), contextlib.redirect_stdout(io.StringIO())):
            exec(compile(text, "rehearse.py", "exec"), {"__name__": "__main__"})
        execute.assert_called_once()
        return execute.call_args.kwargs

    def test_default_has_no_observation_or_cleanup_opt_in(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp);c,p,_=self.fixture(root)
            options = self.execute_generated(prepare.render(c,p,root))
            self.assertFalse(options.get("observe_supervised_failure", False))
            self.assertFalse(options.get("discard_failed_equivalent", False))

    def test_explicit_true_with_complete_hashed_package_enables_both(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp);c,p,_=self.fixture(root);c['failed_equivalent_cleanup']=True
            options = self.execute_generated(prepare.render(c,p,root))
            self.assertIs(options["observe_supervised_failure"], True)
            self.assertIs(options["discard_failed_equivalent"], True)

    def test_missing_or_changed_dependency_refuses(self):
        for change in ('missing','changed'):
            with self.subTest(change=change),tempfile.TemporaryDirectory() as tmp:
                root=Path(tmp);c,p,h=self.fixture(root);c['failed_equivalent_cleanup']=True
                if change=='missing':del h['supervised_equivalent.py'];(root/'manifest.json').write_text(json.dumps({'sha256':h}))
                else:(root/'supervised_equivalent.py').write_text('# changed')
                with self.assertRaises(Refuse):prepare.render(c,p,root)
    def test_truthy_nonboolean_refused(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp);c,p,_=self.fixture(root);c['failed_equivalent_cleanup']=1
            with self.assertRaises(Refuse):prepare.render(c,p,root)
