"""Offline tests for durable helper/controller identity across a guarded recovery."""
import copy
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

    def settle(self, observed, image, *, recover=False, ready=True, rollout_id=None):
        live = {"spec": {"template": {
            "metadata": {"annotations": {"firecontroller.dev/source-commit": observed["source"]}},
            "spec": {"containers": [{"name": "controller", "image": image}]}}}}
        if rollout_id:
            live["spec"]["template"]["metadata"]["annotations"]["firecontroller.dev/rollout-id"] = rollout_id
        problem = None if ready else host.DeployError("not ready")
        with patch.object(host, "fence_deployment", return_value=live) as fence, \
                patch.object(host, "verify", side_effect=problem) as verify, \
                patch.object(host, "prior_still_serving", return_value=False), \
                patch.object(host, "resume_admission") as resume, \
                patch.object(host, "verify_pending_assets"), \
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

    def test_catalog_redeploy_requires_the_replacement_template(self):
        for marker, expected in (("1" * 32, "prior"), ("2" * 32, "candidate")):
            generations.write_record(self.selector, self.a)
            intent = {"path": str(self.phase), "candidate": "e" * 64, "previous": None}
            self.begin(self.a, self.ia, self.a, self.ia, rollout_id="2" * 32, catalog=intent)
            with patch.object(host, "restore_review_catalog") as restore:
                self.assertEqual(self.settle(self.a, self.ia, rollout_id=marker), expected)
                self.assertEqual(restore.call_count, int(expected == "prior"))

    def test_pending_replay_is_bound_to_the_selected_generation(self):
        root = self.selector.parent
        candidate, deployed = root / "candidate.json", root / "deployed.json"
        with patch.object(host, "REPLAY_DIR", root):
            for interrupted in (False, True):
                deployed.write_text("old")
                candidate.write_text("new")
                generations.write_record(self.selector, self.a)
                self.begin(self.a, self.ia, self.b, self.ib, replay_sha256=host.sha256(candidate))
                if interrupted:
                    host.keep_replay_results(root)
                else:
                    candidate.write_text("unrelated")
                    with self.assertRaisesRegex(host.DeployError, "replay results"):
                        self.settle(self.b, self.ib)
                    self.assertIsNotNone(self.record()["pending"])
                    self.assertEqual(deployed.read_text(), "old")
                    candidate.write_text("new")
                self.assertEqual(self.settle(self.b, self.ib), "candidate")
                self.assertEqual(deployed.read_text(), "new")
                self.assertFalse(candidate.exists())

    def test_recovery_preflight_cannot_destroy_the_earlier_replay(self):
        root = self.selector.parent
        candidate, deployed = root / "candidate.json", root / "deployed.json"
        with patch.object(host, "REPLAY_DIR", root):
            candidate.write_text("held")
            generations.write_record(self.selector, self.a)
            self.begin(self.a, self.ia, self.b, self.ib, replay_sha256=host.sha256(candidate))
            original = self.record()
            for attempt in ("replacement", "retry"):
                self.assertEqual(self.settle(self.b, self.ib, recover=True), "crashloop")
                # Preflight writes new results but fails before replacing the hold.
                candidate.unlink(missing_ok=True)
                candidate.write_text(attempt)
                self.assertEqual(self.record(), original)
            self.assertEqual(self.settle(self.b, self.ib), "candidate")
            self.assertEqual(deployed.read_text(), "held")
            self.assertIsNone(self.record()["pending"])

    def test_rollback_of_same_generation_restores_the_prior_catalog(self):
        generations.write_record(self.selector, self.a)
        catalog = {"path": str(self.phase), "candidate": "e" * 64, "previous": None}
        marker = "2" * 32
        self.begin(self.a, self.ia, self.a, self.ib, rollout_id=marker, catalog=catalog)
        deployment = {
            "metadata": {"annotations": {"firecontroller.dev/rollout-fence": "fence"}},
            "spec": {"template": {
                "metadata": {"annotations": {"firecontroller.dev/source-commit": self.a["source"],
                                             "firecontroller.dev/rollout-id": marker}},
                "spec": {"containers": [{"name": "controller", "image": self.ib}]}}}}
        with (patch.object(host, "fence_deployment", return_value=deployment),
              patch.object(host, "verify_when_ready", side_effect=host.DeployError("not ready")),
              patch.object(host, "prior_still_serving", return_value=True),
              patch.object(host, "return_to_prior") as rollback,
              patch.object(host, "restore_review_catalog") as restore,
              patch.object(host, "promote_pending_replay") as promote,
              patch.object(host, "resume_admission"), patch.object(host, "log")):
            self.assertEqual(host._settle_pending_rollout_locked(self.selector, self.releases), "prior")
            rollback.assert_called_once()
            restore.assert_called_once_with(catalog)
            promote.assert_not_called()
            self.assertIsNone(self.record()["pending"])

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
        self.assertEqual(run.call_count, 2)
        bodies = []
        for invocation in run.call_args_list:
            command = invocation.args[0]
            self.assertEqual(command[:-3], host.KUBECTL + ["patch", "deployment", host.DEPLOYMENT, "--type", "merge", "-p"])
            self.assertEqual(command[-2:], ["-o", "json"])
            body = json.loads(command[-3])
            self.assertEqual(set(body), {"metadata"})
            annotations = body["metadata"]["annotations"]
            self.assertEqual(set(annotations), {"firecontroller.dev/rollout-fence"})
            self.assertRegex(annotations["firecontroller.dev/rollout-fence"], r"^[0-9a-f]{32}$")
            bodies.append(body)
        self.assertNotEqual(*bodies)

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


