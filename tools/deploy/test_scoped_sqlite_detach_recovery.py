"""Pure mock coverage for exact-owner detach recovery in the disposable observer."""

import unittest
from unittest.mock import Mock, call, patch

import scoped_sqlite_foreground as foreground
from scoped_sqlite_linux import ScopeRefused


class ForegroundDetachRecoveryTest(unittest.TestCase):
    def setUp(self):
        self.calls = Mock()
        self.counts = Mock()
        self.counts.summary.return_value = "synthetic-counts"
        self.refusal = ScopeRefused("initial detach refused")
        self.calls.ops.detach.side_effect = self.refusal
        self.enterContext(patch.object(foreground.time, "monotonic", return_value=10))

    def verify_refusal(self):
        with self.assertRaises(ScopeRefused) as caught:
            foreground._detach_completed_observation(self.calls.ops, self.calls.identity, self.counts)
        self.assertIs(self.refusal, caught.exception)
        self.assertIn("synthetic-counts", self.refusal.stop_counts)

    def test_normal_detach_needs_no_recovery(self):
        self.calls.ops.detach.side_effect = None
        foreground._detach_completed_observation(self.calls.ops, self.calls.identity, self.counts)
        self.assertEqual([call.ops.detach()], self.calls.mock_calls)

    def test_recovery_checks_identity_and_preserves_original_refusal(self):
        self.verify_refusal()
        self.assertEqual(
            [call.ops.detach(), call.identity(), call.ops.detach_after_refusal(10.25)],
            self.calls.mock_calls,
        )
        self.assertFalse(hasattr(self.refusal, "detach_refusal"))

    def test_retry_refusal_stays_unconfirmed(self):
        self.calls.ops.detach_after_refusal.side_effect = ScopeRefused("cleanup not confirmed")
        self.verify_refusal()
        self.assertIn("detach unconfirmed: cleanup not confirmed", self.refusal.detach_refusal)
        self.assertEqual(
            [call.ops.detach(), call.identity(), call.ops.detach_after_refusal(10.25)],
            self.calls.mock_calls,
        )

    def test_lost_identity_never_retries_detach(self):
        self.calls.identity.side_effect = ScopeRefused("identity changed")
        self.verify_refusal()
        self.assertIn("detach unconfirmed: identity changed", self.refusal.detach_refusal)
        self.assertEqual([call.ops.detach(), call.identity()], self.calls.mock_calls)

    def test_expired_recovery_never_calls_detach(self):
        foreground.time.monotonic.side_effect = [10, 10.25]
        self.verify_refusal()
        self.assertIn("recovery budget expired", self.refusal.detach_refusal)
        self.assertEqual([call.ops.detach(), call.identity()], self.calls.mock_calls)


if __name__ == "__main__":
    unittest.main()
