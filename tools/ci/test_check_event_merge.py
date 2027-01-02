import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch


SCRIPT = Path(__file__).resolve().parent / "check-event-merge.sh"
REFUSED = "use a fresh PR event"


def fixture_env():
    return {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}


def git_env():
    return dict(fixture_env(), GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")


def git(root, *args, env=None):
    return subprocess.run(["git", *args], cwd=root, check=True, capture_output=True, text=True,
                          env=git_env() if env is None else env).stdout.strip()


@unittest.skipUnless(shutil.which("git"), "git is required")
class TestCheckEventMerge(unittest.TestCase):
    """23 Dec 2026, #228: GitHub kept a test merge on the old stack parent after
    the PR moved onto main, whose merge commit had the same tree."""

    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.root = Path(self.directory.name)
        self.repo = self.root / "repo"
        self.repo.mkdir()
        self.env = dict(git_env(), GIT_AUTHOR_NAME="t", GIT_AUTHOR_EMAIL="t@example.invalid",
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

    def tearDown(self):
        self.directory.cleanup()

    def commit(self, name, content):
        (self.repo / name).write_text(content)
        git(self.repo, "add", name, env=self.env)
        git(self.repo, "commit", "-q", "-m", name, env=self.env)
        return git(self.repo, "rev-parse", "HEAD")

    def check(self, merge, base, head=None, origin=None):
        """Run in a shallow checkout of the merge commit, as the CI job does."""
        with tempfile.TemporaryDirectory(dir=self.root) as directory:
            checkout = Path(directory)
            git(checkout, "init", "-q", env=self.env)
            git(checkout, "remote", "add", "origin", self.repo.as_uri(), env=self.env)
            git(checkout, "fetch", "-q", "--no-tags", "--depth=1", "origin", merge, env=self.env)
            git(checkout, "checkout", "-q", "--detach", merge, env=self.env)
            self.assertEqual(git(checkout, "rev-parse", "--is-shallow-repository", env=self.env), "true")
            if origin is not None:
                git(checkout, "remote", "set-url", "origin", origin, env=self.env)
            env = dict(self.env, GITHUB_SHA=merge, PR_BASE_SHA=base, PR_HEAD_SHA=head or self.head)
            return subprocess.run(["bash", str(SCRIPT)], cwd=checkout, env=env, capture_output=True,
                                  text=True, timeout=20)

    def assert_refused(self, result):
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn(REFUSED, result.stderr)

    def test_inherited_repository_settings_do_not_redirect_reads(self):
        with patch.dict(os.environ, GIT_DIR=str(self.root / "absent"), GIT_WORK_TREE="/elsewhere"):
            self.assertEqual(git(self.repo, "rev-parse", "--show-toplevel"), str(self.repo.resolve()))
            self.assertFalse(any(key.startswith("GIT_") for key in fixture_env()))

    def test_user_signing_policy_does_not_affect_the_fixture(self):
        with tempfile.TemporaryDirectory() as home, patch.dict(os.environ, HOME=home, XDG_CONFIG_HOME=home):
            (Path(home) / ".gitconfig").write_text("[commit]\n    gpgSign = true\n")
            self.assertEqual(git(self.repo, "config", "--default", "false", "--bool", "commit.gpgSign"), "false")
            self.assertEqual(self.env["GIT_CONFIG_NOSYSTEM"], "1")
            self.assertEqual(self.env["GIT_CONFIG_GLOBAL"], os.devnull)

    def test_current_merge_passes_without_a_fetch(self):
        result = self.check(self.fresh, self.live, origin="/nonexistent")
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_stale_merge_with_identical_content_passes(self):
        result = self.check(self.stale, self.live)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("same comparison", result.stdout)

    def test_base_that_changed_content_is_refused(self):
        git(self.repo, "checkout", "-q", "--detach", self.live, env=self.env)
        moved = self.commit("main.txt", "main moved on\n")
        self.assert_refused(self.check(self.stale, moved))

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
        self.assert_refused(self.check(stale, base, head=head))

    def test_same_tree_with_a_second_merge_base_is_refused(self):
        # Crossed merges: the head merged B into A, the new base merged A into
        # B and reverted B. A's tree equals the new base's, and A is a merge
        # base of the head with both, but the new base also shares B.
        git(self.repo, "checkout", "-q", "--detach", self.main, env=self.env)
        b = self.commit("b.txt", "B\n")
        git(self.repo, "checkout", "-q", "--detach", self.main, env=self.env)
        a = self.commit("a.txt", "A\n")
        git(self.repo, "merge", "-q", "--no-ff", "-m", "merge B", b, env=self.env)
        head = self.commit("child.txt", "child\n")
        tree = lambda sha: git(self.repo, "rev-parse", f"{sha}^{{tree}}")
        base = git(self.repo, "commit-tree", tree(a), "-p", b, "-p", a, "-m", "revert B", env=self.env)

        def merged(onto):
            git(self.repo, "checkout", "-q", "--detach", onto, env=self.env)
            git(self.repo, "merge", "-q", "--no-ff", "-m", "test merge", head, env=self.env)
            return tree("HEAD")

        self.assertEqual(git(self.repo, "merge-base", "--all", a, head), a)
        self.assertEqual(set(git(self.repo, "merge-base", "--all", base, head).split()), {a, b})
        self.assertNotEqual(merged(a), merged(base))
        stale = git(self.repo, "commit-tree", merged(a), "-p", a, "-p", head, "-m", "stale", env=self.env)
        self.assert_refused(self.check(stale, base, head=head))

    def test_other_head_or_unreadable_history_is_refused(self):
        self.assert_refused(self.check(self.stale, self.live, head=self.parent))
        self.assert_refused(self.check(self.stale, self.live, origin="/nonexistent"))

    def test_shallow_nonendpoint_proof_is_refused(self):
        # Depth two still exposes the expected common parent, but the
        # helper cannot prove uniqueness from that partial history.
        self.env["REAL_GIT"] = shutil.which("git")
        wrapper = self.root / "git"
        wrapper.write_text("""#!/bin/sh
if [ "$1" = -C ] && [ "$3" = fetch ]; then
  history=$2
  shift 3
  exec "$REAL_GIT" -C "$history" fetch --depth=2 "$@"
fi
exec "$REAL_GIT" "$@"
""")
        wrapper.chmod(0o700)
        self.env["PATH"] = str(self.root) + os.pathsep + self.env["PATH"]
        result = self.check(self.stale, self.live)
        self.assertEqual(result.returncode, 1)
        self.assertIn(REFUSED, result.stderr)
        exact = self.check(self.fresh, self.live)
        self.assertEqual(exact.returncode, 0, exact.stderr)
        self.assertNotIn("same comparison", exact.stdout)


if __name__ == "__main__":
    unittest.main()
