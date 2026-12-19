"""Crash the real bounded rehearsal at every durable filesystem step.

Each case runs bounded_rehearsal.execute in a child process and kills it with
os._exit right after the Nth fsync, link, rename, replace, unlink or rmdir, for
every N the uninterrupted run reaches. The survivor must then match the
checkpoint table in failed-cleanup-recovery.md: the source is untouched,
admission and the documented settle command either finish or refuse (never
crash), an output is removed only under a published intent, and a removed output
can always be settled to a receipt that admission accepts.

Supervised flows need root and systemd. The supervised equivalent-copy
checkpoints in failed-cleanup-recovery.md remain unqualified by these tests.
"""
import json
import os
import stat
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


def descriptor_identity(fd):
    info = os.fstat(fd)
    return info.st_dev, info.st_ino


def staged_intent_bytes(fd):
    """Read a bounded snapshot of an anonymous write-only staging inode."""
    info = os.fstat(fd)
    if not stat.S_ISREG(info.st_mode) or info.st_size > operation.MAX_REPORT:
        return None
    reader = os.open(f'/proc/self/fd/{fd}', os.O_RDONLY | os.O_CLOEXEC)
    try:
        result = os.pread(reader, operation.MAX_REPORT + 1, 0)
        if len(result) != info.st_size:
            return None
        return result
    finally:
        os.close(reader)


def moves_intent(name, args, kwargs):
    if name not in ('rename', 'replace'):
        return False
    source = args[0] if args else kwargs['src']
    target = args[1] if len(args) > 1 else kwargs['dst']
    return any(Path(os.fsdecode(path)).name == 'failed-disposal-intent.json'
               for path in (source, target))


def intent_synced_before_unlink(events, workspace):
    synced = {}
    current = None
    durable = False
    for event in events:
        match event:
            case ('staged-fsync', inode, published):
                synced[inode] = published
            case ('intent-link', staged, parent, published):
                current = parent if parent == workspace and published and synced.get(staged) == published else None
                durable = False
            case ('intent-unlink',):
                current = None
                durable = False
            case ('intent-move',):
                synced.clear()
                current = None
                durable = False
            case ('fsync', parent) if current is not None and parent == current:
                durable = True
            case ('output-unlink', *_):
                return durable
    return False


def output_synced_before_receipt(events):
    parent = None
    durable = False
    for event in events:
        match event:
            case ('output-unlink', identity):
                parent = identity
                durable = False
            case ('fsync', identity) if parent is not None and identity == parent:
                durable = True
            case ('disposal-receipt-link',):
                return durable
    return False


def crash_child(record, crash_at, count_file):
    """Run execute, dying right after durable step crash_at (0: never)."""
    args = json.loads(Path(record).read_text())
    steps = [0]
    events = []
    trace_intent = crash_at == 0 and args.get('discard_failed_equivalent')
    output = Path(args["root"]) / args["operation"] / "data/firecontroller.sqlite"
    workspace = None

    def wrap(name):
        original = getattr(os, name)

        def step(*a, **kw):
            nonlocal workspace
            output_parent = None
            if trace_intent and name == 'unlink' and Path(a[0]) == output:
                parent_stat = output.parent.stat()
                output_parent = parent_stat.st_dev, parent_stat.st_ino
                workspace_stat = output.parent.parent.stat()
                workspace = workspace_stat.st_dev, workspace_stat.st_ino
            result = original(*a, **kw)
            # Only record ordering on the uninterrupted failure run, after
            # the observed call completed. Inode identity avoids FD reuse.
            if trace_intent:
                if name == 'fsync':
                    info = os.fstat(a[0])
                    identity = info.st_dev, info.st_ino
                    if stat.S_ISREG(info.st_mode) and info.st_nlink == 0:
                        events.append(('staged-fsync', identity, staged_intent_bytes(a[0])))
                    else:
                        events.append(('fsync', identity))
                elif name == 'link' and a[1] == 'failed-disposal-intent.json':
                    fd = int(a[0].removeprefix('/proc/self/fd/'))
                    events.append(('intent-link', descriptor_identity(fd),
                                   descriptor_identity(kw['dst_dir_fd']), staged_intent_bytes(fd)))
                elif name == 'link' and a[1] == 'failed-equivalent-disposal.json':
                    events.append(('disposal-receipt-link',))
                elif moves_intent(name, a, kw):
                    events.append(('intent-move',))
                elif name == 'unlink':
                    unlink_path = Path(a[0])
                    if unlink_path == output:
                        events.append(('output-unlink', output_parent))
                    elif unlink_path.name == 'failed-disposal-intent.json':
                        events.append(('intent-unlink',))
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
        if trace_intent:
            if not intent_synced_before_unlink(events, workspace):
                raise AssertionError("intent file sync, link and parent directory sync must precede output unlink")
            if not output_synced_before_receipt(events):
                raise AssertionError("output unlink and parent directory sync must precede disposal receipt link")
        Path(count_file).write_text(json.dumps([steps[0], outcome]))


