import importlib.util
import json
import os
import re
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


SCRIPT = Path(__file__).resolve().with_name("development-checks.py")
SPEC = importlib.util.spec_from_file_location("development_checks", SCRIPT)
SELECT = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(SELECT)


class DevelopmentChecksTests(unittest.TestCase):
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
        # Reviewed matches that read a fixture copy, not the repository file.
        fixture_reads = {("tools/release/test_package_clients.py", "docs/review-scheduling.md")}
        self.assertEqual(offenders - fixture_reads, set(), "add these to CODE_READ_DOCS")
        # The scan itself still sees the known reads, so it has not gone blind.
        self.assertTrue(SELECT.CODE_READ_DOCS <= found, found)

    def test_workflow_selects_only_from_an_exact_successful_source(self):
        workflow = (SCRIPT.parents[2] / ".github/workflows/ci.yml").read_text()
        body = workflow.split("\njobs:\n", 1)[1]
        jobs = dict(re.findall(r"^  ([\w-]+):\n(.*?)(?=^  [\w-]+:\n|\Z)", body, re.M | re.S))
        selector = jobs["changes"].split("      - name: Verify full race on the PR base\n", 1)[0]
        for fragment in ('&event=push&status=success&per_page=1" --jq \'.workflow_runs[0].head_sha // empty\'',
                         'runs?event=push&status=success&head_sha=$PR_BASE_SHA&per_page=1"',
                         'if [ "$found" = "$PR_BASE_SHA" ]; then base="$PR_BASE_SHA"; fi',
                         "timeout 30s git fetch --no-tags --depth=1 origin \"$base\" || base=''",
                         'if [[ "$base" =~ ^[0-9a-f]{40}$ ]]; then',
                         'python3 tools/ci/development-checks.py --base "$base" --head "$GITHUB_SHA"'):
            self.assertIn(fragment, selector)
        assignments = [line.strip() for line in selector.splitlines()
                       if not line.lstrip().startswith("printf ") and re.search(r"(?<![\w$])(?:export\s+|local\s+|declare\s+)?base\s*=", line)]
        reviewed = ["base=''", "base=\"$(timeout 20s gh api", 'if [ "$found" = "$PR_BASE_SHA" ]; then base="$PR_BASE_SHA"; fi',
                    "timeout 30s git fetch --no-tags --depth=1 origin \"$base\" || base=''"]
        for line in assignments:
            self.assertTrue(any(line.startswith(prefix) for prefix in reviewed), "unreviewed comparison source: " + line)
        # Every skippable test family depends on the selector and skips only on docs_only.
        for job in ("linux", "qualification", "native-smoke") + (("container",) if "container" in jobs else ()):
            self.assertRegex(jobs[job], r"(?m)^    needs: \[changes\]\n    if: .*needs\.changes\.outputs\.docs_only != 'true'")

    def run_selector(self, event, ref, gh_out="", gh_code=0, fetch_code=0, pr_base="",
                     checkout_sha=None, parents=None, attempt=1, expect_rejected=None):
        """Execute the workflow's source-selection step with stubbed gh and git."""
        workflow = (SCRIPT.parents[2] / ".github/workflows/ci.yml").read_text()
        step = workflow.split("      - name: Select checks against a successfully qualified source\n", 1)[1]
        body = step.split("        run: |\n", 1)[1].split("\n      - name:", 1)[0]
        script = "\n".join(line[10:] for line in body.splitlines())
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "bin").mkdir()
            (root / "bin/gh").write_text(f"#!/bin/sh\nprintf '%s' '{gh_out}'\nexit {gh_code}\n")
            sha, pr_head = "c" * 40, "d" * 40
            if checkout_sha is None:
                checkout_sha = sha
            if parents is None:
                parents = (pr_base, pr_head)
            headers = "\n".join("parent " + parent for parent in parents)
            (root / "bin/git").write_text(
                f"#!/bin/sh\ncase \"$1\" in\n"
                f"  rev-parse) printf '%s\\n' '{checkout_sha}' ;;\n"
                f"  cat-file) printf '%b\\n' 'tree test-tree\\n{headers}\\n\\nMessage' ;;\n"
                f"  fetch) exit {fetch_code} ;;\n"
                "  *) exit 97 ;;\nesac\n"
            )
            (root / "tools/ci").mkdir(parents=True)
            (root / "tools/ci/development-checks.py").write_text("import sys\nprint('args=' + ' '.join(sys.argv[1:]))\n")
            for stub in ("bin/gh", "bin/git"):
                (root / stub).chmod(0o755)
            env = dict(os.environ, PATH=f"{root / 'bin'}:{os.environ['PATH']}", GH_TOKEN="x", GH_REPO="o/r",
                       EVENT_NAME=event, SOURCE_REF=ref, PR_BASE_SHA=pr_base, PR_HEAD_SHA=pr_head, GITHUB_SHA=sha,
                       GITHUB_RUN_ATTEMPT=str(attempt),
                       GITHUB_OUTPUT=str(root / "out"), GITHUB_STEP_SUMMARY=str(root / "summary"))
            result = subprocess.run(["bash", "-e", "-c", script], cwd=root, env=env, capture_output=True, text=True)
            if expect_rejected:
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(expect_rejected, result.stderr)
                self.assertFalse((root / "out").exists(), "invalid comparison must emit no selection")
                return None
            self.assertEqual(result.returncode, 0, result.stderr)
            lines = (root / "out").read_text().splitlines()
            args = next(line.removeprefix("args=") for line in lines if line.startswith("args=")).split()
            emitted_base = next(line.removeprefix("base=") for line in lines if line.startswith("base="))
            given_base = args[args.index("--base") + 1]
            self.assertEqual(emitted_base, given_base if given_base != "--head" else "")
            return args[args.index("--base") + 1] if args[args.index("--base") + 1] != "--head" else "", args

    def test_selector_step_picks_only_a_verified_source(self):
        good, other = "a" * 40, "b" * 40
        for ref in ("refs/heads/develop", "refs/heads/main"):
            base, args = self.run_selector("push", ref, gh_out=good)
            self.assertEqual(base, good, ref)
            self.assertEqual("--website" in args, ref.endswith("develop") and "--no-website" not in args)
            self.assertEqual(self.run_selector("push", ref, gh_out=good, fetch_code=1)[0], "", ref)
            self.assertEqual(self.run_selector("push", ref, gh_out="", gh_code=1)[0], "", ref)
            self.assertEqual(self.run_selector("push", ref, gh_out="not-a-sha")[0], "", ref)
        self.assertEqual(self.run_selector("push", "refs/heads/feature", gh_out=good)[0], "")
        self.assertEqual(self.run_selector("pull_request", "refs/pull/7/merge", gh_out=good, pr_base=good)[0], good)
        self.assertEqual(self.run_selector("pull_request", "refs/pull/7/merge", gh_out=other, pr_base=good)[0], "")
        self.assertEqual(self.run_selector("pull_request", "refs/pull/7/merge", gh_out="", gh_code=1, pr_base=good)[0], "")
        self.run_selector("pull_request", "refs/pull/7/merge", gh_out=good, pr_base="bad",
                          expect_rejected="does not match the recorded PR base and head")
        self.assertEqual(self.run_selector("pull_request", "refs/pull/7/merge", gh_out=good, pr_base=good, fetch_code=1)[0], "")

    def test_reruns_keep_the_event_comparison_and_refuse_different_trees(self):
        base, head, moved = "a" * 40, "d" * 40, "e" * 40
        expected = self.run_selector("pull_request", "refs/pull/7/merge", gh_out=base, pr_base=base)
        for attempt in (2, 3):
            with self.subTest(attempt=attempt):
                self.assertEqual(self.run_selector("pull_request", "refs/pull/7/merge", gh_out=base,
                                                   pr_base=base, attempt=attempt), expected)
                self.run_selector("pull_request", "refs/pull/7/merge", pr_base=base, attempt=attempt,
                                  checkout_sha=moved, expect_rejected="does not match the immutable")
                for parents in ((moved, head), (base, moved), (base,), (base, head, moved)):
                    self.run_selector("pull_request", "refs/pull/7/merge", pr_base=base, attempt=attempt,
                                      parents=parents, expect_rejected="does not match the recorded PR base and head")

    @unittest.skipUnless(shutil.which("jq"), "jq is required to run the GitHub Actions proof step")
    def test_stack_race_scope_requires_all_shards_from_one_successful_attempt(self):
        workflow = (SCRIPT.parents[2] / ".github/workflows/ci.yml").read_text()
        step = workflow.split("      - name: Verify full race on the PR base\n", 1)[1]
        body = step.split("        run: |\n", 1)[1].split("\n      - ", 1)[0]
        script = "\n".join(line[10:] for line in body.splitlines())
        complete = [{"name": f"Go race ({i})", "conclusion": "success"} for i in range(12)]
        skipped = complete[:-1] + [{"name": "Go race (11)", "conclusion": "skipped"}]
        for label, attempt, attempt_jobs, verified in [
            ("all shards passed", 1, complete, True),
            ("missing shard", 1, complete[:-1], False),
            ("skipped shard", 1, skipped, False),
            ("jobs API unavailable", 1, None, False),
            ("only earlier attempt passed", 2, complete[:-1], False),
        ]:
            with self.subTest(label=label), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                stub = root / "gh"
                stub.write_text(
                    "#!/bin/sh\n"
                    "[ \"$1\" = api ] || exit 97\n"
                    "case \"$2\" in\n"
                    "  */actions/workflows/ci.yml/runs?*) jq -r \"$4\" runs.json ;;\n"
                    "  */actions/runs/42/attempts/1/jobs?*) cat attempt1.json ;;\n"
                    "  */actions/runs/42/attempts/2/jobs?*) cat attempt2.json ;;\n"
                    "  *) exit 98 ;;\n"
                    "esac\n"
                )
                stub.chmod(0o755)
                (root / "runs.json").write_text(json.dumps({"workflow_runs": [
                    {"head_branch": "develop", "id": 42, "run_attempt": attempt}
                ]}))
                if attempt_jobs is not None:
                    (root / f"attempt{attempt}.json").write_text(json.dumps({"jobs": attempt_jobs}))
                if attempt == 2:
                    (root / "attempt1.json").write_text(json.dumps({"jobs": complete}))
                output, summary = root / "output", root / "summary"
                output.touch()
                summary.touch()
                env = dict(os.environ, PATH=f"{root}:{os.environ['PATH']}", GH_TOKEN="fixture", GH_REPO="o/r",
                           QUALIFIED_BASE="a" * 40, GITHUB_OUTPUT=str(output), GITHUB_STEP_SUMMARY=str(summary))
                subprocess.run(["bash", "-c", script], cwd=root, env=env, check=True, timeout=5)
                self.assertEqual(output.read_text(), "verified=true\n" if verified else "")
                self.assertEqual("no complete race proof" in summary.read_text(), not verified)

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
        self.assertIn("    needs: [changes, static, linux, qualification, native-smoke]", gate)
        self.assertNotIn("continue-on-error", gate)
        return gate.split("        run: |\n", 1)[1]

    def test_validation_accepts_skipped_tests_only_for_documentation(self):
        script = self.gate()
        full = dict(CHANGES_RESULT="success", STATIC_RESULT="success", LINUX_RESULT="success",
                    QUALIFICATION_RESULT="success", NATIVE_RESULT="success", DOCS_ONLY="false",
                    RACE_PACKAGES="", RACE_SHARDS="")
        skipped = dict(LINUX_RESULT="skipped", QUALIFICATION_RESULT="skipped", NATIVE_RESULT="skipped")

        def accepted(env):
            return subprocess.run(["bash", "-e", "-c", script], env=env).returncode == 0

        self.assertTrue(accepted(full))
        self.assertTrue(accepted(full | skipped | dict(DOCS_ONLY="true")))
        self.assertFalse(accepted(full | skipped))
        self.assertFalse(accepted(full | skipped | dict(DOCS_ONLY="")))
        for docs in ("false", "true"):
            env = full | dict(DOCS_ONLY=docs) | (skipped if docs == "true" else {})
            for family in ("CHANGES_RESULT", "STATIC_RESULT", "LINUX_RESULT", "QUALIFICATION_RESULT", "NATIVE_RESULT"):
                for status in ("failure", "cancelled", "skipped", "", "unknown", "success"):
                    with self.subTest(docs=docs, family=family, status=status):
                        self.assertEqual(accepted(env | {family: status}), status == env[family])

if __name__ == "__main__":
    unittest.main()
