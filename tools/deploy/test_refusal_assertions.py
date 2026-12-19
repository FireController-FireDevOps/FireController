"""Every deploy test that expects a refusal names the refusal it expects.

A bare assertRaises(Refuse) passes on any refusal, so a table row that trips an
earlier check than the one it was written for still passes. Review rounds kept
finding such tests; this scan keeps new ones out.
"""
import ast
from pathlib import Path
import unittest

from artifact_test_fixtures import temporary_root

HERE = Path(__file__).resolve().parent

# Root-only systemd crash tests: the refusal depends on the crash point, and
# they cannot run in CI to record it.
UNCHECKED = {
    ("test_rootdirectory_disposal.py", "run_case"),
    ("test_supervised_disposal_interruptions.py", "run_case"),
}


REFUSAL_TYPES = {
    "Refuse", "StorageRefusal", "ScopeRefused", "ScopedFailureOutputUnresolved",
}


def type_names(node, imports):
    entries = node.elts if isinstance(node, ast.Tuple) else [node]
    return frozenset(entry.attr if isinstance(entry, ast.Attribute)
                     else imports.get(getattr(entry, "id", ""), getattr(entry, "id", ""))
                     for entry in entries)


def refusal_import_aliases(body):
    return {alias.asname: alias.name for statement in body
            if isinstance(statement, ast.ImportFrom) for alias in statement.names
            if alias.asname and alias.name in REFUSAL_TYPES}


def scope_nodes(function):
    pending = list(reversed(function.body))
    while pending:
        node = pending.pop()
        if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef, ast.Lambda)):
            continue
        yield node
        pending.extend(reversed(list(ast.iter_child_nodes(node))))


ASSERTION_OPERANDS = {
    "assertIn": ("member", "container"),
    "assertEqual": ("first", "second"),
    "assertIs": ("expr1", "expr2"),
    "assertIsInstance": ("obj", "cls"),
    "assertRegex": ("text", "expected_regex"),
    "assertTrue": ("expr",),
}


def assertion_operand(call, index, keyword):
    if index < len(call.args) and not any(isinstance(arg, ast.Starred) for arg in call.args[:index + 1]):
        return call.args[index]
    return next((arg.value for arg in call.keywords if arg.arg == keyword), None)


def generic_refusal_regex(value):
    # Deliberately recognize common vacuous literals, not arbitrary regex
    # equivalence. A reason-bearing pattern with an optional prefix is fine.
    if isinstance(value, bytes):
        try:
            value = value.decode("ascii")
        except UnicodeDecodeError:
            return False
    if not isinstance(value, str):
        return False
    for flags in ("(?s)", "(?m)", "(?sm)", "(?ms)"):
        if value.startswith(flags):
            value = value[len(flags):]
            break
    return value in ("", "^", "$", ".*", ".*?", "^.*", ".*$", "^.*$", "^.*?$")