class FencedPriorRecoveryTest(unittest.TestCase):
    def test_unready_candidate_restores_exact_still_serving_prior_before_resuming(self):
        generation_a = {"source": "a" * 40, "sha256": "a" * 64}
        generation_b = {"source": "b" * 40, "sha256": "b" * 64}
        generation_c = {"source": "c" * 40, "sha256": "c" * 64}
        old_image, new_image = ("localhost/fixture@sha256:" + letter * 64 for letter in "de")
        pending = {"candidate": generation_c, "image": new_image,
                   "old_image": old_image, "prior_controller": generation_b}
        record = {"current": generation_a, "previous": None, "pending": pending}
        selector, releases = Path("fixture-selector.json"), Path("fixture-releases")
        events = []

        def template(generation, image):
            return {"metadata": {"annotations": {"firecontroller.dev/source-commit": generation["source"]},
                                 "labels": {"app": "fixture", "pod-template-hash": "replica-hash"}},
                    "spec": {"containers": [{"name": "controller", "image": image}]}}

        live = {"metadata": {"generation": 8, "annotations": {"firecontroller.dev/rollout-fence": "this-recovery"}},
                "spec": {"template": template(generation_c, new_image),
                         "selector": {"matchLabels": {"app": "fixture"}}},
                "status": {"observedGeneration": 8}}
        prior_template = template(generation_b, old_image)
        expected_template = copy.deepcopy(prior_template)
        expected_template["metadata"]["labels"].pop("pod-template-hash", None)

        def fence():
            events.append("fence")
            return live

        def verify(source, image):
            if (source, image) == (generation_c["source"], new_image):
                events.append("reject-candidate")
                raise host.DeployError("synthetic candidate not ready")
            self.assertEqual((source, image), (generation_b["source"], old_image))
            events.append("verify-prior")

        def kubectl(*args):
            if args == ("get", "pods", "-l", "app=fixture"):
                events.append("prior-pod")
                return {"items": [{"metadata": {},
                                   "status": {"phase": "Running", "containerStatuses": [
                                       {"name": "controller", "ready": True, "imageID": old_image}]}}]}
            if args == ("get", "deployment", host.DEPLOYMENT):
                events.append("paused-observed")
                return live
            self.assertEqual(args, ("get", "replicasets", "-l", "app=fixture"))
            events.append("prior-template")
            return {"items": [{"spec": {"replicas": 1, "template": prior_template}}]}

        def mutate(command, **kwargs):
            self.assertEqual(command[:len(host.KUBECTL)], host.KUBECTL)
            self.assertEqual(command[len(host.KUBECTL):len(host.KUBECTL) + 4],
                             ["patch", "deployment", host.DEPLOYMENT, "--type"])
            self.assertTrue(kwargs["check"])
            operations = json.loads(command[command.index("-p") + 1])
            self.assertEqual(operations[0], {"op": "test", "path": "/metadata/annotations/firecontroller.dev~1rollout-fence",
                                             "value": "this-recovery"})
            operations = operations[1:]
            if len(operations) == 1:
                self.assertEqual(operations, [{"op": "add", "path": "/spec/paused", "value": True}])
                events.append("pause")
            else:
                self.assertEqual(len(operations), 2)
                self.assertEqual(operations[0], {"op": "remove", "path": "/spec/paused"})
                replacement = operations[1]
                self.assertEqual((replacement["op"], replacement["path"]),
                                 ("replace", "/spec/template"))
                self.assertEqual(replacement["value"], expected_template)
                self.assertNotIn("pod-template-hash", replacement["value"]["metadata"]["labels"])
                events.append("restore-template")
            return SimpleNamespace(returncode=0)

        def verify_helper(generation, path):
            self.assertEqual((generation, path), (generation_b, releases))
            events.append("verify-helper")

        def restore_catalog(intent):
            self.assertIsNone(intent)
            events.append("restore-catalog")
            return False

        def selected(path, generation, previous):
            self.assertEqual((path, generation, previous), (selector, generation_b, generation_a))
            events.append("select-prior")

        with patch.object(host, "_record_or_none", return_value=record), \
                patch.object(host, "fence_deployment", side_effect=fence), \
                patch.object(host, "verify_when_ready", side_effect=verify), \
                patch.object(host, "kubectl_json", side_effect=kubectl), \
                patch.object(host.subprocess, "run", side_effect=mutate), \
                patch.object(host.helper_generation, "verify_generation", side_effect=verify_helper), \
                patch.object(host, "restore_review_catalog", side_effect=restore_catalog), \
                patch.object(host, "resume_admission", side_effect=lambda: events.append("resume")), \
                patch.object(host.helper_generation, "write_record", side_effect=selected), \
                patch.object(host, "log"):
            self.assertEqual(host._settle_pending_rollout_locked(selector, releases), "prior")
        self.assertEqual(events, ["fence", "reject-candidate", "prior-pod", "pause",
                                  "paused-observed", "prior-pod", "prior-template", "restore-template",
                                  "verify-prior", "verify-helper", "restore-catalog", "resume", "select-prior"])


