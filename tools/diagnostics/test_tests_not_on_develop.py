import ast
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

SCRIPT = Path(__file__).with_name("tests-not-on-develop.py")


class TestsNotOnDevelopTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        self.env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
        self.git("init", "-q")
        self.commit("a_test.go", "func TestShared(t *testing.T) {}\n")
        self.git("update-ref", "refs/remotes/origin/develop", "HEAD")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")

    def git(self, *args):
        identity = ("-c", "user.name=t", "-c", "user.email=t@example.invalid")
        subprocess.run(["git", *identity, *args], cwd=self.root, env=self.env, check=True)

    def commit(self, name, body):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        if path.suffix == ".py":
            # Older tokenizers accept indentation that the parser rejects.
            ast.parse(body, filename=name)
        if isinstance(body, bytes):
            path.write_bytes(body)
        else:
            path.write_text(body)
        self.git("add", name)
        self.git("-c", "commit.gpgsign=false", "commit", "-qm", name)

    def run_script(self, *args, cwd=None):
        return subprocess.run(
            [sys.executable, str(SCRIPT), *args],
            cwd=self.root if cwd is None else cwd, env=self.env, capture_output=True, text=True,
        )

    def test_lists_only_what_each_slice_adds(self):
        self.commit("b_test.go", "func TestLower(t *testing.T) {}\n")
        self.git("branch", "lower")
        self.commit("c.test.ts", "  it('upper case', () => {})\n")
        result = self.run_script("origin/main", "lower", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(
            result.stdout,
            "lower: 1 tests, 1 not on develop\n  TestLower\n"
            "HEAD: 1 tests, 1 not on develop\n  upper case\n",
        )

    def test_example_declarations_do_not_hide_real_additions(self):
        self.commit("a_test.go", "/*\nfunc TestBlock() {}\n*/\nvar example = `\nfunc TestRaw() {}\n`\nfunc TestActual() {}\n")
        self.commit("a.py", "example = r\"\"\"\ndef test_sample(): pass\n\"\"\"\ndef test_actual(): pass\n")
        self.commit("a.test.ts", "/*\nit('comment', f)\n*/\nconst example = `\nit('literal', f)\n`;\nit('actual', f)\n")
        self.git("update-ref", "refs/remotes/origin/develop", "HEAD")
        self.commit("b_test.go", "func TestBlock() {}\nfunc TestRaw() {}\nfunc TestActual() {}\n")
        self.commit("b.py", "def test_sample(): pass\ndef test_actual(): pass\n")
        self.commit("b.test.ts", "it('comment', f)\nit('literal', f)\nit('actual', f)\n")
        result = self.run_script("origin/develop", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 5 tests, 5 not on develop\n"
                         "  TestBlock\n  TestRaw\n  comment\n  literal\n  test_sample\n")

    def test_apostrophe_in_jsx_does_not_hide_the_next_call(self):
        self.commit("app.test.tsx", "it('first', () => { render(<div>Don't stop</div>) })\n"
                    "it('second', f)\n")
        result = self.run_script("origin/main", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 2 tests, 2 not on develop\n  first\n  second\n")

    def test_jsx_text_is_neither_js_syntax_nor_a_test(self):
        self.commit("app.test.tsx", """const identity = <T,>(x: T) => x
it('first', () => render(<><Box label=">">{identity("}")}<b>Use ` here</b></Box></>))
it('second', () => render(<div>Use /* here
it('example', f)
</div>))
it('third', f)
""")
        result = self.run_script("origin/main", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 3 tests, 3 not on develop\n  first\n  second\n  third\n")

    def test_jsx_in_modifiers_and_spaced_closing_tags(self):
        self.commit("app.test.tsx", "it.each([<div>Use /* here</div>])('row', f)\n"
                    "it('render', () => render(<div>Use /* here</div >))\n"
                    "it('after', f)\n")
        result = self.run_script("origin/main", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 3 tests, 3 not on develop\n  after\n  render\n  row\n")

    def test_title_continuations_match_without_losing_literal_backslashes(self):
        self.commit("a.test.ts", "it('a\\\nb', f)\nit('c\\\r\nd', f)\nit('e\\\\\\\nf', f)\n")
        self.commit("a.test.ts", "it('ab', f)\nit('cd', f)\nit('e\\\\f', f)\nit('ef', f)\n")
        result = self.run_script("HEAD^", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 1 tests, 1 not on develop\n  ef\n")

    def test_title_spelling_does_not_add_tests(self):
        self.commit("a.test.ts", "it('can\\'t', f)\nit('a\\x20b', f)\n")
        self.git("update-ref", "refs/remotes/origin/develop", "HEAD")
        self.commit("a.test.ts", "it(\"can't\", f)\nit('a b', f)\nit('a\\\\x20b', f)\n")
        for refs, count in [(("HEAD^", "HEAD"), 1), (("origin/main", "HEAD"), 3)]:
            result = self.run_script(*refs)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(result.stdout, f"HEAD: {count} tests, 1 not on develop\n  a\\\\x20b\n")

    def test_js_comments_before_titles_and_after_modifiers(self):
        self.commit("shared.test.ts", "it('retained', f)\n")
        self.git("update-ref", "refs/remotes/origin/develop", "HEAD")
        self.commit("shared.test.ts", """it(/* reason */ 'retained', f)
test(/* fake test('ignored', f) */ 'plain addition', f)
it(// reason
   'line addition', f)
it.each([1]) /* modifier */ (/* title */ 'each addition', f)
test.skipIf(false) // modifier
  (// title
   'skip addition', f)
""")
        result = self.run_script("origin/develop", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 4 tests, 4 not on develop\n"
                         "  each addition\n  line addition\n  plain addition\n  skip addition\n")

    def test_inline_js_calls_use_code_context_not_line_prefix(self):
        self.commit("inline.test.ts", """/* regression */ it('retained', f)
describe('suite', () => { test('retained nested', f) })
""")
        self.git("update-ref", "refs/remotes/origin/develop", "HEAD")
        self.commit("inline.test.ts", """it('retained', f)
test('retained nested', f)
/* regression */ it('after comment', f)
describe('suite', () => { test('inline nested', f); it.skip('inline skip', f) })
it('first', f); test.runIf(true).each([1])('second', f)
obj.it('member', f)
obj. /* member */ test.skip('spaced member', f)
obj
  .it('line member', f)
obj.
  test('other line member', f)
obj?.it('optional member', f)
class Example { #it() {} call() { this.#it('private member', f) } }
anotherit('different identifier', f)
const t = "it('string', f)"
const pattern = /test('regex', f)/
test('prefix ' + variable, f)
// it('comment', f)
""")
        result = self.run_script("origin/develop", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        expected = ["after comment", "first", "inline nested", "inline skip", "second"]
        self.assertEqual(result.stdout, "HEAD: 5 tests, 5 not on develop\n" +
                         "".join("  " + name + "\n" for name in expected))

    def test_python_identifier_compatibility_and_combining_marks(self):
        self.commit("identifiers.py", "def test_e(): pass\ndef test_café(): pass\n")
        self.git("update-ref", "refs/remotes/origin/develop", "HEAD")
        self.commit("identifiers.py", "def test_e(): pass\ndef test_e\u0301(): pass\n"
                    "def test_cafe\u0301(): pass\n"
                    "def ｔｅｓｔ_compat(): pass\n")
        result = self.run_script("origin/develop", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 2 tests, 2 not on develop\n"
                         "  test_compat\n  test_é\n")
        self.commit("identifiers.py", "def test_e(): pass\ndef test_é(): pass\n"
                    "def test_café(): pass\ndef test_compat(): pass\n")
        result = self.run_script("HEAD^", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 0 tests, 0 not on develop\n")

    def test_missing_ref_diagnostic_names_ref(self):
        result = self.run_script("unknown-slice-ref")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("unknown-slice-ref", result.stderr)

    def test_known_js_modifier_chains_preserve_literal_names(self):
        self.commit("modifiers.test.ts", """it.skip('retained skip', f)
test.runIf(true)('retained run', f)
""")
        self.git("update-ref", "refs/remotes/origin/develop", "HEAD")
        self.commit("modifiers.test.ts", """it('retained skip', f)
test('retained run', f)
it.skip('skipped', f)
test.todo('todo')
it.concurrent('concurrent', f)
test.sequential.only('serial only', f)
it.fails('expected failure', f)
test.runIf(check(/* ) */ 'ignored', nested()))('conditional', f)
it.concurrent.each([1])('concurrent row', f)
test.skipIf(false).for([1, 2])('conditional row', f)
it.runIf(true) /* between */ .concurrent /* before */ .each([1]) ('chained row', f)
obj.it.skip('member', f)
obj.test.runIf(true)('member conditional', f)
it.skipSomething('unknown modifier', f)
test.extend({})('dynamic factory', f)
it.runIf(true)(computedName, f)
it.skip('prefix ' + computedName, f)
it.concurrent(\x60prefix ${computedName}\x60, f)
const example = "it.skip('string example', f)"
// it.concurrent('comment example', f)
""")
        result = self.run_script("origin/develop", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        expected = ["chained row", "concurrent", "concurrent row", "conditional",
                    "conditional row", "expected failure", "serial only", "skipped", "todo"]
        self.assertEqual(result.stdout, "HEAD: 9 tests, 9 not on develop\n" +
                         "".join("  " + name + "\n" for name in expected))

    def test_go_test_prefix_uses_unicode_lowercase_rule(self):
        self.commit("names_test.go", """func Testify() string { return "" }
func Fuzzy(s string) string { return s }
func Testé() {}
func Fuzzα() {}
func TestNamed(t *testing.T) {}
func FuzzNamed(f *testing.F) {}
func TestÉ(t *testing.T) {}
func FuzzΩ(f *testing.F) {}
func Test_foo(t *testing.T) {}
func Test1(t *testing.T) {}
""")
        result = self.run_script("origin/main", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 6 tests, 6 not on develop\n"
                         "  FuzzNamed\n  FuzzΩ\n  Test1\n  TestNamed\n  Test_foo\n  TestÉ\n")

    def test_python_declared_source_encoding_does_not_abort_comparison(self):
        self.commit("unrelated.py", b"# coding: latin-1\n# caf\xe9\n")
        self.commit("encoded.py", b"#!/usr/bin/env python3\n# coding: latin-1\ndef test_caf\xe9(): pass\n")
        result = self.run_script("origin/main", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 1 tests, 1 not on develop\n  test_café\n")

    def test_python_top_level_and_indented_names(self):
        self.commit("test_example.py", "def test_added(): pass\n"
                    "async def test_async_added(): pass\n"
                    "class TestMethods:\n"
                    "    def test_method(self): pass\n"
                    "class TestTabMethods:\n"
                    "\tasync def test_tab_method(self): pass\n")
        result = self.run_script("origin/main", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout,
                         "HEAD: 4 tests, 4 not on develop\n"
                         "  test_added\n  test_async_added\n"
                         "  test_method\n  test_tab_method\n")

    def test_bare_python_test_prefix_is_a_valid_unittest_name(self):
        self.commit("test_bare.py", "import unittest\nclass Example(unittest.TestCase):\n"
                    "    def test(self): pass\n    def testCamelCase(self): pass\n"
                    "    def test_(self): pass\n    def test_named(self): pass\n"
                    "    def other(self): pass\n")
        result = self.run_script("origin/main", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        expected = ["test", "testCamelCase", "test_", "test_named"]
        self.assertEqual(result.stdout, "HEAD: 4 tests, 4 not on develop\n" +
                         "".join("  " + name + "\n" for name in expected))
        self.assertEqual(unittest.TestLoader().getTestCaseNames(type("Example", (unittest.TestCase,),
                         {name: lambda self: None for name in expected + ["other"]})), expected)

    def test_js_surrogate_pairs_match_literal_characters(self):
        self.commit("shared.test.ts", r"it('\uD83D\uDE00', () => {})" + "\n")
        self.git("update-ref", "refs/remotes/origin/develop", "HEAD")
        self.git("branch", "lower")
        self.commit("other.test.ts", "it('😀', () => {})\n" + r"it('\uD83D', () => {})" + "\n")
        result = self.run_script("lower", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 1 tests, 1 not on develop\n  \\uD83D\n")

    def test_escaped_js_titles_remain_distinct_between_refs(self):
        self.commit("shared.test.ts", 'it(\'one\\\'shared\', () => {})\ntest("two\\"shared", () => {})\nit(`three\\`shared`, () => {})\n')
        self.git("update-ref", "refs/remotes/origin/develop", "HEAD")
        self.git("branch", "lower")
        self.commit("new.test.tsx", 'it(\'one\\\'new\', () => {})\ntest("two\\"new", () => {})\nit(`three\\`new`, () => {})\nit(\'ordinary title\', () => {})\ntest(\'even\\\\\', () => {})\n')
        result = self.run_script("lower", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, 'HEAD: 5 tests, 5 not on develop\n  even\\\\\n  one\\\'new\n  ordinary title\n  three\\`new\n  two\\"new\n')

    def test_multiline_calls_are_compared_within_each_file(self):
        path = "nested/test cases.test.ts"
        self.commit(path, "it.each([1])('existing', f)\n")
        self.commit(path, """it.each([
  1, // )('fake')
])(
  'existing', f)
test.each([
  /[)]/, "text)('fake')",
])('each title', f)
it.skipIf(
  disabled()
)(
  'skip title', f)
it(
  'plain title', f)
""")
        result = self.run_script("HEAD^", "HEAD", cwd=self.root / "nested")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 3 tests, 3 not on develop\n  each title\n  plain title\n  skip title\n")

    def test_js_horizontal_whitespace_before_escaped_titles(self):
        self.commit("space.test.ts", "it( \t'one\\'shared', () => {})\n"
                    'test.skipIf(false)(\t"two\\"shared", () => {})\n'
                    'it.each([1])(  `three\\`shared`, () => {})\n')
        self.git("update-ref", "refs/remotes/origin/develop", "HEAD")
        self.git("branch", "lower")
        self.commit("space-new.test.tsx", "it(\t 'one\\'new', () => {})\n"
                    'test.skipIf(false)(  "two\\"new", () => {})\n'
                    'it.each([1])(\t`three\\`new`, () => {})\n'
                    "it(  'one\\'shared', () => {})\n")
        result = self.run_script("lower", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 3 tests, 3 not on develop\n"
                         "  one\\'new\n  three\\`new\n  two\\\"new\n")

    def test_js_modifier_nested_and_quoted_arguments_do_not_supply_titles(self):
        self.commit("retained.test.ts", "it.each([\"fn()('row')\"])(\"retained actual\", () => {})\n")
        self.git("update-ref", "refs/remotes/origin/develop", "HEAD")
        self.git("branch", "lower")
        self.commit("modifier.test.tsx", "it.each([\"fn()('row')\"])(\"actual title\", () => {})\n"
                    "test.skipIf(check(\"fn()('fake')\", { nested: [foo()] })) ('actual skip', () => {})\n"
                    "it.each([`fn()('template row')`, {text:'escaped \\\')('}])('another actual', () => {})\n"
                    "it.skipIf(/* fake )('comment') */ guard())('comment actual', () => {})\n"
                    "it.each([\"fn()('other row')\"])(\"retained actual\", () => {})\n")
        result = self.run_script("lower", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 4 tests, 4 not on develop\n  actual skip\n  actual title\n  another actual\n  comment actual\n")

    def test_js_regex_modifiers_do_not_confuse_delimiters_or_division(self):
        self.commit("regex.test.ts",
                    r"it.each([/\)/])('regex row', () => {})" "\n"
                    r"test.each([/[()/]/g, /a\/b/])('regex class and slash', () => {})" "\n"
                    r"it.skipIf(check(/[(]/, /['\x22]/))('regex skip', () => {})" "\n"
                    "it.each([count / 2, 4 / 2, obj.return / 2])('division row', () => {})\n")
        result = self.run_script("origin/main", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 4 tests, 4 not on develop\n"
                         "  division row\n  regex class and slash\n  regex row\n  regex skip\n")

    def test_js_modifier_non_null_assertion_and_regex_spread(self):
        self.commit("operators.test.ts",
                    "it.each([value! / 2])('non-null assertion division', () => {})\n"
                    r"it.each([.../\)/.source])('regex spread', () => {})" "\n"
                    r"it.skipIf(!/\)/.test(value))('prefix not regex', () => {})" "\n"
                    r"test.skipIf(pattern != /\)/)('not equal regex', () => {})" "\n"
                    r"test.skipIf(pattern !== /\)/)('strict not equal regex', () => {})" "\n")
        result = self.run_script("origin/main", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 5 tests, 5 not on develop\n"
                         "  non-null assertion division\n  not equal regex\n  prefix not regex\n"
                         "  regex spread\n  strict not equal regex\n")

    def test_node_test_files_compared_across_refs(self):
        self.commit("tools/pageshot/shared.test.mjs", "test('existing node case', () => {})\n")
        self.git("update-ref", "refs/remotes/origin/develop", "HEAD")
        self.git("branch", "lower")
        self.commit("tools/pageshot/new.test.mjs",
                    "test('existing node case', () => {})\n"
                    "test('added node case', () => {})\n")
        result = self.run_script("lower", "HEAD", cwd=self.root / "tools/pageshot")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 1 tests, 1 not on develop\n  added node case\n")

    def test_bare_go_names_and_existing_suffixes(self):
        self.commit("bare_test.go", 'func Test(t *testing.T) {}\nfunc Fuzz(f *testing.F) {}\nfunc TestNamed(t *testing.T) {}\nfunc FuzzNamed(f *testing.F) {}\nfunc Other(t *testing.T) {}\n')
        result = self.run_script("origin/main", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, 'HEAD: 4 tests, 4 not on develop\n  Fuzz\n  FuzzNamed\n  Test\n  TestNamed\n')

    def test_git_grep_color_configuration_cannot_change_test_names(self):
        self.git("config", "color.grep", "always")
        self.commit("test_color.py", "def test_exact_python_name(): pass\n")
        self.commit("color.test.ts", "it('exact JS title', () => {})\n")
        result = self.run_script("origin/main", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout,
                         "HEAD: 2 tests, 2 not on develop\n"
                         "  exact JS title\n"
                         "  test_exact_python_name\n")

    def test_git_grep_position_configuration_cannot_change_test_names(self):
        self.git("config", "grep.lineNumber", "true")
        self.git("config", "grep.column", "true")
        self.commit("position_test.go", "func TestExactPosition(t *testing.T) {}\n")
        self.commit("test_position.py", "def test_exact_position(): pass\n")
        self.commit("position.test.ts", "it('exact position title', () => {})\n")
        result = self.run_script("origin/main", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 3 tests, 3 not on develop\n"
                         "  TestExactPosition\n  exact position title\n  test_exact_position\n")

    def test_invocation_from_nested_directory_still_scans_entire_ref(self):
        self.commit("root_test.go", "func TestRoot(t *testing.T) {}\n")
        self.commit("internal/feature/deep_test.go", "func TestNested(t *testing.T) {}\n")
        self.commit("webapp/src/feature.test.tsx", "it('outside tools tree', () => {})\n")
        self.commit("tools/other/test_feature.py", "def test_other_tool(): pass\n")
        self.commit("tools/diagnostics/test_local.py", "def test_here(): pass\n")
        expected = "HEAD: 5 tests, 5 not on develop\n  TestNested\n  TestRoot\n  outside tools tree\n  test_here\n  test_other_tool\n"
        for cwd in (self.root, self.root / "tools/diagnostics"):
            with self.subTest(cwd=cwd):
                result = self.run_script("origin/main", "HEAD", cwd=cwd)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout, expected)

    def test_unknown_ref_fails(self):
        self.assertNotEqual(self.run_script("no-such-ref").returncode, 0)


if __name__ == "__main__":
    unittest.main()