def reason_checked(nodes, name, caught_types, imports):
    assignments = {}

    def resolve_alias(node, aliases):
        while isinstance(node, ast.Name) and isinstance(node.ctx, ast.Load) and node.id in aliases:
            node, aliases = aliases[node.id]
        return node, aliases

    def operand_shape(node, aliases):
        if isinstance(node, ast.AST):
            node, aliases = resolve_alias(node, aliases)
            return (type(node), tuple(
                (field, operand_shape(value, aliases)) for field, value in ast.iter_fields(node)
            ))
        if isinstance(node, list):
            return tuple(operand_shape(value, aliases) for value in node)
        return node

    def reads_resolved_exception(node, aliases):
        node, aliases = resolve_alias(node, aliases)
        if direct_exception(node):
            return True
        if isinstance(node, ast.BoolOp):
            children = node.values[:1]
        elif isinstance(node, ast.IfExp):
            return reads_resolved_exception(node.test, aliases) or (
                reads_resolved_exception(node.body, aliases)
                and reads_resolved_exception(node.orelse, aliases))
        elif isinstance(node, ast.Compare):
            children = (node.left, node.comparators[0])
        elif isinstance(node, (ast.Lambda, ast.ListComp, ast.SetComp, ast.DictComp, ast.GeneratorExp)):
            return False
        else:
            children = ast.iter_child_nodes(node)
        return any(reads_resolved_exception(child, aliases) for child in children)

    def direct_exception(node):
        return (isinstance(node, ast.Attribute) and node.attr == "exception"
                and isinstance(node.value, ast.Name) and node.value.id == name)

    def exact_exception_type(node, aliases):
        node, aliases = resolve_alias(node, aliases)
        return (isinstance(node, ast.Call) and isinstance(node.func, ast.Name) and node.func.id == "type"
                and len(node.args) == 1 and not node.keywords
                and direct_exception(resolve_alias(node.args[0], aliases)[0]))

    def exception_message(node, aliases):
        node, aliases = resolve_alias(node, aliases)
        return (isinstance(node, ast.Call) and isinstance(node.func, ast.Name) and node.func.id == "str"
                and len(node.args) == 1 and not node.keywords
                and direct_exception(resolve_alias(node.args[0], aliases)[0]))

    for node in nodes:
        if isinstance(node, ast.Assign):
            # Resolve RHS loads using the state before this assignment, including self-reference.
            aliases = assignments.copy()
            rewritten = {part.id for part in ast.walk(node.value)
                         if isinstance(part, ast.Name) and isinstance(part.ctx, (ast.Store, ast.Del))}
            for alias in rewritten | {node.targets[0].id}:
                assignments.pop(alias, None)
            if not rewritten:
                assignments[node.targets[0].id] = (node.value, aliases)
            continue
        # A call with an inline write is not a straight-line reason assertion.
        rewritten = {part.id for part in ast.walk(node)
                     if isinstance(part, ast.Name) and isinstance(part.ctx, (ast.Store, ast.Del))}
        if rewritten:
            for alias in rewritten:
                assignments.pop(alias, None)
            continue
        if not (isinstance(node, ast.Call) and isinstance(node.func, ast.Attribute)
                and isinstance(node.func.value, ast.Name) and node.func.value.id == "self"
                and node.func.attr in ASSERTION_OPERANDS):
            continue
        if node.func.attr == "assertTrue":
            predicate, aliases = resolve_alias(assertion_operand(node, 0, "expr"), assignments)
            if (isinstance(predicate, ast.Call) and isinstance(predicate.func, ast.Attribute)
                    and predicate.func.attr == "startswith" and len(predicate.args) == 1
                    and not predicate.keywords and exception_message(predicate.func.value, aliases)):
                prefix, _ = resolve_alias(predicate.args[0], aliases)
                if isinstance(prefix, ast.Constant) and isinstance(prefix.value, str) and prefix.value:
                    return True
            continue
        left, right = (assertion_operand(node, index, keyword)
                       for index, keyword in enumerate(ASSERTION_OPERANDS[node.func.attr]))
        if left is not None and right is not None:
            resolved_left, left_aliases = resolve_alias(left, assignments)
            resolved_right, right_aliases = resolve_alias(right, assignments)

            def resolved_type_names(operand, aliases):
                entries = operand.elts if isinstance(operand, ast.Tuple) else [operand]
                return frozenset().union(*(
                    type_names(resolve_alias(entry, aliases)[0], imports) for entry in entries
                ))

            if (node.func.attr in ("assertEqual", "assertIs", "assertIn")
                    and operand_shape(left, assignments) == operand_shape(right, assignments)):
                continue
            if (node.func.attr == "assertIn" and isinstance(resolved_left, ast.Constant)
                    and resolved_left.value in ("", b"")):
                continue
            if (node.func.attr == "assertRegex" and isinstance(resolved_right, ast.Constant)
                    and generic_refusal_regex(resolved_right.value)):
                continue
            if (node.func.attr == "assertIsInstance" and caught_types <= resolved_type_names(resolved_right, right_aliases)
                    and direct_exception(resolved_left)):
                continue
            if (node.func.attr == "assertIsInstance" and exception_message(resolved_left, left_aliases)
                    and any(isinstance(entry, ast.Name) and entry.id == "str" for entry in (
                        resolve_alias(item, right_aliases)[0] for item in
                        (resolved_right.elts if isinstance(resolved_right, ast.Tuple) else [resolved_right])))):
                continue
            if node.func.attr in ("assertIs", "assertEqual") and any(
                    caught_types <= resolved_type_names(expected, aliases)
                    and exact_exception_type(subject, assignments)
                    for subject, expected, aliases in ((left, resolved_right, right_aliases),
                                                       (right, resolved_left, left_aliases))):
                continue
        if any(reads_resolved_exception(arg, assignments)
               for arg in (left, right) if arg is not None):
            return True
    return False