class PendingAssetOrderingTests(unittest.TestCase):
    def set_record(self, assets=True):
        current = {"source": "a" * 40, "sha256": "b" * 64}
        candidate = {"source": "c" * 40, "sha256": "d" * 64}
        pending = {
            "candidate": candidate,
            "image": "localhost/example@sha256:" + "e" * 64,
            "old_image": "localhost/example@sha256:" + "f" * 64,
        }
        if assets:
            pending["assets_sha256"] = "1" * 64
        record = generations.make_record(current, pending=pending)
        live = {"spec": {"template": {
            "metadata": {"annotations": {"firecontroller.dev/source-commit": candidate["source"]}},
            "spec": {"containers": [{"name": "controller", "image": pending["image"]}]}}}}
        return record, live

    def test_candidate_assets_are_verified_before_promoting_or_clearing(self):
        record, live = self.set_record()
        binding = Path("retained-binding.json")
        events = []
        with (patch.object(host, "_record_or_none", return_value=record),
              patch.object(host, "fence_deployment", return_value=live),
              patch.object(host, "verify_when_ready", side_effect=lambda *_: events.append("ready")),
              patch.object(generations, "verify_generation"),
              patch.object(host, "_matching_pending_assets", return_value=binding),
              patch.object(host, "verify_assets", side_effect=lambda *_: events.append("assets") or {}) as verify,
              patch.object(host, "promote_pending_replay", side_effect=lambda *_: events.append("replay")),
              patch.object(host, "resume_admission", side_effect=lambda: events.append("resume")),
              patch.object(generations, "write_record", side_effect=lambda *_: events.append("select")),
              patch.object(host, "log")):
            self.assertEqual(host._settle_pending_rollout_locked(Path("selector"), Path("releases")), "candidate")
        verify.assert_called_once_with(binding, record["pending"]["candidate"]["source"])
        self.assertEqual(events, ["ready", "assets", "replay", "resume", "select"])

    def test_missing_retained_asset_binding_keeps_candidate_hold(self):
        record, live = self.set_record(assets=False)
        with (patch.object(host, "_record_or_none", return_value=record),
              patch.object(host, "fence_deployment", return_value=live),
              patch.object(host, "verify_when_ready"),
              patch.object(generations, "verify_generation"),
              patch.object(host, "verify_assets") as verify,
              patch.object(host, "promote_pending_replay") as promote,
              patch.object(host, "resume_admission") as resume,
              patch.object(generations, "write_record") as select):
            with self.assertRaisesRegex(host.DeployError, "retained browser asset binding"):
                host._settle_pending_rollout_locked(Path("selector"), Path("releases"))
        for action in (verify, promote, resume, select):
            action.assert_not_called()

    def test_asset_binding_receipt_precedes_the_hold(self):
        record, _ = self.set_record()
        candidate = record["pending"]["candidate"]
        binding = Path("ordinary-assets.json")
        events = []
        with (patch.object(host, "_record_or_none", return_value=generations.make_record(record["current"])),
              patch.object(generations, "verify_generation"),
              patch.object(host, "retain_candidate_assets",
                           side_effect=lambda path: events.append(("retain", path)) or "1" * 64),
              patch.object(generations, "write_record",
                           side_effect=lambda *_, **kw: events.append(("hold", kw["pending"])))):
            host._begin_helper_rollout_locked(
                Path("selector"), Path("releases"), record["current"]["source"],
                record["pending"]["old_image"], candidate["source"], candidate["sha256"],
                record["pending"]["image"], asset_binding=binding)
        self.assertEqual(events[0], ("retain", binding))
        self.assertEqual(events[1][0], "hold")
        self.assertEqual(events[1][1]["assets_sha256"], "1" * 64)

    def test_retained_asset_binding_copies_the_ordinary_input(self):
        root = Path("replay")
        binding = Path("ordinary-assets.json")
        data = b'{"source":"example"}'
        digest = host.hashlib.sha256(data).hexdigest()
        with (patch.object(host, "REPLAY_DIR", root),
              patch.object(Path, "read_bytes", return_value=data) as read,
              patch.object(Path, "mkdir"),
              patch.object(host, "_atomic_replace") as copy,
              patch.object(host, "sha256", return_value=digest),
              patch.object(host, "_fsync_path") as sync):
            self.assertEqual(host.retain_candidate_assets(binding), digest)
        read.assert_called_once_with()
        self.assertEqual(copy.call_args.args[:3], (root / "candidate-assets.json", data.decode("utf-8"), 0o600))
        sync.assert_called_once_with(root.parent, directory=True)

    def test_retained_candidate_binding_is_held_before_reuse(self):
        root = Path("replay")
        candidate = root / "candidate-assets.json"
        digest = "1" * 64
        events = []
        with (patch.object(host, "REPLAY_DIR", root),
              patch.object(Path, "is_file", return_value=True),
              patch.object(Path, "is_symlink", return_value=False),
              patch.object(host, "sha256", return_value=digest) as hashed):
            self.assertEqual(host._matching_pending_assets({"assets_sha256": digest}), candidate)
        hashed.assert_called_once_with(candidate)
        with (patch.object(host, "REPLAY_DIR", root),
              patch.object(host, "_matching_pending_assets", return_value=candidate),
              patch.object(Path, "replace", side_effect=lambda path: events.append(("keep", path))),
              patch.object(host, "_fsync_path", side_effect=lambda path, **kw: events.append(("sync", path, kw)))):
            host.keep_pending_assets({"assets_sha256": digest})
        self.assertEqual(events, [("keep", root / "held-assets.json"), ("sync", root, {"directory": True})])

    def test_replay_is_synced_before_its_digest_can_be_published(self):
        root = Path("replay")
        candidate = root / "candidate.json"
        order = []
        with (patch.object(host, "REPLAY_DIR", root),
              patch.object(Path, "is_file", return_value=True),
              patch.object(host, "_fsync_path", side_effect=lambda p, **kw: order.append((p, kw))),
              patch.object(host, "sha256", side_effect=lambda p: order.append((p, "digest")) or "1" * 64)):
            self.assertEqual(host.durable_candidate_replay_digest(), "1" * 64)
        self.assertEqual(order, [(candidate, {}), (root, {"directory": True}),
                                 (root.parent, {"directory": True}), (candidate, "digest")])


