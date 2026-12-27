#!/usr/bin/env python3
"""List tests in a ref, or added by a stack slice, that develop does not have.

Tests are matched by name. See README.md in this folder for use and limits.
"""

import re
import subprocess
import sys

PATTERN = r"^func (Test|Fuzz)[A-Za-z0-9_]*\(|^[[:blank:]]*(async )?def test"
# A modifier argument may itself contain the apparent ")(" boundary.
NAME = re.compile(r"^func (\w+)\(|^\s*(?:async )?def (test\w*)")
JS_CALL = re.compile(r"^[ \t]*(?:it|test)(?:\.(each|skipIf))?\(", re.MULTILINE)


def quoted_end(line, start):
    """Find a quoted literal's end, keeping raw escape spelling."""
    quote = line[start]
    index = start + 1
    while index < len(line):
        if line[index] == "\\":
            index += 2
        elif line[index] == quote:
            return index
        else:
            index += 1
    return None


def regex_end(line, start):
    """Return the end of a single-line JS regex literal, including flags."""
    in_class = False
    index = start + 1
    while index < len(line):
        char = line[index]
        if char == "\\":
            index += 2
            continue
        if char == "[":
            in_class = True
        elif char == "]":
            in_class = False
        elif char == "/" and not in_class:
            index += 1
            while index < len(line) and line[index].isalpha():
                index += 1
            return index
        index += 1
    return None


# Regex literals can begin an operand, but '/' between operands is division.
# These expression-leading keywords matter inside nested modifier arguments.
REGEX_PREFIX_WORDS = {"return", "throw", "case", "delete", "void", "typeof",
                      "new", "in", "instanceof", "yield", "await"}


def modifier_end(line, start):
    """Find the matching modifier ')' without consuming literal delimiters."""
    closing = {"(": ")", "[": "]", "{": "}"}
    stack = [")"]
    expect_operand = True
    member_name = False
    while start < len(line):
        char = line[start]
        if char.isspace():
            start += 1
            continue
        if char in "'\"`":
            end = quoted_end(line, start)
            if end is None:
                return None
            start = end + 1
            expect_operand = False
            member_name = False
            continue
        if line.startswith("/*", start):
            end = line.find("*/", start + 2)
            if end == -1:
                return None
            start = end + 2
            continue
        if line.startswith("//", start):
            start = line.find("\n", start)
            if start == -1:
                return None
            continue
        if char == "/" and expect_operand:
            end = regex_end(line, start)
            if end is None:
                return None
            start = end
            expect_operand = False
            member_name = False
            continue
        if char.isalnum() or char in "_$":
            end = start + 1
            while end < len(line) and (line[end].isalnum() or line[end] in "_$"):
                end += 1
            expect_operand = not member_name and line[start:end] in REGEX_PREFIX_WORDS
            member_name = False
            start = end
            continue
        if line.startswith(("++", "--"), start):
            # Prefix operators still expect an operand; postfix ones do not.
            start += 2
            continue
        if char == "!" and not line.startswith("!=", start):
            # Prefix negation needs an operand; TS postfix non-null assertion
            # leaves a completed operand, so a following slash is division.
            member_name = False
            start += 1
            continue
        if line.startswith("...", start):
            # Spread begins an operand, unlike a single property-access dot.
            expect_operand = True
            member_name = False
            start += 3
            continue
        member_name = char == "."
        if char in closing:
            stack.append(closing[char])
            expect_operand = True
        elif char in closing.values():
            if char != stack.pop():
                return None
            if not stack:
                return start
            expect_operand = False
        else:
            # Operators and separators can precede a new operand; a property
            # access dot cannot. Division itself expects a right operand.
            expect_operand = not member_name
        start += 1
    return None


def js_name(source, match):
    start = match.end()
    if match[1]:
        end = modifier_end(source, start)
        if end is None:
            return None
        start = end + 1
        while start < len(source) and source[start].isspace():
            start += 1
        if not source.startswith("(", start):
            return None
        start += 1
    while start < len(source) and source[start].isspace():
        start += 1
    if start == len(source) or source[start] not in "'\"`":
        return None
    end = quoted_end(source, start)
    return source[start + 1:end] if end is not None and end > start + 1 else None


# Pathspecs are rooted at the selected repository, not the caller's cwd.
GO_PY_FILES = (":(top,glob)**/*_test.go", ":(top,glob)**/*.py")
JS_FILES = tuple(":(top,glob)**/*.test." + ext for ext in ("ts", "tsx", "mjs"))


def git(*args, allowed=(0,)):
    result = subprocess.run(["git", *args], capture_output=True, text=True)
    if result.returncode not in allowed:
        sys.exit(f"git {args[0]} failed: {result.stderr.strip()}")
    return result.stdout


def js_title_key(title):
    """Compare literal values while retaining the source spelling for display."""
    escapes = {"b": "\b", "f": "\f", "n": "\n", "r": "\r", "t": "\t", "v": "\v", "0": "\0"}

    def decode(match):
        code = match[1]
        if len(code) == 1:
            return escapes.get(code, code)
        point = int(code[1:].strip("{}"), 16)
        return chr(point) if point <= 0x10ffff else match[0]

    value = re.sub(r"\\(u\{[0-9a-fA-F]{1,6}\}|u[0-9a-fA-F]{4}|x[0-9a-fA-F]{2}|.)", decode, title)
    # JavaScript strings compare UTF-16 code units. Join escaped pairs,
    # retaining lone surrogates and leaving the display spelling alone.
    return value.encode("utf-16-le", "surrogatepass").decode("utf-16-le", "surrogatepass")


def names(ref):
    git("rev-parse", "--verify", "--quiet", ref + "^{commit}")
    # git grep exits 1 when nothing matches.
    output = git("grep", "--no-color", "--no-line-number", "--no-column", "-hE", PATTERN, ref, "--", *GO_PY_FILES, allowed=(0, 1))
    found = {}
    for line in output.splitlines():
        match = NAME.search(line)
        if match:
            name = match[1] or match[2]
            found.setdefault(name, name)
    # A modifier or title can span lines. Read each matching blob on its
    # own so an unfinished call can never consume text from the next file.
    blobs = git("grep", "--no-color", "--full-name", "-lzE", r"^[[:blank:]]*(it|test)(\.(each|skipIf))?\(",
                ref, "--", *JS_FILES, allowed=(0, 1))
    for blob in blobs.split("\0"):
        if blob:
            source = git("cat-file", "blob", blob)
            for call in JS_CALL.finditer(source):
                if name := js_name(source, call):
                    found.setdefault(js_title_key(name), name)
    return found


def main(refs):
    refs = refs or ["origin/main"]
    develop = names("origin/develop")
    if len(refs) == 1:
        added = [(refs[0], names(refs[0]))]
    else:
        added = []
        for base, head in zip(refs, refs[1:]):
            previous = names(git("merge-base", base, head).strip())
            added.append((head, {k: v for k, v in names(head).items() if k not in previous}))
    for head, tests in added:
        missing = sorted(tests[key] for key in tests.keys() - develop.keys())
        print(f"{head}: {len(tests)} tests, {len(missing)} not on develop")
        for name in missing:
            print("  " + name)


if __name__ == "__main__":
    main(sys.argv[1:])
