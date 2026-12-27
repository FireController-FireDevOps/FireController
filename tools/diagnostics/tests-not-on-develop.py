#!/usr/bin/env python3
"""List tests in a ref, or added by a stack slice, that develop does not have.

Tests are matched by name. See README.md in this folder for use and limits.
"""

import io
import re
import subprocess
import sys
import tokenize
import unicodedata

GO_NAME = re.compile(
    r'//[^\n]*|/\*.*?(?:\*/|\Z)|`[^`]*(?:`|\Z)|"(?:\\.|[^"\\])*"|\'(?:\\.|[^\'\\])*\''
    r'|^func ((?:Test|Fuzz)\w*)\(', re.MULTILINE | re.DOTALL)
JS_CALL = re.compile(r"(?:it|test)(?![\w$])")
JS_MODIFIER = re.compile(r"[\w$]+")
JS_SIMPLE_MODIFIERS = {"skip", "only", "todo", "concurrent", "sequential", "fails"}
JS_FACTORY_MODIFIERS = {"each", "for", "skipIf", "runIf"}
JS_LINE_END = re.compile(r"[\r\n\u2028\u2029]")


def quoted_end(line, start):
    """Find a quoted literal's end, keeping raw escape spelling."""
    quote = line[start]
    index = start + 1
    while index < len(line):
        if line[index] == "\\":
            index += 3 if line.startswith("\\\r\n", index) else 2
        elif quote != "`" and line[index] in "\r\n":
            return None
        elif quote == "`" and line.startswith("${", index):
            end = modifier_end(line, index + 2, "}")
            if end is None:
                return None
            index = end + 1
        elif line[index] == quote:
            return index
        else:
            index += 1
    return None


def regex_end(line, start):
    """Return the end of a single-line JS regex literal, including flags."""
    in_class = False
    index = start + 1
    while index < len(line) and line[index] not in "\r\n":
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


JSX_OPEN = re.compile(r"<([\w$.:-]+(?=[\s/>])|(?=>))")
JSX_BOUNDARY = re.compile(r"[<{]")


def jsx_end(source, start):
    """Skip a complete JSX element. Text children have no JS delimiters."""
    tag = JSX_OPEN.match(source, start)
    if not tag:
        return None
    pos = tag.end()
    closing = re.compile(r"</" + re.escape(tag[1]) + r"\s*>")
    in_tag = True
    while pos < len(source):
        if not in_tag:
            boundary = JSX_BOUNDARY.search(source, pos)
            if not boundary:
                return None
            pos = boundary.start()
            if match := closing.match(source, pos):
                return match.end()
        if source[pos] == "{":
            end = modifier_end(source, pos + 1, "}", jsx=True)
            if end is None:
                return None
            pos = end + 1
        elif not in_tag:
            pos = jsx_end(source, pos)
            if pos is None:
                return None
        elif source[pos] in "'\"":
            end = source.find(source[pos], pos + 1)
            if end == -1:
                return None
            pos = end + 1
        elif source.startswith("/>", pos):
            return pos + 2
        else:
            in_tag = source[pos] != ">"
            pos += 1
    return None


def js_trivia_end(source, start):
    """Skip whitespace and comments without consuming a following literal."""
    while start < len(source):
        if source[start].isspace():
            start += 1
        elif source.startswith("/*", start):
            end = source.find("*/", start + 2)
            if end == -1:
                return len(source)
            start = end + 2
        elif source.startswith("//", start):
            end = JS_LINE_END.search(source, start + 2)
            if end is None:
                return len(source)
            start = end.start()
        else:
            break
    return start


def js_tokens(line, start, *, jsx=False):
    """Yield code offsets, skipping comments and literal contents."""
    expect_operand = True
    member_name = False
    while start < len(line):
        start = js_trivia_end(line, start)
        if start == len(line):
            return
        char = line[start]
        if jsx and char == "<" and expect_operand:
            end = jsx_end(line, start)
            if end is not None:
                start = end
                expect_operand = member_name = False
                continue
        if char in "'\"`":
            end = quoted_end(line, start)
            if end is None:
                # An apostrophe in JSX text is not a JS string opener.
                # Single and double quotes cannot span a raw line break.
                if char == "`":
                    return
                start += 1
                continue
            start = end + 1
            expect_operand = False
            member_name = False
            continue
        if char == "/" and expect_operand and line[start - 1:start] != "<":
            end = regex_end(line, start)
            if end is not None:
                start = end
                expect_operand = False
                member_name = False
                continue
        yield start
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
        expect_operand = not member_name and char not in ")]}"
        start += 1


def modifier_end(line, start, delimiter=")", *, jsx=False):
    """Find a matching closer without consuming literal delimiters."""
    closing = {"(": ")", "[": "]", "{": "}"}
    stack = [delimiter]
    for pos in js_tokens(line, start, jsx=jsx):
        char = line[pos]
        if char in closing:
            stack.append(closing[char])
        elif char in closing.values():
            if char != stack.pop():
                return None
            if not stack:
                return pos
    return None


