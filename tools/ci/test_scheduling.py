"""Contract checks and a bounded model, not a claim about hosted runner timing."""
from collections import Counter
import json
from pathlib import Path
import re
import unittest

ROOT = Path(__file__).resolve().parents[2]
WORKFLOW = ROOT / '.github/workflows/ci.yml'
WORKFLOW_SUPERSESSION = """concurrency:
  group: ${{ github.event_name == 'workflow_dispatch' && format('firecontroller-ci-dispatch-{0}', github.run_id) || format('firecontroller-ci-{0}-{1}{2}', github.event_name, github.ref, github.event.action == 'ready_for_review' && '-ready' || '') }}
  cancel-in-progress: ${{ github.event_name != 'push' }}
"""
STACK_GATE_NAME = (
    "${{ github.event_name == 'workflow_dispatch' && 'stack-tip-validate' || github.event_name == 'pull_request' && github.base_ref != 'main' && github.base_ref != 'develop'"
    " && (needs.changes.outputs.race_mode == 'light' || needs.changes.outputs.race_mode == 'scoped' || needs.changes.outputs.race_mode == 'draft' || needs.changes.outputs.docs_only == 'true')"
    " && 'stack-validate' || 'validate' }}"
)
VERIFIER_DEPENDENT_ADMISSION = (
    "    if: ${{ !cancelled() && (github.event_name != 'workflow_dispatch' || "
    "(needs.stack-comparison.result == 'success' && needs.stack-comparison.outputs.merge != ''"
    " && needs.stack-comparison.outputs.merge == inputs.merge)) }}"
)

VERIFIER_DEPENDENT_EXPRESSION = VERIFIER_DEPENDENT_ADMISSION.removeprefix("    if: ${{ ").removesuffix(" }}")

DISPATCH_DOCS_ONLY = "      docs_only: ${{ (github.event_name == 'workflow_dispatch' || (github.event_name == 'pull_request' && (github.base_ref == 'main' || github.base_ref == 'develop'))) && 'false' || steps.select.outputs.docs_only }}"


DOWNSTREAM_ADMISSION = "!cancelled() && needs.changes.result == 'success' && needs.changes.outputs.docs_only != 'true'"
PACKAGED_ADMISSION = DOWNSTREAM_ADMISSION + " && needs.changes.outputs.heavy_reuse != 'true'"
RACE_ADMISSION = DOWNSTREAM_ADMISSION + " && needs.changes.outputs.race_mode != 'draft' && needs.changes.outputs.race_mode != 'light' && needs.changes.outputs.heavy_reuse != 'true'"


def job_admission(block):
    """Read the single job-level condition, including a folded scalar."""
    conditions = re.findall(r"(?m)^    if: (>-\n(?:      [^\n]+\n)+|[^\n]+)", block)
    assert len(conditions) == 1, 'expected exactly one job-level if'
    expression = conditions[0]
    if expression.startswith('>-\n'):
        return ' '.join(line.strip() for line in expression.splitlines()[1:])
    return expression.removeprefix('${{ ').removesuffix(' }}')


def structure(text):
    """Drop comments and block-scalar bodies (step scripts), leaving YAML keys.

    The checks below read keys as text, so a script line or a comment must not
    look like a key, and a commented-out key must not satisfy a check.
    """
    kept, scalar = [], None
    for line in text.split('\n'):
        indent = len(line) - len(line.lstrip(' '))
        if scalar is not None:
            if not line.strip() or indent > scalar:
                continue
            scalar = None
        if line.lstrip().startswith('#'):
            continue
        if re.search(r':[ \t]*[|>][-+0-9]*[ \t]*$', line):
            scalar = indent
        kept.append(line)
    return '\n'.join(kept)


def key(name, indent=r'\s*'):
    """A YAML key at the given indent; YAML allows spaces before its colon."""
    return re.compile(r'^' + indent + name + r'[ \t]*:', re.M)