def binding_suites(function, nodes):
    for parent in (function, *nodes):
        for _, suite in ast.iter_fields(parent):
            if isinstance(suite, list):
                for index, binding in enumerate(suite):
                    if isinstance(binding, (ast.With, ast.AsyncWith)):
                        for item_index, item in enumerate(binding.items):
                            yield id(item.context_expr), (binding, item_index, suite[index + 1:])


def suite_literal_patterns(function, nodes):
    """Resolve only local straight-line literals at a direct call or with header."""
    patterns = {}
    for parent in (function, *nodes):
        for _, suite in ast.iter_fields(parent):
            # Only statement suites: other list fields hold names, keys or None.
            if not isinstance(suite, list) or not all(isinstance(entry, ast.stmt) for entry in suite):
                continue
            aliases = {}
            for statement in suite:
                calls = ()
                if isinstance(statement, (ast.With, ast.AsyncWith)):
                    calls = tuple(item.context_expr for item in statement.items[:1])
                elif isinstance(statement, ast.Expr):
                    calls = (statement.value,)
                rewritten = {part.id for part in ast.walk(statement)
                             if isinstance(part, ast.Name) and isinstance(part.ctx, (ast.Store, ast.Del))}
                for call in calls:
                    if not isinstance(call, ast.Call):
                        continue
                    pattern = assertion_operand(call, 1, "expected_regex")
                    if isinstance(pattern, ast.Name) and not any(
                            isinstance(part, ast.Name) and part.id == pattern.id
                            and isinstance(part.ctx, (ast.Store, ast.Del)) for part in ast.walk(call)
                    ) and pattern.id in aliases:
                        patterns[id(call)] = aliases[pattern.id]
                value = None
                if (isinstance(statement, ast.Assign) and len(statement.targets) == 1
                        and isinstance(statement.targets[0], ast.Name)):
                    value = statement.value
                    if isinstance(value, ast.Name):
                        value = aliases.get(value.id)
                for alias in rewritten:
                    aliases.pop(alias, None)
                # Except-handler and pattern captures are not ast.Name Store nodes.
                if any(isinstance(part, (ast.ExceptHandler, ast.Match, ast.Import, ast.ImportFrom))
                       for part in ast.walk(statement)):
                    aliases.clear()
                if isinstance(value, ast.Constant):
                    aliases[statement.targets[0].id] = value
    return patterns


def suite_reason_checked(binding, item_index, following, name, caught_types, imports):
    """Only an executed, straight-line assertion after the matching context counts."""
    if any(isinstance(node, ast.Name) and node.id == name and isinstance(node.ctx, (ast.Store, ast.Del))
           for statement in (*binding.items[item_index + 1:], *binding.body)
           for node in ast.walk(statement)):
        return False
    checks = []
    for statement in following:
        # Stay in this catch's straight-line suite. A write includes a
        # named expression inside a call or alias, not just a later catch.
        if any(isinstance(node, ast.Name) and node.id == name and isinstance(node.ctx, (ast.Store, ast.Del))
               for node in ast.walk(statement)):
            break
        direct = (isinstance(statement, ast.Expr) and isinstance(statement.value, ast.Call))
        simple_alias = (isinstance(statement, ast.Assign) and len(statement.targets) == 1
                        and isinstance(statement.targets[0], ast.Name))
        if not direct and not simple_alias:
            break
        checks.append(statement.value if direct else statement)
        if reason_checked(checks, name, caught_types, imports):
            return True
    return False


