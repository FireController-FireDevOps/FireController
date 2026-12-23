"""Offline tests for durable helper/controller identity across a guarded recovery."""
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

    def reconcile(self, observed, observed_image, requested, requested_image,
                  *, recover=False, confirm=False):
        args = SimpleNamespace(recover_crashloop=recover, confirm_prior_outcome=confirm,
                               source=requested["source"], fcd_sha256=requested["sha256"],
                               image=requested_image, assets=object())
        return host._reconcile_pending_helpers_locked(
            self.selector, self.releases, observed["source"], observed_image, args)

    def record(self):
        return generations.read_record(self.selector)

    def preserve_then_replace(self):
        original = self.record()
        with patch.object(host, "verify") as verify:
            self.assertFalse(self.reconcile(self.b, self.ib, self.c, self.ic,
                                            recover=True, confirm=True))
            verify.assert_not_called()
        self.assertEqual(self.record(), original)
        self.begin(self.b, self.ib, self.c, self.ic, confirmed_crashloop=True)
        self.assertEqual(self.record(), generations.make_record(self.a, pending={
            "candidate": self.c, "image": self.ic, "old_image": self.ib,
            "prior_controller": self.b,
        }))

    def test_legacy_shape_and_normal_agreement_remain_fail_closed(self):
        original = self.record()
        self.assertEqual(set(original["pending"]), {"candidate", "image", "old_image"})
        with self.assertRaisesRegex(host.DeployError, "must agree"):
            self.begin(self.b, self.ib, self.c, self.ic)
        with self.assertRaisesRegex(host.DeployError, "must agree"):
            self.begin(self.b, self.ia, self.c, self.ic, confirmed_crashloop=True)
        self.assertEqual(self.record(), original)
        generations.write_record(self.selector, self.a)
        with self.assertRaisesRegex(host.DeployError, "must agree"):
            self.begin(self.b, self.ib, self.c, self.ic, confirmed_crashloop=True)

    def test_failed_or_interrupted_replacement_retains_verified_helper(self):
        original = self.record()
        with patch.object(generations, "write_record", side_effect=OSError("synthetic write refusal")):
            with self.assertRaisesRegex(host.DeployError, "persist helper rollout hold"):
                self.begin(self.b, self.ib, self.c, self.ic, confirmed_crashloop=True)
        self.assertEqual(self.record(), original)
        self.preserve_then_replace()
        recovered = self.record()
        # An interrupted B->C recovery may leave B visible. It remains the
        # recorded prior controller, never the selected helper.
        with patch.object(host, "verify") as verify:
            self.assertFalse(self.reconcile(self.b, self.ib, self.c, self.ic,
                                            recover=True, confirm=True))
            verify.assert_not_called()
        self.assertEqual(self.record(), recovered)

    def test_exact_healthy_prior_can_reconcile_only_after_image_assets_and_helper(self):
        self.preserve_then_replace()
        original = self.record()
        with patch.object(host, "verify") as verify, patch.object(host, "verify_assets") as assets:
            with self.assertRaisesRegex(host.DeployError, "confirm its outcome"):
                self.reconcile(self.b, self.ib, self.b, self.ib)
            with self.assertRaisesRegex(host.DeployError, "exact prior controller"):
                self.reconcile(self.b, self.ib, self.c, self.ic, confirm=True)
            verify.assert_not_called()
            assets.assert_not_called()
        with patch.object(host, "verify"), patch.object(host, "verify_assets",
                   side_effect=host.DeployError("synthetic unverified assets")):
            with self.assertRaisesRegex(host.DeployError, "unverified assets"):
                self.reconcile(self.b, self.ib, self.b, self.ib, confirm=True)
        self.assertEqual(self.record(), original)
        with patch.object(host, "verify") as verify, patch.object(host, "verify_assets") as assets:
            self.assertTrue(self.reconcile(self.b, self.ib, self.b, self.ib, confirm=True))
            verify.assert_called_once_with(self.b["source"], self.ib)
            self.assertEqual(assets.call_args.args[1], self.b["source"])
        self.assertEqual(self.record(), generations.make_record(self.b, self.a))

    def test_verified_candidate_selects_without_promoting_unverified_prior(self):
        self.preserve_then_replace()
        with patch.object(host, "verify") as verify, patch.object(host, "verify_assets") as assets:
            self.assertTrue(self.reconcile(self.c, self.ic, self.c, self.ic))
            verify.assert_called_once_with(self.c["source"], self.ic)
            self.assertEqual(assets.call_args.args[1], self.c["source"])
        self.assertEqual(self.record(), generations.make_record(self.c, self.a))

    def test_extended_record_refuses_invalid_ambiguous_prior(self):
        common = {"candidate": self.c, "image": self.ic, "old_image": self.ib}
        for prior in (None, {"source": self.b["source"]}, self.a, {**self.c, "sha256": "0" * 64}):
            with self.subTest(prior=prior), self.assertRaises(generations.GenerationError):
                generations.make_record(self.a, pending={**common, "prior_controller": prior})
