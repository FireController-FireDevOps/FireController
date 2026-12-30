"""Contract checks and a bounded model, not hosted runner timing tests."""
from collections import Counter
import importlib.util
import os
import re
import subprocess
import tempfile
from pathlib import Path
import unittest

ROOT = Path(__file__).resolve().parents[2]
WORKFLOW = ROOT / '.github/workflows/ci.yml'
SUPERSESSION = """concurrency:
  group: firecontroller-ci-${{ github.event_name }}-${{ github.ref }}${{ github.event.action == 'ready_for_review' && '-ready' || '' }}
  cancel-in-progress: ${{ github.event_name != 'push' }}
"""
PUBLICATION = """    concurrency:
      group: container-publication-${{ github.ref }}
      queue: max
      cancel-in-progress: false
"""
VALIDATE_NAME = "${{ github.event_name == 'pull_request' && github.base_ref == 'main' && needs.changes.outputs.race_mode == 'light' && 'review-validate' || github.event_name == 'pull_request' && github.base_ref != 'main' && github.base_ref != 'develop' && (needs.changes.outputs.race_mode == 'light' || needs.changes.outputs.docs_only == 'true') && 'stack-validate' || 'validate' }}"


def validate_display(event, base, race_mode, docs_only):
    if event == 'pull_request' and base == 'main' and race_mode == 'light':
        return 'review-validate'
    if (event == 'pull_request' and base not in ('main', 'develop')
            and (race_mode == 'light' or docs_only == 'true')):
        return 'stack-validate'
    return 'validate'


def inventory(text):
    header, body = text.split('\njobs:\n', 1)
    assert SUPERSESSION in header
    assert '  pull_request:\n    types: [opened, synchronize, reopened, ready_for_review]\n' in header
    assert len(re.findall(r'^  group:', header, re.M)) == 1
    assert not re.search(r'^  queue:', header, re.M)
    blocks = re.split(r'^  ([\w-]+):\n', body, flags=re.M)
    jobs = dict(zip(blocks[1::2], blocks[2::2]))
    expected = {'changes', 'static', 'linux', 'qualification', 'container', 'native-smoke', 'validate', 'publish'}
    assert 'workflow_dispatch' not in text
    assert set(jobs) == expected
    names = {
        'changes': 'Select development checks', 'static': 'Source and browser checks',
        'linux': 'Go race (${{ matrix.shard }})', 'qualification': 'Packaged qualification',
        'container': 'Container runtime', 'native-smoke': 'Native smoke (${{ matrix.os }})',
        'validate': 'validate', 'publish': 'Publish tested container',
    }
    result = []
    for name, block in jobs.items():
        expected_name = VALIDATE_NAME if name == 'validate' else names[name]
        assert f'    name: {expected_name}\n' in block
        refs = re.findall(r'^\s+ref:\s*(.*)$', block, re.M)
        assert len(refs) == block.count('uses: actions/checkout@')
        expected_ref = 'github.sha' if name == 'changes' else 'needs.changes.outputs.comparison'
        assert all(ref == '${{ ' + expected_ref + ' }}' for ref in refs)
        if name == 'publish':
            assert PUBLICATION in block
        else:
            assert 'concurrency:' not in block
        if name == 'native-smoke':
            assert 'runs-on: ${{ matrix.os }}' in block
            assert "os: ${{ fromJSON(needs.changes.outputs.native_os || '[\"windows-latest\",\"macos-latest\"]') }}" in block
            os_values = ['windows-latest', 'macos-latest']
            result.extend((f'Native smoke ({os})', name) for os in os_values)
        elif name == 'linux':
            assert 'shard: [0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11]' in block
            result.extend((f'Go race ({i})', name) for i in range(12))
        else:
            result.append((names[name], name))
    assert len(result) == 20
    assert Counter(family for _, family in result) == {
        'changes': 1, 'static': 1, 'linux': 12, 'qualification': 1,
        'container': 1, 'native-smoke': 2, 'validate': 1, 'publish': 1,
    }
    # Checkout declarations and result gates are tied to the immutable run.
    assert 'bash tools/ci/check-event-merge.sh' in jobs['changes']
    assert 'needs: [changes, static, linux, qualification, container, native-smoke]' in jobs['validate']
    assert 'run: bash tools/ci/validate-ci.sh' in jobs['validate']
    return result