class PendingCatalogOrderingTests(unittest.TestCase):
    def test_recorded_template_catalog_order(self):
        prior = {"source": "a" * 40, "sha256": "b" * 64}
        distinct_candidate = {"source": "c" * 40, "sha256": "d" * 64}
        old_image, new_image = "prior-fixture", "candidate-fixture"
        selector, releases = Path("selector"), Path("releases")
        catalog = {"path": "catalog-fixture", "candidate": "e" * 64, "previous": "f" * 64}
        for shared, is_candidate in ((False, False), (False, True), (True, False), (True, True)):
            with self.subTest(shared=shared, is_candidate=is_candidate):
                candidate = prior if shared else distinct_candidate
                candidate_image = old_image if shared else new_image
                live = candidate if is_candidate else prior
                image = candidate_image if is_candidate else old_image
                pending = {"candidate": candidate, "image": candidate_image, "old_image": old_image,
                           "rollout_id": "2" * 32, "catalog": catalog}
                record = {"current": prior, "previous": None, "pending": pending}
                deployment = {"spec": {"template": {
                    "metadata": {"annotations": {"firecontroller.dev/source-commit": live["source"],
                                                 "firecontroller.dev/rollout-id": ("2" if is_candidate else "1") * 32}},
                    "spec": {"containers": [{"name": "controller", "image": image}]}}}}
                events = []
                with (patch.object(host, "_record_or_none", return_value=record),
                      patch.object(host, "fence_deployment", return_value=deployment),
                      patch.object(host.helper_generation, "verify_generation",
                                   side_effect=lambda *args: events.append("helper")) as helper,
                      patch.object(host, "restore_review_catalog",
                                   side_effect=lambda *args: events.append("catalog") or True) as restore,
                      patch.object(host, "verify_when_ready",
                                   side_effect=lambda *args: events.append("ready")) as ready,
                      patch.object(host, "verify_pending_assets", side_effect=lambda *args: events.append("assets")),
                      patch.object(host, "promote_pending_replay", side_effect=lambda *args: events.append("replay")),
                      patch.object(host, "return_to_prior") as rollback,
                      patch.object(host, "resume_admission", side_effect=lambda: events.append("resume")),
                      patch.object(host.helper_generation, "write_record",
                                   side_effect=lambda *args: events.append("selector")),
                      patch.object(host, "log")):
                    self.assertEqual(host._settle_pending_rollout_locked(selector, releases),
                                     "candidate" if is_candidate else "prior")
                helper.assert_called_once_with(live, releases)
                ready.assert_called_once_with(live["source"], image)
                rollback.assert_not_called()
                if is_candidate:
                    restore.assert_not_called()
                    self.assertEqual(events, ["ready", "helper", "assets", "replay", "resume", "selector"])
                else:
                    restore.assert_called_once_with(catalog)
                    self.assertEqual(events, ["helper", "catalog", "ready", "resume", "selector"])
