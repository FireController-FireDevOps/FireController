import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


SCRIPT = Path(__file__).resolve().parent / "check-event-merge.sh"
REFUSED = "use a fresh PR event"


def git_environment():
    return dict({k: v for k, v in os.environ.items() if not k.startswith("GIT_")},
                GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")


def git(root, *args, env=None):
    return subprocess.run(["git", *args], cwd=root, check=True, capture_output=True, text=True,
                          env=git_environment() if env is None else env).stdout.strip()


@unittest.skipUnless(shutil.which("git"), "git is required")
class TestCheckEventMerge(unittest.TestCase):
    """23 Dec 2026, #228: GitHub kept a test merge on the old stack parent after
    the PR moved onto main, whose merge commit had the same tree."""

    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.root = Path(self.directory.name)
        self.repo = self.root / "repo"
        self.repo.mkdir()
        self.env = dict(git_environment(), GIT_AUTHOR_NAME="t", GIT_AUTHOR_EMAIL="t@example.invalid",
                        GIT_COMMITTER_NAME="t", GIT_COMMITTER_EMAIL="t@example.invalid",
                        GIT_AUTHOR_DATE="2026-12-23T00:00:00Z", GIT_COMMITTER_DATE="2026-12-23T00:00:00Z")
        git(self.repo, "init", "-q", env=self.env)
        self.main = self.commit("main.txt", "main\n")              # main before the parent merged
        self.parent = self.commit("parent.txt", "parent\n")        # the stack parent's head
        self.head = self.commit("child.txt", "child\n")            # the PR head, on the parent
        tree = lambda sha: git(self.repo, "rev-parse", f"{sha}^{{tree}}")
        # main after the parent merged: a merge commit with the parent's tree.
        self.live = git(self.repo, "commit-tree", tree(self.parent), "-p", self.main, "-p", self.parent,
                        "-m", "merge parent", env=self.env)
        # GitHub's stale test merge: the head merged onto the old parent.
        self.stale = git(self.repo, "commit-tree", tree(self.head), "-p", self.parent, "-p", self.head,
                         "-m", "stale merge", env=self.env)
        self.fresh = git(self.repo, "commit-tree", tree(self.head), "-p", self.live, "-p", self.head,
                         "-m", "fresh merge", env=self.env)
        # The fake gh answers compare reads from the real repository.
        stub = self.root / "bin" / "gh"
        stub.parent.mkdir()
        stub.write_text(
            "#!/bin/bash\n"
            'printf "%s\\n" "$*" >> "$CALLS"\n'
            '[ "$FAIL_GH" = 1 ] && exit 1\n'
            '[ "$1" = api ] || exit 97\n'
            'path="${2%%\\?*}"; range="${path#repos/o/r/compare/}"\n'
            '[ "$range" != "$path" ] || exit 97\n'
            'base="${range%%...*}"; head="${range#*...}"\n'
            'cd "$REPO"\n'
            'echo "$base $(git rev-parse "$base^{tree}") ${MERGE_BASE_OVERRIDE:-$(git merge-base "$base" "$head")}"\n'
        )
        stub.chmod(0o755)

    def tearDown(self):
        self.directory.cleanup()

    def commit(self, name, content):
        (self.repo / name).write_text(content)
        git(self.repo, "add", name, env=self.env)
        git(self.repo, "commit", "-q", "-m", name, env=self.env)
        return git(self.repo, "rev-parse", "HEAD")

    def check(self, merge, base, head=None, fail_gh=False, merge_base_override=""):
        calls = self.root / "calls"
        calls.write_text("")
        env = dict(self.env, PATH=f"{self.root / 'bin'}:{os.environ['PATH']}", GITHUB_SHA=merge,
                   PR_BASE_SHA=base, PR_HEAD_SHA=head or self.head, GH_REPO="o/r", GH_TOKEN="fixture",
                   CALLS=str(calls), REPO=str(self.repo), FAIL_GH="1" if fail_gh else "0", MERGE_BASE_OVERRIDE=merge_base_override)
        result = subprocess.run(["bash", str(SCRIPT)], cwd=self.repo, env=env, capture_output=True,
                                text=True, timeout=20)
        return result, calls.read_text()

    def test_current_merge_passes_without_github(self):
        result, calls = self.check(self.fresh, self.live)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(calls, "")

    def test_stale_merge_with_identical_content_passes(self):
        result, calls = self.check(self.stale, self.live)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("same comparison", result.stdout)
        self.assertEqual(calls.count("api repos/o/r/compare/"), 2)

    def test_base_that_changed_content_is_refused(self):
        git(self.repo, "checkout", "-q", "--detach", self.live, env=self.env)
        moved = self.commit("main.txt", "main moved on\n")
        result, _ = self.check(self.stale, moved)
        self.assertEqual(result.returncode, 1)
        self.assertIn(REFUSED, result.stderr)

    def test_same_tree_with_another_merge_base_is_refused(self):
        # The base gained a commit the head also has, then put the tree back:
        # same tree as the old parent, but a different merge base.
        git(self.repo, "checkout", "-q", "--detach", self.parent, env=self.env)
        shared = self.commit("shared.txt", "shared\n")
        git(self.repo, "checkout", "-q", "--detach", shared, env=self.env)
        head = self.commit("child.txt", "child\n")
        git(self.repo, "checkout", "-q", "--detach", shared, env=self.env)
        git(self.repo, "rm", "-q", "shared.txt", env=self.env)
        git(self.repo, "commit", "-q", "-m", "revert", env=self.env)
        base = git(self.repo, "rev-parse", "HEAD")
        tree = git(self.repo, "rev-parse", f"{head}^{{tree}}")
        stale = git(self.repo, "commit-tree", tree, "-p", self.parent, "-p", head, "-m", "stale", env=self.env)
        result, _ = self.check(stale, base, head=head)
        self.assertEqual(result.returncode, 1)
        self.assertIn(REFUSED, result.stderr)

    def test_same_reported_base_but_multiple_real_bases_is_refused(self):
        # Two independent changes A and B, then independent merges with the
        # same parents: new base deliberately reverts B while head retains B.
        # The old base A and new base have equal trees, but a criss-cross
        # comparison with head has both A and B as best common ancestors.
        git(self.repo, "checkout", "-q", "--detach", self.main, env=self.env)
        a = self.commit("a.txt", "A\n")
        git(self.repo, "checkout", "-q", "--detach", self.main, env=self.env)
        b = self.commit("b.txt", "B\n")
        git(self.repo, "checkout", "-q", "--detach", a, env=self.env)
        git(self.repo, "merge", "-q", "--no-ff", "-m", "merge B", b, env=self.env)
        head = self.commit("child.txt", "head\n")
        tree = lambda sha: git(self.repo, "rev-parse", f"{sha}^{{tree}}")
        base = git(self.repo, "commit-tree", tree(a), "-p", b, "-p", a,
                   "-m", "merge A but revert B", env=self.env)
        self.assertEqual(tree(a), tree(base))
        self.assertEqual(git(self.repo, "merge-base", "--all", a, head), a)
        self.assertEqual(set(git(self.repo, "merge-base", "--all", base, head).splitlines()), {a, b})
        # Actual Git merges differ even though the provider might report A
        # (a true but non-unique merge base) for both comparisons.
        git(self.repo, "checkout", "-q", "--detach", a, env=self.env)
        git(self.repo, "merge", "-q", "--no-ff", "-m", "old comparison", head, env=self.env)
        old_merge_tree = tree("HEAD")
        git(self.repo, "checkout", "-q", "--detach", base, env=self.env)
        git(self.repo, "merge", "-q", "--no-ff", "-m", "new comparison", head, env=self.env)
        new_merge_tree = tree("HEAD")
        self.assertNotEqual(old_merge_tree, new_merge_tree)
        stale = git(self.repo, "commit-tree", old_merge_tree, "-p", a, "-p", head,
                    "-m", "stale", env=self.env)
        result, calls = self.check(stale, base, head=head, merge_base_override=a)
        self.assertEqual(calls.count("api repos/o/r/compare/"), 2)
        self.assertEqual(result.returncode, 1)
        self.assertIn(REFUSED, result.stderr)

    def test_shallow_nonendpoint_proof_is_refused(self):
        # Shallow markers may hide additional ancestors even when the visible
        # graph's merge-base happens to be unique.
        (self.repo / ".git" / "shallow").write_text(self.main + "\n")
        result, _ = self.check(self.stale, self.live)
        self.assertEqual(result.returncode, 1)
        self.assertIn(REFUSED, result.stderr)
        exact, calls = self.check(self.fresh, self.live)
        self.assertEqual(exact.returncode, 0, exact.stderr)
        self.assertEqual(calls, "")

    def test_other_head_or_unreadable_proof_is_refused(self):
        for args in ({"head": self.parent}, {"fail_gh": True}):
            result, _ = self.check(self.stale, self.live, **args)
            self.assertEqual(result.returncode, 1, args)
            self.assertIn(REFUSED, result.stderr)


if __name__ == "__main__":
    unittest.main()