def js_name(source, match, *, jsx=False):
    start = js_trivia_end(source, match.end())
    while source.startswith(".", start):
        modifier = JS_MODIFIER.match(source, js_trivia_end(source, start + 1))
        if not modifier:
            return None
        start = js_trivia_end(source, modifier.end())
        if modifier[0] in JS_FACTORY_MODIFIERS:
            if not source.startswith("(", start):
                return None
            end = modifier_end(source, start + 1, jsx=jsx)
            if end is None:
                return None
            start = js_trivia_end(source, end + 1)
        elif modifier[0] not in JS_SIMPLE_MODIFIERS:
            return None
    if not source.startswith("(", start):
        return None
    start = js_trivia_end(source, start + 1)
    if start == len(source) or source[start] not in "'\"`":
        return None
    end = quoted_end(source, start)
    if end is None or end <= start + 1:
        return None
    title = source[start + 1:end]
    # A literal prefix is not a static title when more expression syntax follows.
    following = js_trivia_end(source, end + 1)
    if source[following:following + 1] not in (",", ")"):
        return None
    if source[start] == "`" and any(
        token[0].startswith("$") for token in re.finditer(r"\\.|\$\{", title, re.DOTALL)
    ):
        return None
    return title


JS_FILES = (".test.ts", ".test.tsx", ".test.mjs")


def git(*args):
    result = subprocess.run(["git", *args], capture_output=True, text=True)
    if result.returncode:
        sys.exit(f"git {' '.join(args)} failed: {result.stderr.strip()}")
    return result.stdout


def js_title_key(title):
    """Compare literal values while retaining the source spelling for display."""
    escapes = {"b": "\b", "f": "\f", "n": "\n", "r": "\r", "t": "\t", "v": "\v", "0": "\0"}

    def decode(match):
        code = match[1]
        if code in ("\r\n", "\r", "\n", "\u2028", "\u2029"):
            return ""
        if len(code) == 1:
            return escapes.get(code, code)
        point = int(code[1:].strip("{}"), 16)
        return chr(point) if point <= 0x10ffff else match[0]

    value = re.sub(r"\\(\r\n|\n|u\{[0-9a-fA-F]{1,6}\}|u[0-9a-fA-F]{4}|x[0-9a-fA-F]{2}|.)", decode, title)
    # JavaScript strings compare UTF-16 code units. Join escaped pairs,
    # retaining lone surrogates and leaving the display spelling alone.
    return value.encode("utf-16-le", "surrogatepass").decode("utf-16-le", "surrogatepass")


def sources(ref):
    # Whole blobs preserve lexical context. Use object IDs so newlines in
    # paths cannot split requests, and batch reads across the entire tree.
    entries = []
    for entry in git("ls-tree", "-rz", "--full-tree", ref).split("\0"):
        if not entry.endswith(("_test.go", ".py", *JS_FILES)):
            continue
        meta, path = entry.split("\t", 1)
        mode, kind, oid = meta.split()
        if kind == "blob" and mode.startswith("100"):
            entries.append((path, oid))
    request = "".join(oid + "\n" for _, oid in entries).encode()
    result = subprocess.run(["git", "cat-file", "--batch"], input=request, stdout=subprocess.PIPE, check=True)
    blobs = io.BytesIO(result.stdout)
    for path, oid in entries:
        actual, kind, size = blobs.readline().split()
        if actual.decode() != oid or kind != b"blob":
            sys.exit(f"Unexpected blob for {path}")
        source = blobs.read(int(size))
        if blobs.read(1) != b"\n":
            sys.exit(f"Incomplete blob for {path}")
        encoding = tokenize.detect_encoding(io.BytesIO(source).readline)[0] if path.endswith(".py") else "utf-8"
        yield path, source.decode(encoding)


def python_names(source):
    previous = None
    for token in tokenize.generate_tokens(io.StringIO(source).readline):
        if previous == "def" and token.type == tokenize.NAME:
            # Some Python tokenizers split valid identifier continuations such
            # as combining accents into separate ERRORTOKENs. Recover the full
            # same-line identifier and compare its parser-normalized spelling.
            end = token.end[1]
            while end < len(token.line) and ("a" + token.line[end]).isidentifier():
                end += 1
            identifier = token.line[token.start[1]:end]
            if identifier.isidentifier():
                name = unicodedata.normalize("NFKC", identifier)
                if name.startswith("test"):
                    yield name
        previous = token.string


def names(ref):
    git("rev-parse", "--verify", "--quiet", ref + "^{commit}")
    found = {}
    for path, source in sources(ref):
        if path.endswith("_test.go"):
            for match in GO_NAME.finditer(source):
                if match[1]:
                    name = match[1]
                    # Go's test discovery permits the bare prefix but rejects a
                    # Unicode lowercase first rune after Test or Fuzz.
                    suffix = name[4:]
                    if not suffix or unicodedata.category(suffix[0]) != "Ll":
                        found.setdefault(name, name)
        elif path.endswith(".py"):
            for name in python_names(source):
                found.setdefault(name, name)
        else:
            jsx = path.endswith(".tsx")
            previous = None
            for pos in js_tokens(source, 0, jsx=jsx):
                call = JS_CALL.match(source, pos)
                # Property access can be separated from its name by comments
                # or line breaks; use the previous code token, not the line.
                member = (previous is not None and source[previous] in ".#"
                          and not source.startswith("...", previous))
                if call and not member:
                    if name := js_name(source, call, jsx=jsx):
                        found.setdefault(js_title_key(name), name)
                previous = pos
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