def inventory(text):
    """Read the deliberately explicit workflow shape; reject unmapped jobs."""
    raw_jobs = dict(re.findall(r"(?ms)^  ([\w-]+):\n(.*?)(?=^  [\w-]+:\n|\Z)", text.split('\njobs:\n', 1)[1]))
    for name, expected in (
        ('changes', VERIFIER_DEPENDENT_EXPRESSION), ('static', VERIFIER_DEPENDENT_EXPRESSION),
        ('linux', RACE_ADMISSION), ('qualification', PACKAGED_ADMISSION),
        ('native-smoke', PACKAGED_ADMISSION),
    ):
        assert job_admission(raw_jobs[name]) == expected, f'{name} admission must include dispatch'
    text = structure(text)
    header, body = text.split('\njobs:\n', 1)
    assert WORKFLOW_SUPERSESSION in header
    assert len(re.findall(r'^  group:', header, re.M)) == 1
    assert not re.search(r'^  queue:', header, re.M)
    assert len(re.findall(r'^concurrency:', header, re.M)) == 1
    assert re.search(r'^      - develop$', header, re.M)
    assert re.search(r'^      - main$', header, re.M)
    assert '  pull_request:\n    types: [opened, synchronize, reopened, ready_for_review]\n' in header
    # Every job is a block mapping; a flow-style job ("extra: {...}") would
    # hide from the split below, so any other line at job level is refused.
    assert all(re.fullmatch(r'[\w-]+:', line) for line in re.findall(r'^  (\S.*)$', body, re.M)), 'jobs must be block mappings'
    blocks = re.split(r'^  ([\w-]+):\n', body, flags=re.M)
    jobs = dict(zip(blocks[1::2], blocks[2::2]))
    comparison = jobs.pop('stack-comparison')
    verifier_step = re.search(
        r'(?ms)^      - name: Verify the exact current PR and synthetic merge\n'
        r'(.*?)(?=^      - |\Z)',
        raw_jobs['stack-comparison'],
    )
    assert verifier_step is not None, 'dispatch verifier step is missing'
    assert re.search(r'(?m)^        id: comparison$', verifier_step[1])
    script = re.search(r'(?m)^        run: \|\n((?:^          [^\n]*\n)+)', verifier_step[1])
    assert script is not None, 'dispatch verifier must have a script'
    assert re.search(
        r'(?m)^          python3 tools/ci/stack-race-policy\.py --mode verify-dispatch --event "\$GITHUB_EVENT_PATH" \\\n'
        r'            --repository "\$GITHUB_REPOSITORY" >> "\$GITHUB_OUTPUT"$',
        script[1],
    ), 'dispatch job must invoke the verifier and export its result'
    assert re.search(
        r'(?m)^    outputs:\n      merge: \$\{\{ steps\.comparison\.outputs\.merge \}\}$', comparison
    ), 'dispatch job must export the verifier step result'
    assert re.findall(r'^    if: (.+)$', comparison, re.M) == ["github.event_name == 'workflow_dispatch'"]
    assert 'Verify the exact current PR and synthetic merge' in comparison
    assert re.findall(r'^\s+ref[ \t]*:.*$', comparison, re.M) == ['          ref: ${{ github.sha }}']
    assert not key('concurrency').search(comparison)
    assert set(jobs) == {'changes', 'static', 'linux', 'qualification', 'native-smoke', 'validate'}
    # Keys are read as text, so a quoted key could hide from these checks.
    assert not re.search(r'''^\s*(- )?['"][^'"]+['"]\s*:''', text, re.M), 'workflow keys must be unquoted'
    # Jobs share no repository-wide lanes; GitHub's account limit admits them.
    assert 'firecontroller-ci-slot' not in text
    assert not key('queue').search(text)
    assert len(key('concurrency').findall(text)) == 1
    expected_names = {
        'changes': 'Select checks', 'static': 'Source and browser checks', 'linux': 'Go race (${{ matrix.shard }})',
        'qualification': 'Packaged qualification',
        'native-smoke': 'Native smoke (${{ matrix.os }})', 'validate': STACK_GATE_NAME,
    }
    result = []
    for job, block in jobs.items():
        assert f'    name: {expected_names[job]}\n' in block
        optional_step = {
            'linux': 'Collate race timings',
            'native-smoke': 'Write exact macOS proof',
            'validate': 'Write exact full CI proof',
        }.get(job)
        mandatory = block.split(f'      - name: {optional_step}\n', 1)[0] if optional_step else block
        if job == 'changes':
            outputs = mandatory.split('    outputs:\n', 1)[1].split('    steps:', 1)[0]
            assert key('docs_only', '      ').findall(outputs) == ['      docs_only:']
            assert DISPATCH_DOCS_ONLY in outputs.splitlines(), 'dispatch must emit false without the select step'
            select = mandatory.split('        id: select\n', 1)[1].split('      - name:', 1)[0]
            assert "        if: github.event_name != 'workflow_dispatch'\n" in select
            topology = mandatory.split('        id: topology\n', 1)[1].split('      - ', 1)[0]
            assert "          IS_DRAFT: ${{ github.event.pull_request.draft }}\n" in topology
            optional_setup = mandatory.split('        id: race_go\n', 1)[1].split('      - name:', 1)[0]
            assert "if: steps.topology.outputs.policy == 'scoped' && steps.select.outputs.docs_only != 'true'" in optional_setup
            assert optional_setup.count('continue-on-error: true') == 1
            assert mandatory.count('continue-on-error:') == 1
        else:
            assert 'continue-on-error:' not in mandatory
            if job in ('native-smoke', 'validate'):
                assert block.removeprefix(mandatory).count('continue-on-error: true') == 1
        if job == 'validate':
            assert 'needs: [changes, static, linux, qualification, native-smoke]' in mandatory
            assert 'if: ${{ always() }}' in mandatory
            assert 'run: bash tools/ci/validate-ci.sh' in mandatory
            assert '          DOCS_ONLY: ${{ needs.changes.outputs.docs_only }}\n' in mandatory
        if job == 'linux':
            timing = block.removeprefix(mandatory)
            assert re.findall(r'^      - name: (.+)$', timing, re.M) == ['Collate race timings', 'Upload race timings']
            assert timing.count('continue-on-error: true') == 2
            assert timing.count("if: ${{ success() && needs.changes.outputs.race_packages == '' }}") == 2
        refs = re.findall(r'^\s+ref[ \t]*:.*$', block, re.M)
        assert len(refs) == block.count('uses: actions/checkout@')
        expected_ref = ('needs.stack-comparison.outputs.merge || github.sha'
                        if job in ('changes', 'static') else 'needs.changes.outputs.comparison')
        assert all(r.strip() == 'ref: ${{ ' + expected_ref + ' }}' for r in refs)
        if job in ('changes', 'static'):
            assert 'needs: [stack-comparison]' in block
        if job == 'changes':
            outputs = re.search(r'(?m)^    outputs:\n((?:^      [^\n]+\n)+)', block)
            assert outputs is not None, 'changes must declare job outputs'
            assert re.findall(r'(?m)^      comparison: (.+)$', outputs[1]) == [
                '${{ needs.stack-comparison.outputs.merge || github.sha }}',
            ], 'changes must export the verified comparison'
        assert not key('max-parallel', r'\s+').search(block)
        assert not key('concurrency').search(block), f'job {job} must not join a shared lane'
        assert len(key('runs-on', '    ').findall(block)) == 1
        if job in ('linux', 'native-smoke'):
            axis = 'shard' if job == 'linux' else 'os'
            # Extra matrix dimensions/rows would invalidate the expanded inventory.
            matrix = block.split('      matrix:\n', 1)[1].split('    steps:', 1)[0]
            if job == 'native-smoke':
                assert re.search(r'^    runs-on: \$\{\{ matrix\.os \}\}$', block, re.M), 'native smoke must run on its matrix OS'
                matrix = matrix.split('    env:', 1)[0]
            assert set(re.findall(r'^        ([\w-]+)[ \t]*:', matrix, re.M)) == {axis}
            if job == 'linux':
                full = re.search(
                    r"^        shard: \$\{\{ fromJSON\(needs.changes.outputs.race_shards \|\| '(\[[0-9,]+\])'\) \}\}$",
                    matrix, re.M,
                )
                assert full is not None
                values = [str(index) for index in json.loads(full[1])]
            else:
                line = next(line.strip() for line in matrix.splitlines() if line.strip().startswith('os:'))
                expression = 'os: ${{ fromJSON(needs.changes.outputs.native_os || \'["windows-latest","macos-latest"]\') }}'
                assert line == expression, 'native OS selection must match the gate contract'
                values = ['windows-latest', 'macos-latest']
            assert len(values) == len(set(values))
            for value in values:
                result.append((expected_names[job].replace('${{ matrix.'+axis+' }}', value), job))
        else:
            result.append((expected_names[job], job))
    assert len(result) == 18
    assert len({name for name, _ in result}) == 18
    assert Counter(family for _, family in result) == {
        'linux': 12, 'native-smoke': 2, 'static': 1, 'qualification': 1, 'validate': 1, 'changes': 1,
    }
    assert {name for name, family in result if family == 'linux'} == {f'Go race ({i})' for i in range(12)}
    assert {name for name, family in result if family == 'native-smoke'} == {
        'Native smoke (windows-latest)', 'Native smoke (macos-latest)'}
    return result


