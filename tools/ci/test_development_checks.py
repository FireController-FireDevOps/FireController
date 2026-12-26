import importlib.util
import os
import re
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock


SCRIPT = Path(__file__).resolve().with_name("development-checks.py")
SPEC = importlib.util.spec_from_file_location("development_checks", SCRIPT)
SELECT = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(SELECT)


class DevelopmentChecksTests(unittest.TestCase):
    def setUp(self):
        # Both direct Git and selector subprocesses operate on their own repos.
        env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        env.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")
        patcher = mock.patch.dict(os.environ, env, clear=True)
        patcher.start()
        self.addCleanup(patcher.stop)

    def test_only_website_paths_can_reuse_backend_checks(self):
        self.assertTrue(SELECT.website_only([
            "webapp/src/styles.css", "internal/webui/assets/index.html", "docs/browser-experience.md",
        ]))
        for paths in [[], [""], ["cmd/fcd/main.go"], ["internal/webui/server.go"],
                      [".github/workflows/ci.yml"], ["Dockerfile"], ["go.mod"],
                      ["webapp/src/styles.css", "internal/reviews/service.go"]]:
            with self.subTest(paths=paths):
                self.assertFalse(SELECT.website_only(paths))

    def test_actual_git_diff_includes_deleted_backend_side_of_a_rename(self):
        with tempfile.TemporaryDirectory() as directory:
            def git(*args):
                return subprocess.check_output(["git", "-C", directory, *args], text=True).strip()

            git("init", "-q")
            git("config", "user.name", "CI fixture")
            git("config", "user.email", "ci@example.invalid")
            root = Path(directory)
            (root / "backend.go").write_text("package backend\n")
            (root / "webapp").mkdir()
            (root / "webapp/style.css").write_text("body{}\n")
            git("add", ".")
            git("commit", "-qm", "qualified")
            base = git("rev-parse", "HEAD")
            (root / "webapp/style.css").write_text("body{color:red}\n")
            git("commit", "-qam", "website")
            website = git("rev-parse", "HEAD")
            result = subprocess.run(["python3", str(SCRIPT), "--base", base, "--head", website], cwd=root, capture_output=True, text=True, check=True)
            self.assertEqual(result.stdout, "website_only=true\ndocs_only=false\n")
            git("mv", "backend.go", "webapp/moved.go")
            git("commit", "-qm", "backend rename")
            head = git("rev-parse", "HEAD")
            for baseline in [base, "", "0" * 40, "bad"]:
                result = subprocess.run(["python3", str(SCRIPT), "--base", baseline, "--head", head], cwd=root, capture_output=True, text=True, check=True)
                self.assertEqual(result.stdout, "website_only=false\ndocs_only=false\n")

    def test_only_added_or_modified_documentation_is_docs_only(self):
        for changes in [[("M", "README.md")], [("A", "docs/new-guide.md")], [("M", "docs/records/mcp.md")],
                        [("M", ".github/pull_request_template.md")], [("M", ".github/ISSUE_TEMPLATE/bug-report.md")],
                        [("M", "AGENTS.md"), ("A", "docs/x/y.md")]]:
            with self.subTest(changes=changes):
                self.assertTrue(SELECT.docs_only(changes))
        for changes in [[], [("D", "docs/guide.md")], [("M", "docs/mcp.md")], [("M", "skills/firecontroller-use/SKILL.md")],
                        [("M", "skills/firecontroller-use/references/coordination.md")], [("M", "tools/ci/README.md")],
                        [("M", "webapp/README.md")], [("M", "internal/x/notes.md")], [("M", "docs/diagram.svg")],
                        [("M", "docs/guide.md.go")], [("M", "README.md"), ("M", "cmd/fc/main.go")],
                        [("M", ".github/workflows/ci.yml")], [("M", "Makefile")], [("M", "LICENSE")],
                        [("T", "README.md")], [("C", "README.md")], [("", "README.md")]]:
            with self.subTest(changes=changes):
                self.assertFalse(SELECT.docs_only(changes))

    def test_every_markdown_file_code_reads_is_excluded_from_docs_only(self):
        """Scan tracked non-Markdown files for relative Markdown reads and embeds."""
        root = SCRIPT.parents[2]
        tracked = subprocess.check_output(["git", "-C", str(root), "ls-files", "-z"]).decode().split("\0")
        # Markdown links inside fixtures, "](../x.md)", are text rather than reads.
        relative = re.compile(r"""(?<![(])((?:\.\./)+[\w./-]*\.md)\b""")
        literal = re.compile(r'"([^"\\]*)"')
        names = set(tracked)
        found, offenders = set(), set()
        for name in tracked:
            if not name or name.endswith(".md") or "node_modules/" in name or name.endswith("package-lock.json"):
                continue
            try:
                text = (root / name).read_text(encoding="utf-8")
            except (UnicodeDecodeError, IsADirectoryError, FileNotFoundError):
                continue
            here = os.path.dirname(name)
            for line in text.splitlines():
                targets = relative.findall(line)
                if "join(" in line.lower() and ".md\"" in line:
                    targets.append(os.path.join(*literal.findall(line)))
                # Listing a documentation folder reads every file in it.
                if re.search(r"(ReadDir|WalkDir|DirFS|readdir|listdir|scandir|glob|walk)\(", line, re.I) and re.search(r"""["'/]docs\b""", line):
                    offenders.add((name, "docs/ (folder listing)"))
                # Root-relative reads, such as os.ReadFile("docs/x.md") or cat docs/x.md.
                if re.search(r"ReadFile|readFile|read_text|read_bytes|open\(|Open\(|\bcat\s", line):
                    targets += re.findall(r"""(?<![\w./(-])((?:docs/)?[\w./-]+\.md)\b""", line)
                if line.lstrip().startswith("//go:embed"):
                    embeds = line.split()[1:]
                    targets += [t for t in embeds if t.endswith(".md")]
                    if any(t.startswith("docs") or "*" in t and "md" in t for t in embeds):
                        offenders.add((name, "go:embed " + " ".join(embeds)))
                for target in targets:
                    # Relative to the reading file, or to the repository root (a process working directory).
                    for path in {os.path.normpath(os.path.join(here, target)), os.path.normpath(target)}:
                        if path in names and SELECT.DOCS_PATH.fullmatch(path):
                            found.add(path)
                            if SELECT.docs_eligible(path):
                                offenders.add((name, path))
        # Reviewed match reads a fixture copy, not the repository file.
        reviewed = {("tools/release/test_package_clients.py", "docs/review-scheduling.md")}
        self.assertEqual(offenders - reviewed, set(), "add these to CODE_READ_DOCS")
        # The scan itself still sees the known reads, so it has not gone blind.
        self.assertTrue(SELECT.CODE_READ_DOCS <= found, found)

    def test_workflow_selects_only_from_an_exact_successful_source(self):
        workflow = (SCRIPT.parents[2] / ".github/workflows/ci.yml").read_text()
        body = workflow.split("\njobs:\n", 1)[1]
        jobs = dict(re.findall(r"^  ([\w-]+):\n(.*?)(?=^  [\w-]+:\n|\Z)", body, re.M | re.S))
        selector = jobs["changes"].split("      - name: Select checks against a successfully qualified source\n", 1)[1].split("\n      - name:", 1)[0]
        for fragment in ('&event=push&status=success&per_page=1" --jq \'.workflow_runs[0].head_sha // empty\'',
                         'runs?event=push&status=success&head_sha=$PR_BASE_SHA&per_page=1"',
                         'if [ "$found" = "$PR_BASE_SHA" ]; then base="$PR_BASE_SHA"; fi',
                         "timeout 30s git fetch --no-tags --depth=1 origin \"$base\" || base=''",
                         'if [[ "$base" =~ ^[0-9a-f]{40}$ ]]; then',
                         'python3 tools/ci/development-checks.py --base "$base" --head "$GITHUB_SHA"'):
            self.assertIn(fragment, selector)
        assignments = [line.strip() for line in selector.splitlines()
                       if re.search(r"(?<![\w$])(?:export\s+|local\s+|declare\s+)?base\s*=", line)]
        reviewed = ["base=''", "base=\"$(timeout 20s gh api", 'if [ "$found" = "$PR_BASE_SHA" ]; then base="$PR_BASE_SHA"; fi',
                    "timeout 30s git fetch --no-tags --depth=1 origin \"$base\" || base=''",
                    "printf 'base=%s\\n' \"$base\" >> \"$GITHUB_OUTPUT\""]
        for line in assignments:
            self.assertTrue(any(line.startswith(prefix) for prefix in reviewed), "unreviewed comparison source: " + line)
        # Every skippable test family depends on the selector and honors its docs-only decision.
        for job in ("linux", "qualification", "native-smoke", "container"):
            self.assertRegex(jobs[job], r"(?m)^    needs: \[changes\]\n    if:(?: >-\n     |) .*needs\.changes\.outputs\.docs_only != 'true'")

    def run_selector(self, event, ref, gh_out="", gh_code=0, fetch_code=0,
                     pr_base="base", pr_head="head", same_repository="true", checkout="event",
                     attempt=1, parents=None):
        """Use real commit headers; only the provider lookup and fetch are inert."""
        workflow = (SCRIPT.parents[2] / ".github/workflows/ci.yml").read_text()
        step = workflow.split("      - name: Select checks against a successfully qualified source\n", 1)[1]
        self.assertIn(
            'SAME_REPOSITORY: ${{ github.event.pull_request.head.repo.full_name == github.repository }}',
            step.split('        run: |', 1)[0],
        )
        body = step.split("        run: |\n", 1)[1].split("\n      - name:", 1)[0]
        script = "\n".join(line[10:] for line in body.splitlines())
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)

            def git(*args):
                return subprocess.check_output(["git", *args], cwd=root, text=True).strip()

            git("init", "-q")
            git("config", "user.name", "CI fixture")
            git("config", "user.email", "fixture@example.invalid")
            (root / "README.md").write_text("Documentation\n")
            git("add", ".")
            git("commit", "-qm", "common ancestor")
            ancestor = git("rev-parse", "HEAD")
            (root / "backend.go").write_text("package backend\n")
            git("add", ".")
            git("commit", "-qm", "base change")
            base = git("rev-parse", "HEAD")
            git("checkout", "-qb", "fixture-head", ancestor)
            (root / "README.md").write_text("Updated documentation\n")
            git("commit", "-qam", "head change")
            head = git("rev-parse", "HEAD")
            git("checkout", "-q", "--detach", base)
            git("merge", "--no-ff", "-qm", "event merge", head)
            event_sha = git("rev-parse", "HEAD")
            shas = {"base": base, "head": head, "event": event_sha, "ancestor": ancestor}
            if parents is not None:
                tree = git("rev-parse", "HEAD^{tree}")
                args = ["commit-tree", tree, "-m", "malformed event merge"]
                for parent in parents:
                    args.extend(("-p", shas[parent]))
                event_sha = git(*args)
                git("checkout", "-q", "--detach", event_sha)
                shas["event"] = event_sha
            if checkout != "event":
                git("checkout", "-q", "--detach", shas[checkout])

            (root / "tools/ci").mkdir(parents=True)
            (root / "tools/ci/development-checks.py").write_bytes(SCRIPT.read_bytes())
            guard = SCRIPT.with_name("check-event-merge.sh")
            (root / "tools/ci/check-event-merge.sh").write_bytes(guard.read_bytes())
            env = dict(os.environ, GH_TOKEN="fixture-only", GH_REPO="o/r", EVENT_NAME=event, SOURCE_REF=ref,
                       GITHUB_RUN_ATTEMPT=str(attempt),
                       PR_BASE_SHA=shas.get(pr_base, pr_base), PR_HEAD_SHA=shas.get(pr_head, pr_head),
                       SAME_REPOSITORY=same_repository, GITHUB_SHA=event_sha,
                       FIXTURE_GH_OUTPUT=shas.get(gh_out, gh_out), FIXTURE_GH_CODE=str(gh_code),
                       FIXTURE_FETCH_CODE=str(fetch_code), FIXTURE_TRACE=str(root / "trace"),
                       GITHUB_OUTPUT=str(root / "out"), GITHUB_STEP_SUMMARY=str(root / "summary"))
            stubs = """
gh() { printf 'lookup\n' >> "$FIXTURE_TRACE"; printf '%s' "$FIXTURE_GH_OUTPUT"; return "$FIXTURE_GH_CODE"; }
git() {
  if [ "$1" = fetch ]; then
    printf 'fetch\n' >> "$FIXTURE_TRACE"
    return "$FIXTURE_FETCH_CODE"
  fi
  command git "$@"
}
timeout() { shift; "$@"; }
python3() { printf '%s\n' "$*" >> "$FIXTURE_TRACE"; command python3 "$@"; }
export -f gh git timeout python3
"""
            result = subprocess.run(["bash", "-e", "-c", stubs + script], cwd=root, env=env,
                                    text=True, capture_output=True)
            trace = (root / "trace").read_text().splitlines() if (root / "trace").exists() else []
            if result.returncode:
                self.assertEqual(trace, [], "source work ran before the immutable event guard")
                result.check_returncode()
            outputs = dict(line.split("=", 1) for line in (root / "out").read_text().splitlines())
            return outputs, trace, base

    def test_selector_step_picks_only_a_verified_source(self):
        for ref in ("refs/heads/develop", "refs/heads/main"):
            outputs, trace, base = self.run_selector("push", ref, gh_out="base")
            self.assertEqual(outputs["base"], base, ref)
            self.assertTrue(trace[-1].endswith(" --no-website"), ref)
            self.assertEqual(self.run_selector("push", ref, gh_out="base", fetch_code=1)[0]["base"], "", ref)
            self.assertEqual(self.run_selector("push", ref, gh_code=1)[0]["base"], "", ref)
            self.assertEqual(self.run_selector("push", ref, gh_out="not-a-sha")[0]["base"], "", ref)
        self.assertEqual(self.run_selector("push", "refs/heads/feature", gh_out="base")[0]["base"], "")
        ref = "refs/pull/7/merge"
        outputs, trace, base = self.run_selector("pull_request", ref, gh_out="base")
        self.assertEqual(outputs["base"], base)
        self.assertEqual(outputs["docs_only"], "true")
        self.assertEqual(trace[:2], ["lookup", "fetch"])
        for options in ({"gh_out": "head"}, {"gh_code": 1}, {"gh_out": "base", "fetch_code": 1}):
            self.assertEqual(self.run_selector("pull_request", ref, **options)[0]["base"], "")
        for origin in ("false", ""):
            outputs, trace, _ = self.run_selector("pull_request", ref, gh_out="base", same_repository=origin)
            self.assertEqual(outputs["base"], "")
            self.assertEqual(outputs["docs_only"], "false")
            self.assertNotIn("lookup", trace)
            self.assertNotIn("fetch", trace)
        for options, diagnostic in (
            ({"pr_base": "bad"}, "recorded PR base and head"),
            ({"pr_head": ""}, "recorded PR base and head"),
            ({"pr_base": "head", "pr_head": "base"}, "recorded PR base and head"),
            ({"pr_head": "base"}, "recorded PR base and head"),
            ({"checkout": "base"}, "immutable workflow event commit"),
        ):
            with self.subTest(options=options):
                with self.assertRaises(subprocess.CalledProcessError) as raised:
                    self.run_selector("pull_request", ref, gh_out="base", **options)
                self.assertIn(diagnostic, raised.exception.stderr)

    def test_fork_pull_request_falls_back_to_full_qualification(self):
        for origin in ("false", ""):
            outputs, trace, _ = self.run_selector(
                "pull_request", "refs/pull/7/merge", gh_out="base", same_repository=origin,
            )
            self.assertEqual(outputs, {"base": "", "docs_only": "false", "website_only": "false"})
            self.assertNotIn("lookup", trace)
            self.assertNotIn("fetch", trace)

    def test_reruns_keep_the_event_comparison_and_refuse_different_trees(self):
        ref = "refs/pull/7/merge"
        for attempt in (1, 2, 3):
            with self.subTest(attempt=attempt):
                outputs, trace, base = self.run_selector("pull_request", ref, gh_out="base", attempt=attempt)
                self.assertEqual(outputs, {"base": base, "docs_only": "true", "website_only": "false"})
                self.assertEqual(trace[:2], ["lookup", "fetch"])
                with self.assertRaises(subprocess.CalledProcessError) as raised:
                    self.run_selector("pull_request", ref, attempt=attempt, checkout="base")
                self.assertIn("immutable workflow event commit", raised.exception.stderr)
                for parents in (("ancestor", "head"), ("base", "ancestor"), ("base",),
                                ("base", "head", "ancestor")):
                    with self.assertRaises(subprocess.CalledProcessError) as raised:
                        self.run_selector("pull_request", ref, attempt=attempt, parents=parents)
                    self.assertIn("recorded PR base and head", raised.exception.stderr)

    def test_actual_git_diff_selects_docs_only(self):
        with tempfile.TemporaryDirectory() as directory:
            def git(*args):
                return subprocess.check_output(["git", "-C", directory, *args], text=True).strip()

            def select(base, head, *flags):
                return subprocess.run(["python3", str(SCRIPT), "--base", base, "--head", head, *flags],
                                      cwd=directory, capture_output=True, text=True, check=True).stdout

            git("init", "-q")
            git("config", "user.name", "CI fixture")
            git("config", "user.email", "ci@example.invalid")
            root = Path(directory)
            (root / "docs").mkdir()
            (root / "main.go").write_text("package main\n")
            (root / "README.md").write_text("# A\n")
            (root / "docs/guide.md").write_text("# Guide\n")
            git("add", ".")
            git("commit", "-qm", "qualified")
            base = git("rev-parse", "HEAD")
            (root / "README.md").write_text("# B\n")
            (root / "docs/new.md").write_text("# New\n")
            git("add", ".")
            git("commit", "-qm", "docs")
            docs = git("rev-parse", "HEAD")
            self.assertEqual(select(base, docs), "website_only=false\ndocs_only=true\n")
            self.assertEqual(select(base, docs, "--no-website"), "website_only=false\ndocs_only=true\n")
            self.assertEqual(select(base, base), "website_only=false\ndocs_only=false\n")
            git("mv", "main.go", "docs/main.md")
            git("commit", "-qm", "code renamed into docs")
            renamed = git("rev-parse", "HEAD")
            git("rm", "-q", "docs/guide.md")
            git("commit", "-qm", "docs deleted")
            deleted = git("rev-parse", "HEAD")
            for head in (renamed, deleted):
                for baseline in (base, docs):
                    self.assertEqual(select(baseline, head), "website_only=false\ndocs_only=false\n")
            for baseline in ("", "0" * 40, "bad"):
                self.assertEqual(select(baseline, docs), "website_only=false\ndocs_only=false\n")

    def gate(self):
        workflow = (SCRIPT.parents[2] / ".github/workflows/ci.yml").read_text()
        gate = workflow.split("\n  validate:\n", 1)[1]
        self.assertIn("    if: ${{ always() }}", gate)
        self.assertIn("    needs: [changes, static, linux, qualification, container, native-smoke]", gate)
        self.assertNotIn("continue-on-error", gate.split("      - name: Write exact full CI proof", 1)[0])
        self.assertIn('DEVELOPMENT: "false"', gate)
        self.assertIn('WEBSITE_ONLY: "false"', gate)
        self.assertIn('S01_CONTAINER_REQUIRED: "true"', gate)
        self.assertIn("run: bash tools/ci/validate-ci.sh", gate)
        return str(SCRIPT.with_name("validate-ci.sh"))

    def full_gate_env(self):
        return dict(CHANGES_RESULT="success", STATIC_RESULT="success", LINUX_RESULT="success",
                    QUALIFICATION_RESULT="success", CONTAINER_RESULT="success", NATIVE_RESULT="success",
                    DOCS_ONLY="false", RACE_PACKAGES="", RACE_SHARDS="", RACE_MODE="full",
                    DEVELOPMENT="false", S01_CONTAINER_REQUIRED="true", WEBSITE_ONLY="false",
                    HEAVY_REUSE="false", MACOS_REUSE="false", EVENT_NAME="push",
                    SOURCE_REF="refs/heads/main", BASE_REF="", SAME_REPOSITORY="true", IS_DRAFT="false",
                    NATIVE_OS='["windows-latest","macos-latest"]')

    def test_validation_accepts_skipped_tests_only_for_documentation(self):
        script = self.gate()
        full = self.full_gate_env()
        skipped = dict(LINUX_RESULT="skipped", QUALIFICATION_RESULT="skipped",
                       CONTAINER_RESULT="skipped", NATIVE_RESULT="skipped")

        def accepted(env):
            return subprocess.run(["bash", script], env=env, capture_output=True).returncode == 0

        self.assertTrue(accepted(full))
        self.assertTrue(accepted(full | skipped | dict(DOCS_ONLY="true")))
        self.assertFalse(accepted(full | skipped))
        self.assertFalse(accepted(full | skipped | dict(DOCS_ONLY="")))
        for docs in ("false", "true"):
            env = full | dict(DOCS_ONLY=docs) | (skipped if docs == "true" else {})
            for family in (key for key in full if key.endswith("_RESULT")):
                for status in ("failure", "cancelled", "skipped", "", "unknown", "success"):
                    with self.subTest(docs=docs, family=family, status=status):
                        self.assertEqual(accepted(env | {family: status}), status == env[family])
        pr = dict(EVENT_NAME="pull_request", SOURCE_REF="refs/pull/7/merge")
        for base in ("main", "develop", "Main", "DEVELOP"):
            self.assertFalse(accepted(full | skipped | pr | dict(DOCS_ONLY="true", BASE_REF=base)))
            self.assertTrue(accepted(full | pr | dict(BASE_REF=base)))
        self.assertTrue(accepted(full | skipped | pr | dict(DOCS_ONLY="true", BASE_REF="stack-base")))

    def test_validation_rejects_each_unsuccessful_prerequisite(self):
        script = self.gate()
        full = self.full_gate_env()
        for ref in ("refs/heads/main", "refs/heads/develop", "refs/heads/claude/batch-test"):
            env = full | dict(SOURCE_REF=ref)
            self.assertEqual(subprocess.run(["bash", script], env=env).returncode, 0)
            for family in (key for key in full if key.endswith("_RESULT")):
                for status in ("failure", "cancelled", "skipped", "", "unknown", "success"):
                    with self.subTest(ref=ref, family=family, status=status):
                        result = subprocess.run(["bash", script], env=env | {family: status}, capture_output=True)
                        self.assertEqual(result.returncode == 0, status == "success")

    def test_validation_only_accepts_skipped_checks_on_selected_development_push(self):
        # Development-mode support exists but this slice does not activate it.
        script = self.gate()
        full = self.full_gate_env()

        def accepted(**changes):
            return subprocess.run(["bash", script], env=full | changes, capture_output=True).returncode == 0

        selected = dict(DEVELOPMENT="true", WEBSITE_ONLY="true", SOURCE_REF="refs/heads/develop", NATIVE_RESULT="skipped")
        self.assertTrue(accepted(**selected))
        self.assertFalse(accepted(**(selected | dict(DEVELOPMENT="false"))))
        for changes in [dict(EVENT_NAME="pull_request"), dict(SOURCE_REF="refs/heads/main"),
                        dict(CHANGES_RESULT="failure"), dict(STATIC_RESULT="failure"),
                        dict(QUALIFICATION_RESULT="failure"), dict(CONTAINER_RESULT="failure"),
                        dict(LINUX_RESULT="failure"), dict(NATIVE_RESULT="cancelled")]:
            self.assertFalse(accepted(**(selected | changes)))

        # Main's existing stack rules always retain both protected targets.
        light = dict(RACE_MODE="light", LINUX_RESULT="skipped", NATIVE_OS='["windows-latest"]')
        pr = dict(EVENT_NAME="pull_request", SOURCE_REF="refs/pull/7/merge")
        self.assertFalse(accepted(**(dict(SOURCE_REF="refs/heads/develop") | light)))
        for base in ("main", "develop"):
            self.assertFalse(accepted(**(pr | dict(BASE_REF=base) | light)))
        self.assertTrue(accepted(**(pr | dict(BASE_REF="stack-base") | light)))
        self.assertFalse(accepted(**(pr | dict(BASE_REF="stack-base", SAME_REPOSITORY="false") | light)))


if __name__ == "__main__":
    unittest.main()