def unchecked_refusals(path):
    tree = ast.parse(path.read_text(), str(path))
    found = []
    module_imports = refusal_import_aliases(tree.body)
    for function in ast.walk(tree):
        if not isinstance(function, (ast.FunctionDef, ast.AsyncFunctionDef)):
            continue
        nodes = list(scope_nodes(function))
        suites = dict(binding_suites(function, nodes))
        patterns = suite_literal_patterns(function, nodes)
        imports = module_imports | refusal_import_aliases(function.body)
        for node in (*nodes, *ast.walk(function.args)):
            if isinstance(node, ast.Name) and not isinstance(node.ctx, ast.Load):
                imports.pop(node.id, None)
            elif isinstance(node, ast.arg):
                imports.pop(node.arg, None)
            elif isinstance(node, ast.ExceptHandler) and node.name:
                imports.pop(node.name, None)
        for call in nodes:
            if not (isinstance(call, ast.Call) and isinstance(call.func, ast.Attribute)
                    and call.func.attr in ("assertRaises", "assertRaisesRegex")):
                continue
            caught_types = type_names(assertion_operand(call, 0, "expected_exception"), imports)
            if not caught_types & REFUSAL_TYPES:
                continue
            if call.func.attr == "assertRaisesRegex":
                pattern = patterns.get(id(call), assertion_operand(call, 1, "expected_regex"))
                if isinstance(pattern, ast.Constant) and (
                        pattern.value is None or generic_refusal_regex(pattern.value)):
                    found.append((path.name, function.name, call.lineno))
                continue
            location = suites.get(id(call))
            if location is not None:
                binding, item_index, following = location
                name = binding.items[item_index].optional_vars
                if isinstance(name, ast.Name) and suite_reason_checked(
                        binding, item_index, following, name.id, caught_types, imports):
                    continue
            found.append((path.name, function.name, call.lineno))
    return found