class WorkflowAdmission:
    """Model PR cancellation and one pending successor for each branch push."""
    def __init__(self):
        self.active = {}
        self.pending = {}
        self.cancelled = []

    def submit(self, run, event, ref, ready=False, comparison=None):
        if event == 'workflow_dispatch':
            group = f'firecontroller-ci-dispatch-{run}'
        else:
            group = f'firecontroller-ci-{event}-{ref}'.lower()
        if ready:
            group += '-ready'
        if group not in self.active:
            self.active[group] = run
        elif event == 'push':
            if group in self.pending:
                self.cancelled.append(self.pending[group])
            self.pending[group] = run
        else:
            self.cancelled.append(self.active[group])
            self.active[group] = run

    def finish(self, run):
        for group, current in list(self.active.items()):
            if current == run:
                del self.active[group]
                if group in self.pending:
                    self.active[group] = self.pending.pop(group)


class SchedulingTests(unittest.TestCase):
    def setUp(self):
        self.text = WORKFLOW.read_text()
        self.jobs = inventory(self.text)

    def test_late_dispatch_cannot_cancel_the_newer_comparison_on_the_same_branch(self):
        admission = WorkflowAdmission()
        ref = 'refs/heads/stack/tip'
        newer = ('12', 'head-new', 'base-new', 'merge-new')
        older = ('12', 'head-old', 'base-old', 'merge-old')
        admission.submit('new', 'workflow_dispatch', ref, comparison=newer)
        admission.submit('late-old', 'workflow_dispatch', ref, comparison=older)
        self.assertEqual(set(admission.active.values()), {'new', 'late-old'})
        self.assertEqual(admission.cancelled, [])
        admission.submit('new-again', 'workflow_dispatch', ref, comparison=newer)
        self.assertEqual(set(admission.active.values()), {'new', 'new-again', 'late-old'})
        self.assertEqual(admission.cancelled, [])

    def test_dispatch_groups_keep_the_same_comparison_separate_between_workflow_refs(self):
        admission = WorkflowAdmission()
        comparison = ('12', 'head', 'base', 'merge')
        branch_ref, tag_ref = 'refs/heads/stack/tip', 'refs/tags/stack/tip'
        admission.submit('branch', 'workflow_dispatch', branch_ref, comparison=comparison)
        admission.submit('tag', 'workflow_dispatch', tag_ref, comparison=comparison)
        admission.submit('branch-again', 'workflow_dispatch', branch_ref, comparison=comparison)
        admission.submit('case-only', 'workflow_dispatch', 'refs/heads/stack/Tip', comparison=comparison)
        self.assertEqual(set(admission.active.values()), {'branch', 'tag', 'branch-again', 'case-only'})
        self.assertEqual(admission.cancelled, [])

    def test_tip_change_workflow_accepts_real_base_edits_including_to_protected_branches(self):
        handler = (WORKFLOW.parent / 'stack-tip-change.yml').read_text()
        self.assertIn('pull_request_target:\n    types: [closed, converted_to_draft, edited]', handler)
        self.assertIn("github.event.action == 'edited' && github.event.changes.base.ref.from != null", handler)
        self.assertIn("\n        || (github.event.action != 'edited'\n", handler)
        self.assertIn('did not request a branch-selected workflow', handler)

    def test_skipped_dispatch_verifier_does_not_skip_the_normal_check_graph(self):
        jobs = dict(re.findall(r"(?ms)^  ([\w-]+):\n(.*?)(?=^  [\w-]+:\n|\Z)", self.text))
        self.assertIn("if: github.event_name == 'workflow_dispatch'", jobs['stack-comparison'])
        mutated = self.text.replace(
            "    if: github.event_name == 'workflow_dispatch'\n",
            "    if: github.event_name == 'workflow_dispatch' || always()\n", 1,
        )
        self.assertNotEqual(mutated, self.text)
        with self.assertRaises(AssertionError):
            inventory(mutated)
        for name in ('changes', 'static'):
            with self.subTest(producer=name):
                self.assertEqual(job_admission(jobs[name]), VERIFIER_DEPENDENT_EXPRESSION)
                condition = VERIFIER_DEPENDENT_ADMISSION + '\n'
                moved = jobs[name].replace(condition, '', 1)
                moved, checkouts = re.subn(
                    r'(?m)^      - uses: actions/checkout@[^\n]+\n',
                    lambda match: match[0] + '    ' + condition,
                    moved, count=1,
                )
                self.assertEqual(checkouts, 1)
                self.assertNotEqual(moved, jobs[name])
                with self.assertRaises(AssertionError):
                    inventory(self.text.replace(jobs[name], moved, 1))
                # The ordinary case must remain admissible with the verifier skipped.
                without_ordinary_path = VERIFIER_DEPENDENT_ADMISSION.replace(
                    "github.event_name != 'workflow_dispatch' || ", "",
                )
                mutated = jobs[name].replace(VERIFIER_DEPENDENT_ADMISSION, without_ordinary_path)
                with self.assertRaises(AssertionError):
                    inventory(self.text.replace(jobs[name], mutated, 1))
                # A dispatch must reject a failed verifier even with a populated output.
                without_success = VERIFIER_DEPENDENT_ADMISSION.replace(
                    "needs.stack-comparison.result == 'success' && ", "",
                )
                mutated = jobs[name].replace(VERIFIER_DEPENDENT_ADMISSION, without_success)
                with self.assertRaises(AssertionError):
                    inventory(self.text.replace(jobs[name], mutated, 1))
    def test_dispatch_verifier_name_cannot_stand_in_for_its_command(self):
        prefix = '          python3 tools/ci/stack-race-policy.py --mode verify-dispatch'
        self.assertEqual(self.text.count(prefix), 1)
        changed = self.text.replace(prefix, '          echo merge=unused', 1)
        with self.assertRaisesRegex(AssertionError, 'must invoke the verifier'):
            inventory(changed)

    def test_changes_output_must_export_the_verified_comparison(self):
        producer = '      comparison: ${{ needs.stack-comparison.outputs.merge || github.sha }}'
        self.assertEqual(self.text.count(producer), 1)
        changed = self.text.replace(producer, '      comparison: ${{ github.sha }}', 1)
        with self.assertRaises(AssertionError):
            inventory(changed)

    def test_dispatch_qualification_cannot_be_excluded(self):
        qualification = self.text.split('\n  qualification:\n', 1)[1].split('\n  native-smoke:\n', 1)[0]
        exclusion = " && github.event_name != 'workflow_dispatch'"
        original = "    if: ${{ " + PACKAGED_ADMISSION + " }}"
        self.assertIn(original, qualification)
        mutated = qualification.replace(
            original, "    if: ${{ " + PACKAGED_ADMISSION + exclusion + " }}", 1,
        )
        with self.assertRaisesRegex(AssertionError, 'qualification admission'):
            inventory(self.text.replace(qualification, mutated, 1))

    def test_dispatch_supplies_docs_only_when_ordinary_selector_is_skipped(self):
        for replacement in (
            "      docs_only: ${{ steps.select.outputs.docs_only }}",
            "      docs_only: ${{ github.event_name == 'workflow_dispatch' && 'true' || steps.select.outputs.docs_only }}",
            "      docs_only: 'false'",
        ):
            with self.subTest(replacement=replacement):
                mutated = self.text.replace(DISPATCH_DOCS_ONLY, replacement, 1)
                self.assertNotEqual(mutated, self.text)
                with self.assertRaisesRegex(AssertionError, 'dispatch must emit false'):
                    inventory(mutated)

    def test_real_inventory_includes_every_required_context(self):
        self.assertEqual(len(self.jobs), 18)
        self.assertIn(('Select checks', 'changes'), self.jobs)
        self.assertIn((STACK_GATE_NAME, 'validate'), self.jobs)

    def test_guards_refuse_lanes_extra_jobs_and_revision_changes(self):
        mutations = [
            self.text.replace('    runs-on: ubuntu-latest\n', '    concurrency:\n      group: firecontroller-ci-slot-0\n      queue: max\n      cancel-in-progress: false\n    runs-on: ubuntu-latest\n', 1),
            self.text.replace(WORKFLOW_SUPERSESSION, WORKFLOW_SUPERSESSION.replace('github.ref', 'github.run_id'), 1),
            self.text.replace(WORKFLOW_SUPERSESSION, WORKFLOW_SUPERSESSION.replace('github.event_name', 'github.run_id'), 1),
            self.text.replace(WORKFLOW_SUPERSESSION, WORKFLOW_SUPERSESSION.replace("  cancel-in-progress: ${{ github.event_name != 'push' }}", '  queue: max\n  cancel-in-progress: false'), 1),
            self.text.replace(WORKFLOW_SUPERSESSION, WORKFLOW_SUPERSESSION.replace("${{ github.event_name != 'push' }}", 'true'), 1),
            self.text.replace('      - name: Run fresh race tests\n',
                              '      - name: Run fresh race tests\n        continue-on-error: true\n', 1),
            self.text.replace('      fail-fast: false\n      matrix:', '      fail-fast: false\n      max-parallel: 6\n      matrix:', 1),
            self.text.replace('    steps:\n', '    steps:\n      - with:\n          ref: main\n', 1),
            self.text.replace(STACK_GATE_NAME, 'renamed'),
            self.text.replace('      - develop\n', ''),
            re.sub(r'(?m)^(        os: .*?)windows-latest', r'\1ubuntu-latest', self.text, count=1),
            self.text.replace('    runs-on: ${{ matrix.os }}\n', '    runs-on: ubuntu-latest\n', 1),
            self.text + '\n  uncounted:\n    runs-on: ubuntu-latest\n',
            self.text.replace('        shard:', "        'exclude': [{shard: 0}]\n        shard:", 1),
            self.text.replace('    runs-on: ubuntu-latest\n', "    'concurrency': shared\n    runs-on: ubuntu-latest\n", 1),
            self.text.replace('        shard:', '        other: [one, two]\n        shard:', 1),
            self.text.replace('    runs-on: ubuntu-latest\n', '    concurrency : shared\n    runs-on: ubuntu-latest\n', 1),
            self.text.replace('    runs-on: ${{ matrix.os }}\n', '    # runs-on: ${{ matrix.os }}\n    runs-on: ubuntu-latest\n', 1),
            self.text.replace('        shard:', '        exclude :\n          - shard: 0\n        shard:', 1),
            self.text.replace('\n  validate:\n', "\n  extra: {runs-on: ubuntu-latest, steps: [{run: 'echo ok'}], concurrency: shared}\n  validate:\n", 1),
        ]
        for changed in mutations:
            self.assertNotEqual(changed, self.text, 'a mutation must change the workflow')
            with self.subTest(changed=changed[-100:]):
                with self.assertRaises(AssertionError):
                    inventory(changed)

    def test_script_and_comment_text_is_not_read_as_keys(self):
        script = re.search(r'(?m)^(        run: \|\n)(          \S.*\n)', self.text)
        self.assertIsNotNone(script, 'workflow needs a run block for this check')
        changed = self.text.replace(script[0], script[1] + "          'transport': 'rclone'\n          # concurrency: shared\n" + script[2], 1)
        self.assertNotEqual(changed, self.text)
        self.assertEqual(inventory(changed), self.jobs)

    def test_latest_arrival_supersedes_only_the_same_pr_or_push_ref(self):
        admission = WorkflowAdmission()
        requests = [
            ('pr-45-old', 'pull_request', 'refs/pull/45/merge'),
            ('pr-89', 'pull_request', 'refs/pull/89/merge'),
            ('develop-old', 'push', 'refs/heads/develop'),
            ('main-old', 'push', 'refs/heads/main'),
            ('pr-45-new', 'pull_request', 'refs/pull/45/merge'),
            ('develop-new', 'push', 'refs/heads/develop'),
            ('main-new', 'push', 'refs/heads/main'),
        ]
        for request in requests:
            admission.submit(*request)
        self.assertEqual(admission.cancelled, ['pr-45-old'])
        self.assertEqual(set(admission.active.values()), {'pr-45-new', 'pr-89', 'develop-old', 'main-old'})
        self.assertEqual(set(admission.pending.values()), {'develop-new', 'main-new'})

    def test_ready_event_does_not_cancel_an_identical_synchronize_run(self):
        admission = WorkflowAdmission()
        ref = 'refs/pull/45/merge'
        admission.submit('synchronize', 'pull_request', ref)
        admission.submit('ready', 'pull_request', ref, ready=True)
        self.assertEqual(admission.cancelled, [])
        self.assertEqual(set(admission.active.values()), {'synchronize', 'ready'})

    def test_running_push_finishes_and_only_the_latest_pending_push_runs_next(self):
        admission = WorkflowAdmission()
        for number in range(5):
            admission.submit(number, 'push', 'refs/heads/develop')
        self.assertEqual(list(admission.active.values()), [0])
        self.assertEqual(admission.cancelled, [1, 2, 3])
        admission.finish(0)
        self.assertEqual(list(admission.active.values()), [4])
        self.assertFalse(admission.pending)

    def test_many_revisions_keep_one_run_per_pr(self):
        admission = WorkflowAdmission()
        for revision in range(120):
            admission.submit(revision, 'pull_request', 'refs/pull/45/merge')
        self.assertEqual(list(admission.active.values()), [119])
        self.assertEqual(admission.cancelled, list(range(119)))


if __name__ == '__main__':
    unittest.main()
