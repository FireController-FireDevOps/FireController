"""In-memory supervised disposition receipt binding controls."""
from pathlib import PurePosixPath
import unittest
from unittest.mock import patch

import supervised_equivalent as equivalent


class SupervisedDispositionLeaseBindingTest(unittest.TestCase):
    def test_disposition_compares_the_exact_retained_consumer_binding(self):
        work = PurePosixPath('/fixture/work')
        consumer = '/fixture/consumer'
        proof = {'lease_identity': [8, 13], 'output_sha256': 'same', 'source_sha256': 'same'}
        for version, path, identity, observed, valid in (
            (2, consumer, [8, 13], {'lease': consumer}, True),
            (2, '/fixture/other', [8, 13], {'lease': consumer}, False),
            (2, consumer, [8, 21], {'lease': consumer}, False),
            (2, consumer, [8, 13], {}, False),
            (1, consumer, [8, 13], {}, True),
        ):
            with self.subTest(version=version, path=path, identity=identity, observed=observed):
                receipt = {
                    'version': version, 'state': 'verified_supervised_equivalents_removed',
                    'evidence': proof, 'database_bytes': 1, 'runner_bytes': 1, 'runner_identity': [8, 2],
                }
                if version == 2:
                    receipt['original_leases'] = [[path, *identity]]
                records = [receipt, dict(receipt, state='prepared'), proof]
                with (patch.object(equivalent.common, 'read_record', side_effect=records),
                      patch.object(equivalent.common, 'valid_lease_bindings', return_value=True) as bindings,
                      patch.object(equivalent, 'validate_record', return_value=observed),
                      patch.object(equivalent, 'inventory') as inventory):
                    if valid:
                        equivalent.verify_disposed(work)
                        if version == 2:
                            self.assertTrue(bindings.called)
                        inventory.assert_called_once_with(work, removed=True)
                    else:
                        with self.assertRaisesRegex(equivalent.Refuse, 'retained supervised consumer lease changed'):
                            equivalent.verify_disposed(work)
                        inventory.assert_not_called()
                    if version == 1:
                        bindings.assert_not_called()
