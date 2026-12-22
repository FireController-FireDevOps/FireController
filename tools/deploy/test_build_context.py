"""Every file the Dockerfile copies from the build context must reach the build.

deploy.py builds from a git archive of its CONTEXT paths, and .dockerignore is an
allowlist, so a new COPY source needs both. CI's container job only exercises
.dockerignore, so this keeps the local deploy path in step with the Dockerfile.
"""

import fnmatch
from functools import cache
import unittest
from pathlib import Path

import deploy

REPO = Path(__file__).resolve().parents[2]


def logical_lines(text):
    combined = ""
    for raw in text.splitlines():
        if not raw.strip() or raw.lstrip().startswith("#"):
            continue
        line = raw.rstrip()
        if line.endswith("\\"):
            combined += line[:-1]
            continue
        yield combined + line
        combined = ""
    if combined:
        raise ValueError("unterminated Dockerfile continuation")


def copy_sources(text=None):
    if text is None:
        text = (REPO / "Dockerfile").read_text(encoding="utf-8")
    sources = []
    for line in logical_lines(text):
        words = line.split()
        if not words or words[0].upper() not in ("COPY", "ADD"):
            continue
        args = [w for w in words[1:] if not w.startswith("--")]
        if any(w.startswith("--from") for w in words[1:]):
            continue
        sources.extend(a.rstrip("/") for a in args[:-1])
    return sources


def covered_by_context(path):
    return any(path == c or path.startswith(c.rstrip("/") + "/") for c in deploy.CONTEXT)


def matches_path_or_parent(path, pattern):
    """Match the literal, segment-glob and whole-segment ** rules used here."""
    parts, rule = path.split("/"), pattern.split("/")

    @cache
    def matches(i, j):
        if j == len(rule):
            return True  # The rule matched the path or one of its parents.
        if rule[j] == "**":
            return matches(i, j + 1) or (i < len(parts) and matches(i + 1, j))
        return (
            i < len(parts)
            and fnmatch.fnmatchcase(parts[i], rule[j])
            and matches(i + 1, j + 1)
        )

    return matches(0, 0)


def allowed_by_dockerignore(path, text=None):
    if text is None:
        text = (REPO / ".dockerignore").read_text(encoding="utf-8")
    allowed = False
    for raw in text.splitlines():
        rule = raw.strip()
        if not rule or rule.startswith("#"):
            continue
        negate = rule.startswith("!")
        pattern = rule[1:] if negate else rule
        if matches_path_or_parent(path, pattern.strip("/")):
            allowed = negate
    return allowed


class BuildContext(unittest.TestCase):
    def test_continued_copy_and_add_include_each_local_source(self):
        dockerfile = "\n".join((
            "COPY go.mod \\",
            "  # comment between continuation lines",
            "  go.sum ./",
            "ADD LICENSE \\",
            "  NOTICE ./",
            "COPY --from=builder /artifact \\",
            "  /destination",
        ))
        self.assertEqual(copy_sources(dockerfile), ["go.mod", "go.sum", "LICENSE", "NOTICE"])

    def test_dockerignore_uses_segments_and_last_matching_rule(self):
        rules = "**\n!tools/*.py\n!lib/**\n**/build-cache\n"
        self.assertTrue(allowed_by_dockerignore("tools/a.py", rules))
        self.assertFalse(allowed_by_dockerignore("tools/sub/a.py", rules))
        self.assertTrue(allowed_by_dockerignore("lib/a.py", rules))
        self.assertTrue(allowed_by_dockerignore("lib/sub/a.py", rules))
        self.assertFalse(allowed_by_dockerignore("lib/sub/build-cache/a.py", rules))

    def test_dockerfile_sources_reach_the_build(self):
        sources = copy_sources()
        self.assertIn("LICENSE", sources)
        for source in sources:
            with self.subTest(source=source):
                self.assertTrue((REPO / source).exists(), "Dockerfile copies a missing path")
                self.assertTrue(covered_by_context(source), "add it to CONTEXT in tools/deploy/deploy.py")
                self.assertTrue(allowed_by_dockerignore(source), "allow it in .dockerignore")


if __name__ == "__main__":
    unittest.main()
