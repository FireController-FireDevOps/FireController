"""Offline tests for durable helper/controller identity across a guarded recovery."""
import json
import os
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

import deploy_host as host
import helper_generation as generations


class PendingRecoveryHandoffTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name)
        self.selector = root / "selector.json"
        self.releases = root / "releases"
        self.phase = root / "phase"
        self.phase.touch()
        self.a, self.b, self.c = [self.make_generation(letter) for letter in "abc"]
        self.ia, self.ib, self.ic = ["localhost/example@sha256:" + letter * 64 for letter in "def"]
        generations.write_record(self.selector, self.a, access_from=self.phase)
        self.begin(self.a, self.ia, self.b, self.ib)

    def make_generation(self, letter):
        source = letter * 40
        binary = self.releases / source / "fcd"
        binary.parent.mkdir(parents=True)
        binary.write_text(f"synthetic helper {letter}")
        binary.chmod(0o555)
        return {"source": source, "sha256": generations.sha256(binary)}

    def begin(self, prior, old_image, next_generation, image, **options):
        return host._begin_helper_rollout_locked(
            self.selector, self.releases, prior["source"], old_image,
            next_generation["source"], next_generation["sha256"], image, **options)

    def settle(self, observed, image, *, recover=False, ready=True):
        live = {"spec": {"template": {
            "metadata": {"annotations": {"firecontroller.dev/source-commit": observed["source"]}},
            "spec": {"containers": [{"name": "controller", "image": image}]}}}}
        problem = None if ready else host.DeployError("not ready")
        with patch.object(host, "fence_deployment", return_value=live) as fence, \
                patch.object(host, "verify", side_effect=problem) as verify, \
                patch.object(host, "prior_still_serving", return_value=False), \
                patch.object(host, "resume_admission") as resume, \
                patch.object(host, "SETTLE_READY_SECONDS", 0), patch.object(host, "log"):
            self.calls = fence, verify, resume
            return host._settle_pending_rollout_locked(self.selector, self.releases, recover)

    def record(self):
        return generations.read_record(self.selector)

    def replace_crashloop(self):
        original = self.record()
        self.assertEqual(self.settle(self.b, self.ib, recover=True), "crashloop")
        self.calls[1].assert_not_called()
        self.calls[2].assert_not_called()
        self.assertEqual(self.record(), original)
        self.begin(self.b, self.ib, self.c, self.ic, recover_crashloop=True)
        self.assertEqual(self.record(), generations.make_record(self.a, pending={
            "candidate": self.c, "image": self.ic, "old_image": self.ib,
            "prior_controller": self.b,
        }))

    def test_nothing_pending_touches_nothing(self):
        generations.write_record(self.selector, self.a)
        self.assertIsNone(self.settle(self.a, self.ia))
        self.calls[0].assert_not_called()

    def test_live_controller_decides_the_outcome(self):
        for observed, image, outcome, expected in (
                (self.a, self.ia, "prior", generations.make_record(self.a)),
                (self.b, self.ib, "candidate", generations.make_record(self.b, self.a))):
            with self.subTest(outcome=outcome):
                generations.write_record(self.selector, self.a)
                self.begin(self.a, self.ia, self.b, self.ib)
                self.assertEqual(self.settle(observed, image), outcome)
                self.calls[1].assert_called_once_with(observed["source"], image)
                self.calls[2].assert_called_once_with()
                self.assertEqual(self.record(), expected)
                # A newer release then starts from whichever one settled; the
                # interrupted release's build is never needed again.
                self.begin(observed, image, self.c, self.ic)
                self.assertEqual(self.record()["pending"]["candidate"], self.c)
                self.assertEqual(self.settle(self.c, self.ic), "candidate")
                self.assertEqual(self.record()["current"], self.c)

    def test_unready_or_unknown_controller_keeps_the_hold(self):
        original = self.record()
        for observed, image in ((self.a, self.ia), (self.b, self.ib)):
            with self.assertRaisesRegex(host.DeployError, "--recover-crashloop"):
                self.settle(observed, image, ready=False)
            self.calls[2].assert_not_called()
        for recover in (False, True):
            with self.assertRaisesRegex(host.DeployError, "neither release"):
                self.settle(self.c, self.ic, recover=recover)
        # Until then no newer release can replace the record.
        with self.assertRaises(host.DeployError):
            self.begin(self.b, self.ib, self.c, self.ic)
        self.assertEqual(self.record(), original)

    def test_crashloop_replacement_settles_to_whichever_release_is_live(self):
        for observed, image, outcome in ((self.b, self.ib, "prior"), (self.c, self.ic, "candidate")):
            with self.subTest(outcome=outcome):
                generations.write_record(self.selector, self.a)
                self.begin(self.a, self.ia, self.b, self.ib)
                self.replace_crashloop()
                self.assertEqual(self.settle(observed, image), outcome)
                self.assertEqual(self.record(), generations.make_record(observed, self.a))

    def test_only_an_undelivered_release_gets_its_catalog_switch_undone(self):
        for observed, image, text in ((self.a, self.ia, "old"), (self.b, self.ib, "new")):
            with self.subTest(text=text):
                catalog = self.selector.with_name("catalog.json")
                staged = self.selector.with_name("catalog.json.next")
                catalog.write_text("old")
                staged.write_text("new")
                generations.write_record(self.selector, self.a)
                self.begin(self.a, self.ia, self.b, self.ib, catalog=host.catalog_switch_intent(catalog, staged))
                host.prepare_review_catalog(catalog, staged)
                os.replace(staged, catalog)
                self.settle(observed, image)
                self.assertEqual(catalog.read_text(), text)
                self.assertEqual(staged.exists(), text == "old")

    def test_a_retry_with_another_catalog_keeps_the_one_the_running_release_loaded(self):
        # B switched the catalog and failed. The retry brings a third catalog,
        # either after A was confirmed live or to replace a crash-looping B.
        catalog = self.selector.with_name("catalog.json")
        staged, previous = (catalog.with_name(catalog.name + suffix) for suffix in (".next", ".previous"))

        def switch(prior, old_image, candidate, image, **options):
            intent = host.catalog_switch_intent(catalog, staged)
            host.prepare_review_catalog(catalog, staged)
            self.begin(prior, old_image, candidate, image, catalog=intent, **options)
            os.replace(staged, catalog)

        for recover, running, image, loaded in ((False, self.a, self.ia, "first"), (True, self.b, self.ib, "second")):
            with self.subTest(recover=recover):
                catalog.write_text("first")
                staged.write_text("second")
                generations.write_record(self.selector, self.a)
                switch(self.a, self.ia, self.b, self.ib)
                staged.write_text("third")
                self.settle(running, image, recover=recover)
                self.assertEqual((catalog.read_text(), staged.read_text()), (loaded, "third"))
                switch(running, image, self.c, self.ic, recover_crashloop=recover)
                self.assertEqual((catalog.read_text(), previous.read_text()), ("third", loaded))
                self.settle(running, image)
                self.assertEqual((catalog.read_text(), staged.read_text()), (loaded, "third"))

    def test_failed_rollout_settles_before_it_reports(self):
        with patch.object(host, "HELPER_SELECTOR", self.selector), patch.object(host, "HELPER_RELEASES", self.releases), \
                patch.object(host, "log") as log:
            for problem, state in ((host.DeployError("not ready"), "held"), (None, "settled")):
                with patch.object(host, "_settle_pending_rollout_locked", side_effect=problem, return_value="prior"):
                    self.assertEqual(host._fail_rollout_locked("rollout_failed", rollback_image=self.ia), 1)
                self.assertEqual(log.call_args.kwargs["helper_state"], state)

    def test_begin_refuses_a_controller_outside_the_record(self):
        original = self.record()
        with self.assertRaisesRegex(host.DeployError, "must agree"):
            self.begin(self.b, self.ib, self.c, self.ic)
        with self.assertRaisesRegex(host.DeployError, "must agree"):
            self.begin(self.b, self.ia, self.c, self.ic, recover_crashloop=True)
        with patch.object(generations, "write_record", side_effect=OSError("synthetic write refusal")), \
                self.assertRaisesRegex(host.DeployError, "persist helper rollout hold"):
            self.begin(self.b, self.ib, self.c, self.ic, recover_crashloop=True)
        self.assertEqual(self.record(), original)

    def test_fence_moves_the_resource_version_a_late_replacement_used(self):
        answer = SimpleNamespace(stdout='{"metadata":{"resourceVersion":"8"}}')
        with patch.object(host.subprocess, "run", return_value=answer) as run:
            self.assertEqual(host.fence_deployment()["metadata"]["resourceVersion"], "8")
            host.fence_deployment()
        bodies = [json.loads(call.args[0][call.args[0].index("-p") + 1]) for call in run.call_args_list]
        self.assertNotEqual(*bodies)
        self.assertEqual(set(bodies[0]), {"metadata"})

    def test_extended_record_refuses_invalid_ambiguous_prior(self):
        common = {"candidate": self.c, "image": self.ic, "old_image": self.ib}
        for prior in (None, {"source": self.b["source"]}, self.a, {**self.c, "sha256": "0" * 64}):
            with self.subTest(prior=prior), self.assertRaises(generations.GenerationError):
                generations.make_record(self.a, pending={**common, "prior_controller": prior})
        valid = {"path": "/operator/catalog.json", "previous": None, "candidate": "0" * 64}
        generations.make_record(self.a, pending={**common, "catalog": valid})
        for change in ({"path": "catalog.json"}, {"previous": "0"}, {"candidate": None}, {"extra": 1}):
            with self.subTest(change=change), self.assertRaises(generations.GenerationError):
                generations.make_record(self.a, pending={**common, "catalog": {**valid, **change}})