class RefusalAssertionTest(unittest.TestCase):
    def test_refusal_assertions_name_the_expected_reason(self):
        found = [hit for path in sorted(HERE.glob("test_*.py")) for hit in unchecked_refusals(path)]
        unexpected = [hit for hit in found if hit[:2] not in UNCHECKED]
        self.assertEqual(unexpected, [], "use assertRaisesRegex with the refusal message, "
                                         "or inspect the raised exception")

    def test_scan_handles_keyword_and_suite_local_reason_assertions(self):
        path = temporary_root(self) / "refusal_scan_local.py"
        path.write_text(
            "def test_x(self, label):\n"
            "    self.assertRaisesRegex(Refuse, None, run)\n"
            "    with self.assertRaises(expected_exception=Refuse):\n        run()\n"
            "    self.assertRaisesRegex(expected_exception=Refuse, expected_regex='reason')\n"
            "    with self.subTest():\n"
            "        with self.assertRaises(expected_exception=Refuse) as raised:\n            run()\n"
            "        message = str(raised.exception)\n"
            "        self.assertIn('reason', message)\n"
            "    with self.subTest():\n"
            "        with self.assertRaises(Refuse) as raised:\n            run()\n"
            "        message = str(raised.exception)\n"
            "        self.assertIn('reason', message)\n"
            "    with self.assertRaises(Refuse) as raised:\n        run()\n"
            "    label = f'{label}: {raised.exception}'\n"
            "    self.assertEqual(label, 'expected: reason')\n"
            "    with self.assertRaises(Refuse) as raised:\n        run()\n"
            "    message = str(raised.exception)\n"
            "    self.assertIn(message, str(raised.exception))\n"
            "    with self.assertRaises(Refuse) as raised:\n        run()\n"
            "    message = str(raised.exception)\n"
            "    message = 'reason'\n"
            "    self.assertEqual(message, 'reason')\n"
        )
        self.assertEqual([line for _, _, line in unchecked_refusals(path)], [2, 3, 20, 24])

    def test_scan_flags_a_bare_refusal_assertion(self):
        source = ("def test_x(self):\n"
                  "    with self.assertRaises(Refuse):\n        run()\n"
                  "    with self.assertRaises(Refuse) as raised:\n        run()\n"
                  "    self.assertIn('reason', str(raised.exception))\n"
                  "    with self.assertRaisesRegex(Refuse, 'reason'):\n        run()\n"
                  "    with self.assertRaises(storage.ScopedFailureOutputUnresolved):\n        run()\n"
                  "    with self.assertRaises(ValueError):\n        run()\n")
        path = temporary_root(self) / "refusal_scan_probe.py"
        path.write_text(source)
        self.assertEqual(unchecked_refusals(path), [("refusal_scan_probe.py", "test_x", 2),
                                                 ("refusal_scan_probe.py", "test_x", 9)])

    def test_scan_uses_exact_types_and_lexical_function_ownership(self):
        path = temporary_root(self) / "refusal_scan_scope.py"
        path.write_text(
            "def test_outer(self):\n"
            "    with self.assertRaises(NotARefuse):\n        run()\n"
            "    with self.assertRaises(storage.Refuse) as raised:\n        run()\n"
            "    def test_inner():\n"
            "        self.assertEqual(str(raised.exception), 'inner only')\n"
            "        with self.assertRaises(StorageRefusal):\n            run()\n"
        )
        self.assertEqual([(name, line) for _, name, line in unchecked_refusals(path)],
                         [("test_outer", 4), ("test_inner", 8)])

    def test_scan_does_not_count_a_redundant_exception_type(self):
        path = temporary_root(self) / "refusal_scan_type.py"
        path.write_text(
            "def test_x(self):\n"
            "    with self.assertRaises(Refuse) as raised:\n        run()\n"
            "    error = raised.exception\n"
            "    self.assertIsInstance(error, storage.Refuse)\n"
            "    with self.assertRaises(Refuse) as diagnosed:\n        run()\n"
            "    self.assertIsInstance(diagnosed.exception.__cause__, OSError)\n"
        )
        self.assertEqual([line for _, _, line in unchecked_refusals(path)], [2])

    def test_scan_does_not_count_reused_bindings_or_bare_reads(self):
        path = temporary_root(self) / "refusal_scan_rebind.py"
        path.write_text(
            "def test_x(self):\n"
            "    with self.assertRaises(Refuse) as raised:\n        run()\n"
            "    with self.assertRaises(Refuse) as raised:\n        run()\n"
            "    self.assertIn('reason', str(raised.exception))\n"
            "    with self.assertRaises(Refuse) as ignored:\n        run()\n"
            "    ignored.exception\n"
        )
        self.assertEqual([line for _, _, line in unchecked_refusals(path)], [2, 7])

    def test_scan_accepts_adjacent_reused_bindings_but_not_branch_reason(self):
        path = temporary_root(self) / "refusal_scan_sequence.py"
        path.write_text(
            "def test_x(self):\n"
            "    with self.assertRaises(Refuse) as raised:\n        run()\n"
            "    self.assertEqual(str(raised.exception), 'first')\n"
            "    with self.assertRaises(Refuse) as raised:\n        run()\n"
            "    self.assertEqual(str(raised.exception), 'second')\n"
            "    with self.assertRaises(Refuse) as raised:\n        run()\n"
            "    if condition():\n"
            "        self.assertEqual(str(raised.exception), 'ambiguous')\n"
            "    self.assertRaises(Refuse, run)\n"
        )
        self.assertEqual([line for _, _, line in unchecked_refusals(path)], [8, 12])

    def test_scan_uses_the_binding_suite_and_requires_unconditional_reason(self):
        path = temporary_root(self) / "refusal_scan_nested.py"
        path.write_text(
            "def test_x(self):\n"
            "    with self.subTest():\n"
            "        with self.assertRaises(Refuse) as raised:\n            run()\n"
            "        self.assertIn('first', str(raised.exception))\n"
            "        with self.assertRaises(Refuse) as raised:\n            run()\n"
            "        self.assertIn('second', str(raised.exception))\n"
            "        with self.assertRaises(Refuse) as branched:\n            run()\n"
            "        if verbose:\n            self.assertIn('branch', str(branched.exception))\n"
            "        with self.assertRaises(Refuse) as early:\n            run()\n"
            "            self.assertIn('inside', str(early.exception))\n"
            "        with self.assertRaises(Refuse) as diagnosed:\n            run()\n"
            "        error = diagnosed.exception\n"
            "        self.assertIn('reason', str(error))\n"
        )
        self.assertEqual([line for _, _, line in unchecked_refusals(path)], [9, 13])

    def test_scan_rejects_empty_regex_and_redundant_exact_class(self):
        path = temporary_root(self) / "refusal_scan_pattern.py"
        path.write_text(
            "def test_x(self):\n"
            "    self.assertRaisesRegex(Refuse, '', run)\n"
            "    self.assertRaisesRegex(Refuse, 'reason', run)\n"
            "    with self.assertRaises(Refuse) as raised:\n        run()\n"
            "    error = raised.exception\n"
            "    self.assertIs(type(error), storage.Refuse)\n"
            "    with self.assertRaises(Refuse) as diagnosed:\n        run()\n"
            "    self.assertIs(type(diagnosed.exception), SpecificRefusal)\n"
        )
        self.assertEqual([line for _, _, line in unchecked_refusals(path)], [2, 4])

    def test_scan_distinguishes_checked_operands_from_diagnostic_text(self):
        path = temporary_root(self) / "refusal_scan_operands.py"
        path.write_text(
            "def test_x(self):\n"
            "    with self.assertRaises(Refuse) as positional:\n        run()\n"
            "    self.assertEqual(actual_state, 'blocked', str(positional.exception))\n"
            "    with self.assertRaises(Refuse) as keyword:\n        run()\n"
            "    self.assertEqual(first=actual_state, second='blocked', msg=str(keyword.exception))\n"
            "    with self.assertRaises(Refuse) as inspected:\n        run()\n"
            "    self.assertIn(member='headroom', container=str(inspected.exception))\n"
            "    with self.assertRaises(Refuse) as checked:\n        run()\n"
            "    self.assertRegex(str(checked.exception), 'headroom')\n"
        )
        self.assertEqual([line for _, _, line in unchecked_refusals(path)], [2, 5])

    def test_scan_rejects_common_match_all_literal_patterns(self):
        path = temporary_root(self) / "refusal_scan_match_all.py"
        path.write_text(
            "def test_x(self):\n"
            "    self.assertRaisesRegex(Refuse, '.*', run)\n"
            "    self.assertRaisesRegex(Refuse, b'.*?', run)\n"
            "    with self.assertRaisesRegex(Refuse, '(?s)^.*$'):\n        run()\n"
            "    with self.assertRaisesRegex(Refuse, expected_regex='.*$'):\n        run()\n"
            "    self.assertRaisesRegex(Refuse, '.*headroom', run)\n"
            "    with self.assertRaisesRegex(Refuse, expected_regex='headroom'):\n        run()\n"
        )
        self.assertEqual([line for _, _, line in unchecked_refusals(path)], [2, 3, 4, 6])


    def test_scan_uses_exact_grouped_refusal_binding(self):
        path = temporary_root(self) / "refusal_scan_grouped.py"
        path.write_text(
            "def test_x(self):\n"
            "    with self.subTest(case='ok'), self.assertRaises(Refuse) as valid:\n        run()\n"
            "    self.assertIn('headroom', str(valid.exception))\n"
            "    with self.subTest(case='no reason'), self.assertRaises(Refuse) as missing:\n        run()\n"
            "    with self.assertRaises(Refuse) as overwritten, other_context() as overwritten:\n        run()\n"
            "    self.assertIn('headroom', str(overwritten.exception))\n"
        )
        self.assertEqual([line for _, _, line in unchecked_refusals(path)], [5, 7])

    def test_scan_rejects_self_comparisons_including_aliases(self):
        path = temporary_root(self) / "refusal_scan_self_compare.py"
        path.write_text(
            "def test_x(self):\n"
            "    with self.assertRaises(Refuse) as direct:\n        run()\n"
            "    self.assertEqual(str(direct.exception), str(direct.exception))\n"
            "    with self.assertRaises(Refuse) as aliased:\n        run()\n"
            "    error = aliased.exception\n"
            "    self.assertEqual(str(error), str(aliased.exception))\n"
            "    with self.assertRaises(Refuse) as valid:\n        run()\n"
            "    message = str(valid.exception)\n"
            "    self.assertEqual(message, 'headroom required')\n"
        )
        self.assertEqual([line for _, _, line in unchecked_refusals(path)], [2, 5])

    def test_scan_allows_local_alias_before_rebind_but_never_credits_later_catch(self):
        path = temporary_root(self) / "refusal_scan_local_alias.py"
        path.write_text(
            "def test_x(self):\n"
            "    with self.assertRaises(Refuse) as raised:\n        run()\n"
            "    message = str(raised.exception)\n"
            "    self.assertEqual(message, 'first reason')\n"
            "    with self.assertRaises(Refuse) as raised:\n        run()\n"
            "    with self.assertRaises(Refuse) as raised:\n        run()\n"
            "    detail = str(raised.exception)\n"
            "    self.assertEqual(detail, 'third reason')\n"
            "    with self.assertRaises(Refuse) as raised:\n        run()\n"
            "    self.assertEqual(str((raised := other()).exception), 'not the refusal')\n"
        )
        self.assertEqual([line for _, _, line in unchecked_refusals(path)], [6, 12])

    def test_scan_counts_only_nonempty_substring_reason_literals(self):
        path = temporary_root(self) / "refusal_scan_substring.py"
        path.write_text(
            "def test_x(self):\n"
            "    with self.assertRaises(Refuse) as empty:\n        run()\n"
            "    self.assertIn('', str(empty.exception))\n"
            "    with self.assertRaises(Refuse) as empty_bytes:\n        run()\n"
            "    self.assertIn(member=b'', container=empty_bytes.exception.args[0])\n"
            "    with self.assertRaises(Refuse) as named:\n        run()\n"
            "    self.assertIn(member='headroom', container=str(named.exception))\n"
        )
        self.assertEqual([line for _, _, line in unchecked_refusals(path)], [2, 5])


    def test_scan_resolves_refusal_imports_and_requires_an_eager_reason(self):
        path = temporary_root(self) / "refusal_scan_resolved.py"
        cases = (
            ("ArtifactRefuse", "", True),
            ("NotARefuse", "", False),
            ("ArtifactRefuse", "self.assertEqual(state, state or str(caught.exception))", True),
            ("ArtifactRefuse", "self.assertEqual(str(caught.exception), 'headroom')", False),
            ("ArtifactRefuse", "self.assertEqual(state, str(caught.exception) if flag else state)", True),
            ("ArtifactRefuse", "self.assertEqual(state, str(caught.exception) if flag "
                               "else caught.exception.args[0])", False),
            ("ArtifactRefuse", "needle = ''\nself.assertIn(needle, str(caught.exception))", True),
            ("ArtifactRefuse", "pattern = '.*'\nself.assertRegex(str(caught.exception), pattern)", True),
            ("ArtifactRefuse", "expected = ArtifactRefuse\n"
                               "self.assertIs(type(caught.exception), expected)", True),
            ("ArtifactRefuse", "needle = 'headroom'\nself.assertIn(needle, str(caught.exception))", False),
        )
        for kind, checks, missing in cases:
            with self.subTest(kind=kind, checks=checks):
                path.write_text(
                    "from storage import Refuse as ArtifactRefuse\n"
                    "def test_x(self):\n"
                    f"    with self.assertRaises({kind}) as caught:\n"
                    "        run()\n"
                    + "".join(f"    {check}\n" for check in checks.splitlines())
                )
                self.assertEqual(bool(unchecked_refusals(path)), missing)


    def test_scan_resolves_local_literal_raise_patterns(self):
        path = temporary_root(self) / "refusal_scan_pattern_alias.py"
        path.write_text(
            "def test_x(self, dynamic, flag):\n"
            "    pattern = '.*'\n"
            "    copied = pattern\n"
            "    pattern = 'headroom'\n"
            "    self.assertRaisesRegex(Refuse, copied, run)\n"
            "    self.assertRaisesRegex(Refuse, pattern, run)\n"
            "    with self.assertRaisesRegex(Refuse, expected_regex=copied):\n"
            "        run()\n"
            "    if flag:\n"
            "        copied = dynamic\n"
            "    self.assertRaisesRegex(Refuse, copied, run)\n"
            "    self.assertRaisesRegex(Refuse, dynamic, run)\n"
        )
        self.assertEqual([line for _, _, line in unchecked_refusals(path)], [5, 7])

    def test_scan_distinguishes_reason_prefix_and_message_type(self):
        path = temporary_root(self) / "refusal_scan_prefix.py"
        for check, missing in (
            ("self.assertIsInstance(str(caught.exception), str)", True),
            ("message = str(caught.exception)\nself.assertIsInstance(message, (bytes, str))", True),
            ("self.assertIsInstance(caught.exception.__cause__, LookupError)", False),
            ("self.assertTrue(str(caught.exception).startswith('headroom'))", False),
            ("msg = str(caught.exception)\nneedle = 'headroom'\n"
             "self.assertTrue(expr=msg.startswith(needle))", False),
            ("self.assertTrue(str(caught.exception).startswith(''))", True),
            ("self.assertTrue(caught.exception)", True),
            ("self.assertTrue(False, msg=str(caught.exception))", True),
        ):
            with self.subTest(check=check):
                path.write_text(
                    "def test_x(self):\n"
                    "    with self.assertRaises(Refuse) as caught:\n"
                    "        run()\n"
                    + "".join(f"    {item}\n" for item in check.splitlines())
                )
                self.assertEqual(bool(unchecked_refusals(path)), missing)


if __name__ == "__main__":
    unittest.main()
