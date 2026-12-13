import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


SCRIPT = Path(__file__).resolve().with_name("publish-stack.py")


class PublishStackTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name)
        self.local = root / "work"
        self.local.mkdir()
        self.remote = root / "origin.git"
        self.env = dict(
            os.environ,
            GIT_ALLOW_PROTOCOL="file",
            GIT_CONFIG_GLOBAL=os.devnull,
            GIT_CONFIG_NOSYSTEM="1",
        )
        self.git("-c", "init.templateDir=", "init", "-q", "-b", "parent")
        self.git("-c", "init.templateDir=", "init", "-q", "--bare", str(self.remote))
        self.git("config", "user.name", "CI fixture")
        self.git("config", "user.email", "ci@example.invalid")
        self.remote_git("config", "core.logAllRefUpdates", "true")
        self.git("remote", "add", "origin", str(self.remote))
        self.old_parent = self.commit("parent.txt", "parent start")
        self.git("switch", "-qc", "child")
        self.old_child = self.commit("child.txt", "child start")
        self.git("push", "-q", "origin", "parent", "child")

    def git(self, *args):
        result = subprocess.run(
            ["git", *args], cwd=self.local, env=self.env,
            capture_output=True, text=True, check=True, timeout=15,
        )
        return result.stdout.strip()

    def remote_git(self, *args):
        return self.git("--git-dir", str(self.remote), *args)

    def commit(self, path, body):
        (self.local / path).write_text(body, encoding="utf-8")
        self.git("add", path)
        self.git("commit", "-qm", body)
        return self.git("rev-parse", "HEAD")

    def prepare_stack(self):
        self.git("switch", "-q", "parent")
        self.commit("parent.txt", "first parent fix")
        parent = self.commit("parent.txt", "final parent fix")
        self.git("switch", "-q", "child")
        self.git("merge", "--no-edit", "parent")
        self.commit("child.txt", "first child fix")
        child = self.commit("child.txt", "final child fix")
        return parent, child

    def published_heads(self):
        return tuple(
            self.remote_git("rev-parse", f"refs/heads/{branch}")
            for branch in ("parent", "child")
        )

    def publish(self, *args):
        return subprocess.run(
            [sys.executable, str(SCRIPT), *args], cwd=self.local, env=self.env,
            capture_output=True, text=True, timeout=15,
        )

    def test_plan_is_read_only_and_publish_updates_each_final_head_once(self):
        parent, child = self.prepare_stack()
        result = self.publish("origin", "parent", "child")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("--atomic", result.stdout)
        self.assertIn(f"{parent}:refs/heads/parent", result.stdout)
        self.assertIn(f"{child}:refs/heads/child", result.stdout)
        self.assertEqual(self.published_heads(), (self.old_parent, self.old_child))

        result = self.publish("--push", "origin", "parent", "child")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.published_heads(), (parent, child))
        for branch, old, new in (
            ("parent", self.old_parent, parent),
            ("child", self.old_child, child),
        ):
            ref = f"refs/heads/{branch}"
            self.assertEqual(
                self.remote_git("reflog", "show", "--format=%H", ref).splitlines(),
                [new, old],
            )
            self.assertEqual(
                self.remote_git("rev-parse", f"{ref}^{{tree}}"),
                self.git("rev-parse", f"{new}^{{tree}}"),
            )

    def test_rejects_missing_parent_and_protected_branch(self):
        self.git("switch", "-q", "parent")
        self.commit("parent.txt", "parent fix missing from child")
        self.git("branch", "main", self.old_parent)
        self.git("push", "-q", "origin", "main")
        self.git("switch", "-q", "child")
        self.commit("child.txt", "independent child fix")

        for parent in ("parent", "main"):
            with self.subTest(parent=parent):
                result = self.publish("--push", "origin", parent, "child")
                self.assertNotEqual(result.returncode, 0, result.stdout)
                self.assertEqual(self.published_heads(), (self.old_parent, self.old_child))
                self.assertEqual(
                    self.remote_git("rev-parse", "refs/heads/main"), self.old_parent,
                )

    def test_rejects_non_fast_forward_with_matching_lease(self):
        self.git("switch", "-q", "parent")
        self.git("update-ref", "refs/heads/child", self.old_parent, self.old_child)

        result = self.publish("--push", "origin", "parent", "child")
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("not a fast-forward", result.stderr)
        self.assertEqual(self.published_heads(), (self.old_parent, self.old_child))

    def test_rejects_parent_present_only_in_replacement_history(self):
        self.git("switch", "-q", "parent")
        parent = self.commit("parent.txt", "prepared parent")
        self.git("switch", "-q", "child")
        child = self.commit("child.txt", "independent child fix")
        self.git("replace", "--graft", child, self.old_child, parent)

        result = self.publish("--push", "origin", "parent", "child")
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("does not contain the prepared head of parent", result.stderr)
        self.assertEqual(self.published_heads(), (self.old_parent, self.old_child))

    def test_stale_lease_rejects_the_entire_transaction(self):
        self.prepare_stack()
        # Rewind the synthetic remote without updating the local tracking ref.
        # Both destinations can still fast-forward, so only the lease detects this move.
        self.remote_git("update-ref", "refs/heads/child", self.old_parent, self.old_child)
        self.assertEqual(self.git("rev-parse", "refs/remotes/origin/child"), self.old_child)

        result = self.publish("--push", "origin", "parent", "child")
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertEqual(self.published_heads(), (self.old_parent, self.old_parent))