class IntentOrderingTests(unittest.TestCase):
    def test_intent_move_invalidates_previous_file_and_parent_sync(self):
        staged, parent = (1, 1), (1, 2)
        published = b'{"fixture": true}'
        pending = 'failed-disposal-intent.json'
        parent_sync = ('fsync', parent)
        unlink = ('output-unlink',)
        prefix = [('staged-fsync', staged, published),
                  ('intent-link', staged, parent, published), parent_sync]
        self.assertTrue(intent_synced_before_unlink(prefix + [unlink], parent))
        for name in ('rename', 'replace'):
            with self.subTest(name=name):
                self.assertTrue(moves_intent(name, ('fixture-staged', pending), {}))
                self.assertTrue(moves_intent(name, (), {'src': pending, 'dst': b'fixture-moved'}))
                self.assertFalse(moves_intent(name, ('fixture-a', 'fixture-b'), {}))
        moved = prefix + [('intent-move',), parent_sync]
        self.assertFalse(intent_synced_before_unlink(moved + [unlink], parent))
        self.assertFalse(intent_synced_before_unlink(moved + [
            ('intent-link', staged, parent, published), parent_sync, unlink,
        ], parent))
        replacement = (1, 3)
        self.assertTrue(intent_synced_before_unlink(moved + [
            ('staged-fsync', replacement, published),
            ('intent-link', replacement, parent, published), parent_sync, unlink,
        ], parent))

    def test_output_unlink_requires_exact_parent_sync_before_receipt(self):
        data, other = (1, 7), (1, 8)
        unlink = ('output-unlink', data)
        sync = ('fsync', data)
        receipt = ('disposal-receipt-link',)
        self.assertTrue(output_synced_before_receipt([unlink, sync, receipt]))
        for trace in ([sync, unlink, receipt], [unlink, ('fsync', other), receipt],
                      [unlink, receipt, sync], [unlink, sync], [sync, receipt]):
            with self.subTest(trace=trace):
                self.assertFalse(output_synced_before_receipt(trace))

    def test_only_synced_exact_intent_and_parent_before_unlink_qualify(self):
        staged, parent, unrelated = (1, 1), (1, 2), (1, 3)
        published = b'{"fixture": true}'
        file_sync = ('staged-fsync', staged, published)
        link = ('intent-link', staged, parent, published)
        parent_sync = ('fsync', parent)
        unlink = ('output-unlink',)
        self.assertTrue(intent_synced_before_unlink([file_sync, link, parent_sync, unlink], parent))
        replacement = ('intent-link', unrelated, parent, published)
        remove = ('intent-unlink',)
        replacement_sync = ('staged-fsync', unrelated, published)
        prefix = [file_sync, link, parent_sync, remove]
        self.assertTrue(intent_synced_before_unlink(
            prefix + [replacement_sync, replacement, parent_sync, unlink], parent))
        for tail in ([unlink], [replacement, parent_sync, unlink],
                     [replacement_sync, replacement, unlink]):
            self.assertFalse(intent_synced_before_unlink(prefix + tail, parent))
        for trace in (
            [('staged-fsync', staged, b''), link, parent_sync, unlink],
            [('staged-fsync', staged, b'{"fixture": false}'), link, parent_sync, unlink],
            [file_sync, ('staged-fsync', staged, b'{"fixture": false}'), link, parent_sync, unlink],
            [link, file_sync, parent_sync, unlink],
            [file_sync, parent_sync, link, unlink],
            [file_sync, link, ('fsync', unrelated), unlink, parent_sync],
            [file_sync, ('intent-link', staged, unrelated, published), ('fsync', unrelated), unlink],
            [file_sync, link, parent_sync],
            [unlink, file_sync, link, parent_sync, unlink],
        ):
            with self.subTest(trace=trace):
                self.assertFalse(intent_synced_before_unlink(trace, parent))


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
        # This process survivor proves visibility, not persistence. The
        # uninterrupted child checks syscall ordering separately.
        self.assertTrue(intent.exists(), 'output removed without a published intent')
        failed.read_record(intent)
        if self.admitted():
            self.seen.add('removed and admitted')
        else:
            self.seen.add('removed and settled')
            self.assertTrue(self.settle()['failure_preserved'])
        failed.verify_disposed(work)
        bounded.admit(self.root)

    def check_passed(self):
        work = self.root / 'first'
        report = work / 'rehearsal.json'
        terminal = work / 'terminal.json'
        self.assertFalse((work / bounded.SUCCESS_RECEIPT).exists())
        admitted = self.admitted()
        if admitted:
            self.assertTrue(terminal.is_file())
        if not report.exists() and not terminal.exists():
            return
        # This runner migrates its private copy, so byte-equivalent disposal
        # stays unavailable even when the terminal receipt is already visible.
        output = work / 'data/firecontroller.sqlite'
        self.assertTrue(output.is_file())
        self.assertNotEqual(output.read_bytes(), self.original)
        self.assertFalse(admitted)
        if terminal.exists():
            receipt = json.loads(terminal.read_text())
            self.assertEqual(receipt['output_sha256'], self.hash(output))

    def test_passed_rehearsal_survives_every_crash_point(self):
        self.each_crash_point(self.check_passed, self.code)
        self.assertEqual(self.uninterrupted, 'finished')



if __name__ == '__main__':
    if len(sys.argv) == 5 and sys.argv[1] == 'crash':
        crash_child(sys.argv[2], int(sys.argv[3]), sys.argv[4])
    else:
        unittest.main()