class WorkflowAdmission:
    """PR cancellation, ready-event isolation, and latest pending branch push."""
    def __init__(self):
        self.active, self.pending, self.cancelled = {}, {}, []

    def submit(self, run, event, ref, ready=False):
        group = f'firecontroller-ci-{event}-{ref}'.lower() + ('-ready' if ready else '')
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


class DevelopmentDag:
    """Required jobs for ordinary, light, docs, website and reuse runs."""
    def __init__(self, *, event='pull_request', base='feature/stack', mode='full', docs=False,
                 website=False, heavy=False):
        self.jobs = {'changes', 'static', 'validate'}
        self.publish = event == 'push' and not docs
        if docs:
            if base == 'main' or (event == 'push' and base == 'develop'):
                self.jobs.add('linux')
            return
        if website:
            self.jobs |= {'linux', 'qualification', 'container', 'validate'}
            return
        if heavy:
            return
        self.jobs |= {'qualification', 'container', 'native-windows'}
        if mode == 'full':
            self.jobs.add('linux')
            if not (event == 'push' and base == 'develop'):
                self.jobs.add('native-macos')
        elif mode != 'light':
            raise ValueError(mode)
        self.race_shards = 12 if mode == 'full' else 0


class SchedulingTests(unittest.TestCase):
    def setUp(self):
        self.text = WORKFLOW.read_text()
        self.jobs = inventory(self.text)

    def test_race_timings_publish_only_complete_collation(self):
        block = self.text.split("      - name: Keep test durations\n", 1)[1].split("\n  qualification:", 1)[0]
        self.assertEqual(block.count("if: ${{ success() }}"), 2)
        self.assertIn("path: ${{ runner.temp }}/go-test-durations/shard-${{ matrix.shard }}.json", block)
        self.assertEqual(block.count("continue-on-error: true"), 2)
        script = block.split("        run: |\n", 1)[1].split("        continue-on-error: true", 1)[0]
        script = "\n".join(line[10:] for line in script.splitlines())
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            env = {**os.environ, "RUNNER_TEMP": directory, "RACE_SHARD": "0"}
            logs = root / "go-test-logs"
            logs.mkdir()
            published = root / "go-test-durations" / "shard-0.json"
            failed = subprocess.run(["bash", "-c", script], env=env, capture_output=True)
            self.assertNotEqual(failed.returncode, 0)
            self.assertFalse(published.exists())
            (logs / "test.json").write_text('{"Action":"run"}\n{"Action":"pass","Elapsed":1}\n')
            completed = subprocess.run(["bash", "-c", script], env=env, capture_output=True)
            self.assertEqual(completed.returncode, 0, completed.stderr)
            self.assertEqual(published.read_text(), '{"Action":"pass","Elapsed":1}\n')
            self.assertFalse(published.with_suffix(".json.tmp").exists())

    def test_check_graph_follows_a_successful_selector(self):
        jobs = dict(re.findall(r"(?ms)^  ([\w-]+):\n(.*?)(?=^  [\w-]+:\n|\Z)", self.text))
        for name, block in jobs.items():
            if 'needs: [changes]' in block or name == 'publish':
                with self.subTest(job=name):
                    self.assertIn("!cancelled() && needs.changes.result == 'success'", block)
        if 'publish' in jobs:
            self.assertIn("needs.validate.result == 'success'", jobs['publish'])

    def test_exact_job_inventory_and_contract_boundaries(self):
        self.assertEqual(len(self.jobs), 20)
        self.assertIn(SUPERSESSION, self.text)
        self.assertIn("github.event.action == 'ready_for_review' && '-ready'", self.text)
        self.assertIn('actions: read', self.text)
        self.assertIn("steps.select.outputs.docs_only", self.text)
        self.assertIn("steps.race.outputs.mode == 'full'", self.text)
        self.assertIn("steps.reuse.outputs.macos", self.text)

    def test_validate_display_name_is_scoped_away_from_protected_checks(self):
        self.assertEqual(validate_display('pull_request', 'topic', 'light', 'false'), 'stack-validate')
        self.assertEqual(validate_display('pull_request', 'topic', 'full', 'true'), 'stack-validate')
        self.assertEqual(validate_display('pull_request', 'main', 'light', 'false'), 'review-validate')
        self.assertEqual(validate_display('pull_request', 'main', 'full', 'false'), 'validate')
        self.assertEqual(validate_display('pull_request', 'develop', 'light', 'true'), 'validate')
        self.assertEqual(validate_display('push', 'topic', 'light', 'true'), 'validate')
        validate_job = re.search(r'(?ms)^  validate:\n(.*?)(?=^  [\w-]+:|\Z)', self.text)[1]
        self.assertIn(f'    name: {VALIDATE_NAME}\n', validate_job)

    def test_every_attempt_keeps_immutable_event_checkout(self):
        changed = self.text.replace('ref: ${{ github.sha }}', 'ref: ${{ github.event.pull_request.head.sha }}', 1)
        with self.assertRaises(AssertionError):
            inventory(changed)
        self.assertIn('PR_BASE_SHA', self.text)
        self.assertIn('PR_HEAD_SHA', self.text)
        self.assertIn('bash tools/ci/check-event-merge.sh', self.text)

    def test_native_matrix_tracks_selected_os_and_race_is_full_by_default(self):
        self.assertIn("native_os || '[\"windows-latest\",\"macos-latest\"]'", self.text)
        self.assertIn("needs.changes.outputs.race_mode != 'light'", self.text)

    def test_only_same_repository_middle_stack_prs_are_light(self):
        def policy(event, base, same='true'):
            with tempfile.NamedTemporaryFile('r') as out:
                env = {**os.environ, 'GITHUB_EVENT_NAME': event, 'BASE_REF': base,
                       'SAME_REPOSITORY': same, 'GITHUB_OUTPUT': out.name}
                subprocess.run(['bash', str(ROOT / 'tools/ci/select-stack-qualification.sh'), 'topology'],
                               env=env, check=True)
                return out.read().strip()
        self.assertEqual(policy('pull_request', 'dot/stack-parent'), 'policy=scoped')
        for event, base, same in (('pull_request', 'main', 'true'), ('pull_request', 'develop', 'true'),
                                  ('pull_request', 'dot/stack-parent', 'false'), ('push', '', 'false')):
            with self.subTest(event=event, base=base, same=same):
                self.assertEqual(policy(event, base, same), 'policy=full')

    def test_prs_into_main_race_light_until_reviews_close(self):
        def run(gate, **overrides):
            with tempfile.TemporaryDirectory() as tmp, tempfile.NamedTemporaryFile('r') as out, \
                    tempfile.NamedTemporaryFile('r') as summary:
                gh = Path(tmp) / 'gh'
                gh.write_text('#!/bin/sh\nprintf "%s\\n" "$FAKE_GATE"\n')
                gh.chmod(0o755)
                env = {**os.environ, 'PATH': f'{tmp}:{os.environ["PATH"]}', 'FAKE_GATE': gate,
                       'GITHUB_EVENT_NAME': 'pull_request', 'GITHUB_SHA': 'a' * 40, 'GH_REPO': 'o/r',
                       'REVIEW_RACE': 'on', 'SAME_REPOSITORY': 'true', 'BASE_REF': 'main',
                       'HEAD_REF': 'claude/slice', 'DOCS_ONLY': 'false', 'FULL_LABEL': 'false',
                       'GITHUB_OUTPUT': out.name, 'GITHUB_STEP_SUMMARY': summary.name, **overrides}
                subprocess.run(['bash', str(ROOT / 'tools/ci/select-stack-qualification.sh'), 'review'],
                               env=env, check=True)
                review = out.read().strip()
                env.update({'STACK_POLICY': 'full', 'REVIEW_POLICY': review.removeprefix('policy=')})
                subprocess.run(['bash', str(ROOT / 'tools/ci/select-stack-qualification.sh'), 'race'],
                               env=env, check=True)
                return review, out.read().strip()
        held = 'pending Held: waiting for the CodeRabbit review.'
        self.assertEqual(run(held), ('policy=review', 'mode=light'))
        self.assertEqual(run(''), ('policy=review', 'mode=light'))
        self.assertEqual(run('failure Held: CI failed.'), ('policy=review', 'mode=light'))
        closed = 'pending Reviews closed. Held: CI required check missing.'
        self.assertEqual(run(closed), ('policy=full', 'mode=full'))
        self.assertEqual(run('success FireController review lanes are complete'), ('policy=full', 'mode=full'))
        for overrides in ({'REVIEW_RACE': ''}, {'BASE_REF': 'develop'}, {'HEAD_REF': 'develop'},
                          {'DOCS_ONLY': 'true'}, {'FULL_LABEL': 'true'}, {'SAME_REPOSITORY': 'false'},
                          {'GITHUB_EVENT_NAME': 'push'}):
            with self.subTest(**overrides):
                self.assertEqual(run(held, **overrides), ('policy=full', 'mode=full'))
        self.assertIn('statuses: read', self.text)
        self.assertIn("REVIEW_POLICY: ${{ steps.review.outputs.policy }}", self.text)

    def test_real_size_search_deadline_runs_without_race_on_every_run(self):
        # The real-size search deadline is measured without race instrumentation
        # in packaged qualification, which light and full runs both require; the
        # race shards skip it (#230, 24 Dec 2026).
        makefile = (ROOT / 'Makefile').read_text()
        self.assertIn('SEARCH_REAL_SIZE_TEST := TestSearchStaysSmallAtRealSize\n', makefile)
        budgets = re.search(r'(?m)^ORDINARY_BUDGET_TESTS := (.*)$', makefile)[1].split('|')
        self.assertIn('$(SEARCH_REAL_SIZE_TEST)', budgets)
        self.assertIn("/internal/search) budget_tests='$(SEARCH_REAL_SIZE_TEST)'", makefile)
        # Activating a restore with a full history hit its two-second write
        # limit twice on slow race runners (25 Dec 2026).
        self.assertIn('$(RECOVERY_HISTORY_BUDGET_TEST)', budgets)
        self.assertIn("/internal/backup) budget_tests='$(RECOVERY_HISTORY_BUDGET_TEST)'", makefile)
        self.assertIn("--skip '$(ORDINARY_BUDGET_TESTS)'", makefile)
        qualification = re.search(r'(?ms)^  qualification:\n(.*?)(?=^  [\w-]+:\n)', self.text)[1]
        self.assertIn('make test-budgets', qualification)
        self.assertNotIn("race_mode", qualification.split('steps:', 1)[0])

    def test_develop_pushes_skip_macos_and_other_full_runs_keep_it(self):
        def native(event, ref, mode='full', reuse='false'):
            with tempfile.NamedTemporaryFile('r') as out:
                env = {**os.environ, 'EVENT_NAME': event, 'SOURCE_REF': ref, 'RACE_MODE': mode,
                       'MACOS_REUSE': reuse, 'GITHUB_OUTPUT': out.name}
                subprocess.run(['bash', str(ROOT / 'tools/ci/select-stack-qualification.sh'), 'native'],
                               env=env, check=True)
                return out.read().strip()
        windows, both = 'os=["windows-latest"]', 'os=["windows-latest","macos-latest"]'
        self.assertEqual(native('push', 'refs/heads/develop'), windows)
        self.assertEqual(native('push', 'refs/heads/claude/batch-test-7'), both)
        self.assertEqual(native('push', 'refs/heads/main'), both)
        self.assertEqual(native('pull_request', 'refs/pull/7/merge'), both)
        self.assertEqual(native('pull_request', 'refs/pull/7/merge', mode='light'), windows)
        self.assertEqual(native('pull_request', 'refs/pull/7/merge', reuse='true'), windows)

    def test_light_mode_keeps_static_and_qualification(self):
        light = DevelopmentDag(mode='light')
        self.assertTrue({'static', 'qualification', 'native-windows', 'container', 'validate'} <= light.jobs)
        self.assertNotIn('linux', light.jobs)
        self.assertNotIn('native-macos', light.jobs)

    def test_exact_whole_reuse_keeps_static_and_fresh_validate(self):
        reused = DevelopmentDag(heavy=True)
        self.assertEqual(reused.jobs, {'changes', 'static', 'validate'})
        self.assertNotIn('linux', reused.jobs)
        self.assertNotIn('qualification', reused.jobs)
        self.assertIn('always()', self.text)
        self.assertIn('Find passing CI for this exact comparison', self.text)

    def test_protected_pushes_keep_full_matrix(self):
        for branch in ('main', 'develop'):
            run = DevelopmentDag(event='push', base=branch)
            self.assertEqual(run.race_shards, 12)
            self.assertIn('linux', run.jobs)
            self.assertEqual('native-macos' in run.jobs, branch == 'main')
        self.assertIn('- main', self.text)
        self.assertIn('- develop', self.text)
        self.assertIn("- 'claude/batch-test-*'", self.text)

    def test_batch_reuse_keeps_its_own_container_and_direct_proof(self):
        jobs = dict(re.findall(r"(?ms)^  ([\w-]+):\n(.*?)(?=^  [\w-]+:\n|\Z)", self.text))
        self.assertIn("batch_run: ${{ steps.reuse.outputs.batch_run }}", jobs["changes"])
        self.assertIn("github.ref == 'refs/heads/develop'", jobs["changes"])
        self.assertIn("BATCH_RUN: ${{ needs.changes.outputs.batch_run }}", jobs["validate"])
        self.assertIn("startsWith(github.ref, 'refs/heads/claude/batch-test-')", jobs["validate"])
        self.assertIn("github.workflow_sha == github.sha", jobs["validate"])
        self.assertIn("if: steps.full-proof.outcome == 'success'", jobs["validate"])
        self.assertIn("name: fc-full-ci-${{ github.sha }}-${{ github.run_attempt }}", jobs["validate"])
        for name in ("qualification", "linux", "native-smoke"):
            self.assertIn("needs.changes.outputs.heavy_reuse != 'true'", jobs[name])
        self.assertIn("github.event_name == 'push' || needs.changes.outputs.heavy_reuse != 'true'", jobs["container"])
        self.assertIn("github.event_name == 'push'", jobs["container"])
        self.assertNotIn("heavy_reuse", jobs["static"])
        self.assertIn("name: container-${{ github.sha }}", jobs["publish"])

    def test_batch_gate_expects_every_job_of_a_full_push(self):
        spec = importlib.util.spec_from_file_location('proof', ROOT / 'tools/ci/exact-ci-proof.py')
        proof = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(proof)
        names = dict(re.findall(r'^  ([\w-]+):\n(?:    .*\n)*?    name: (.*)$', self.text, re.M))
        full = {names[job] for job in ('changes', 'static', 'qualification', 'container')}
        full |= {names['native-smoke'].replace('${{ matrix.os }}', 'windows-latest')}
        full |= {names['linux'].replace('${{ matrix.shard }}', str(n)) for n in range(DevelopmentDag(event='push').race_shards)}
        self.assertEqual(proof.BATCH_JOBS, full)
        self.assertEqual(proof.MACOS, names['native-smoke'].replace('${{ matrix.os }}', 'macos-latest'))

    def test_develop_website_and_docs_gate_exceptions(self):
        website = DevelopmentDag(event='push', base='develop', website=True)
        self.assertTrue({'linux', 'qualification', 'container'} <= website.jobs)
        self.assertNotIn('native-windows', website.jobs)
        docs_develop = DevelopmentDag(event='push', base='develop', docs=True)
        self.assertIn('linux', docs_develop.jobs)
        docs_feature = DevelopmentDag(event='pull_request', base='feature/stack', docs=True)
        self.assertNotIn('linux', docs_feature.jobs)
        self.assertIn('needs.changes.outputs.website_only', self.text)
        self.assertIn('needs.changes.outputs.docs_only', self.text)

    def test_container_publication_is_a_separate_queued_lane(self):
        self.assertIn(PUBLICATION, self.text)
        self.assertIn("needs: [changes, validate]", self.text)
        self.assertIn("github.event_name == 'push'", self.text)
        self.assertIn('packages: write', self.text)
        self.assertIn('sha256sum --check firecontroller-image.tar.sha256', self.text)

    def test_ready_event_has_a_separate_concurrency_group(self):
        admission = WorkflowAdmission()
        ref = 'refs/pull/45/merge'
        admission.submit('synchronize', 'pull_request', ref)
        admission.submit('ready', 'pull_request', ref, ready=True)
        self.assertEqual(admission.cancelled, [])
        self.assertEqual(set(admission.active.values()), {'synchronize', 'ready'})

    def test_classic_pushes_finish_with_only_latest_pending_run(self):
        admission = WorkflowAdmission()
        for number in range(5):
            admission.submit(number, 'push', 'refs/heads/develop')
        self.assertEqual(list(admission.active.values()), [0])
        self.assertEqual(admission.cancelled, [1, 2, 3])
        admission.finish(0)
        self.assertEqual(list(admission.active.values()), [4])
        self.assertFalse(admission.pending)

    def test_latest_arrival_cancels_only_same_pr(self):
        admission = WorkflowAdmission()
        admission.submit('old', 'pull_request', 'refs/pull/45/merge')
        admission.submit('other', 'pull_request', 'refs/pull/89/merge')
        admission.submit('new', 'pull_request', 'refs/pull/45/merge')
        self.assertEqual(admission.cancelled, ['old'])
        self.assertEqual(set(admission.active.values()), {'new', 'other'})


if __name__ == '__main__':
    unittest.main()
