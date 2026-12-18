"""Crash the real bounded rehearsal at every durable filesystem step.

Each case runs bounded_rehearsal.execute in a child process and kills it with
os._exit right after the Nth fsync, link, rename, replace, unlink or rmdir, for
every N the uninterrupted run reaches. The survivor must then match the
checkpoint table in failed-cleanup-recovery.md: the source is untouched,
admission and the documented settle command either finish or refuse (never
crash), an output is removed only under a durable intent, and a removed output
can always be settled to a receipt that admission accepts.

Supervised flows need root and systemd; their crash points are covered by the
root-only interruption tests.
"""
import json
import os
from pathlib import Path
import subprocess
import sys
import unittest

import bounded_rehearsal as bounded
import failed_equivalent as failed
import failed_equivalent_repair as repair
import rehearsal_operation as operation
from artifact_retention import Refuse
from test_bounded_rehearsal import BoundedFixture

CRASHED = 73
FAILING_RUNNER = "from pathlib import Path; Path('tmp').mkdir(); raise SystemExit(7)"
# (os module attribute) for every step that changes durable state.
DURABLE_STEPS = ("fsync", "link", "rename", "replace", "unlink", "rmdir")


def crash_child(record, crash_at, count_file):
    """Run execute, dying right after durable step crash_at (0: never)."""
    args = json.loads(Path(record).read_text())
    steps = [0]

    def wrap(name):
        original = getattr(os, name)

        def step(*a, **kw):
            result = original(*a, **kw)
            steps[0] += 1
            if steps[0] == crash_at:
                os._exit(CRASHED)
            return result
        return step

    for name in DURABLE_STEPS:
        setattr(os, name, wrap(name))
    outcome = 'finished'
    try:
        bounded.execute(**args)
    except Refuse as refusal:
        outcome = str(refusal)  # A refused rehearsal still leaves a survivor to check.
    finally:
        Path(count_file).write_text(json.dumps([steps[0], outcome]))


class CrashInjectionTests(BoundedFixture, unittest.TestCase):
    def run_child(self, crash_at, runner, **options):
        self.set_runner(runner)
        args = {k: str(v) if isinstance(v, Path) else v for k, v in self.args.items()}
        args.update(budget_lease=str(self.budget), source_lease=str(self.source_lock),
                    runner_sha256=self.hash(self.runner), **options)
        record, count = self.base / 'args.json', self.base / 'steps'
        record.write_text(json.dumps(args))
        result = subprocess.run([sys.executable, __file__, 'crash', str(record), str(crash_at), str(count)],
                                capture_output=True, timeout=60, cwd=Path(__file__).parent)
        self.assertIn(result.returncode, (0, CRASHED), result.stderr.decode())
        return result.returncode == CRASHED, json.loads(count.read_text()) if count.exists() else None

    def fresh(self):
        self.doCleanups()
        self.setUp()

    def each_crash_point(self, check, runner, **options):
        crashed, (total, outcome) = self.run_child(0, runner, **options)
        self.assertFalse(crashed)
        self.assertGreater(total, 0)
        self.uninterrupted = outcome
        for crash_at in range(1, total + 1):
            self.fresh()
            with self.subTest(crash_at=crash_at, of=total):
                crashed, _ = self.run_child(crash_at, runner, **options)
                self.assertTrue(crashed)
                self.assertEqual(self.source.read_bytes(), self.original)
                check()

    def admitted(self):
        try:
            bounded.admit(self.root)
        except Refuse:
            return False
        return True

    def test_failed_equivalent_disposal_survives_every_crash_point(self):
        self.seen = set()
        self.each_crash_point(self.check_failed_equivalent, FAILING_RUNNER, discard_failed_equivalent=True)
        self.assertEqual(self.uninterrupted, 'rehearsal failed')
        # Every row of the foreground checkpoint table was reached by some crash.
        self.assertEqual(self.seen, {'before proof', 'output kept', 'output kept under intent',
                                     'removed and settled', 'removed and admitted'})

    def settle(self):
        return repair.settle_absent(self.args, budget_lease=self.budget, source_lease=self.source_lock)

    def check_failed_equivalent(self):
        work = self.root / 'first'
        output = work / 'data/firecontroller.sqlite'
        intent = work / 'failed-disposal-intent.json'
        if not (work / 'failure.json').exists():
            self.assertFalse(intent.exists())
            self.assertFalse(self.admitted())
            self.seen.add('before proof')
            return
        if output.exists():
            # Before the unlink: fenced, and settlement never removes the output.
            self.assertEqual(output.read_bytes(), self.original)
            self.assertFalse((work / 'failed-equivalent-disposal.json').exists())
            self.assertFalse(self.admitted())
            if intent.exists():
                self.seen.add('output kept under intent')
                with self.assertRaisesRegex(Refuse, 'never removes'):
                    self.settle()
                self.assertEqual(output.read_bytes(), self.original)
            else:
                self.seen.add('output kept')
            return
        # The output is gone: only a durable intent may have authorized that,
        # and the documented settle command must reach an admissible receipt.
        self.assertTrue(intent.exists(), 'output removed without a durable intent')
        failed.read_record(intent)
        if self.admitted():
            self.seen.add('removed and admitted')
        else:
            self.seen.add('removed and settled')
            self.assertTrue(self.settle()['failure_preserved'])
        failed.verify_disposed(work)
        bounded.admit(self.root)

    def check_passed(self):
        if self.admitted():
            self.assertTrue((self.root / 'first/terminal.json').exists())

    def test_passed_rehearsal_survives_every_crash_point(self):
        self.each_crash_point(self.check_passed, self.code)
        self.assertEqual(self.uninterrupted, 'finished')



if __name__ == '__main__':
    if len(sys.argv) == 5 and sys.argv[1] == 'crash':
        crash_child(sys.argv[2], int(sys.argv[3]), sys.argv[4])
    else:
        unittest.main()
