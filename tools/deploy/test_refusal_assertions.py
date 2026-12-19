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


def type_names(node):
    entries = node.elts if isinstance(node, ast.Tuple) else [node]
    return frozenset(entry.attr if isinstance(entry, ast.Attribute)
                     else getattr(entry, "id", "") for entry in entries)


def scope_nodes(function):
    pending = list(reversed(function.body))
    while pending:
        node = pending.pop()
        if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef, ast.Lambda)):
            continue
        yield node
        pending.extend(reversed(list(ast.iter_child_nodes(node))))


def reason_checked(nodes, writes, name, after, caught_types):
    def reads_exception(node):
        return any(isinstance(n, ast.Attribute) and n.attr == "exception"
                   and isinstance(n.value, ast.Name) and n.value.id == name for n in ast.walk(node))

    assignments = {node.targets[0].id: node for node in nodes
               if isinstance(node, ast.Assign) and node.lineno > after and len(node.targets) == 1
               and isinstance(node.targets[0], ast.Name) and writes.count(node.targets[0].id) == 1
               and reads_exception(node.value)}
    aliases = {key: node.lineno for key, node in assignments.items()}
    alias_values = {key: node.value for key, node in assignments.items()}
    for node in nodes:
        if not (isinstance(node, ast.Call) and node.lineno > after and isinstance(node.func, ast.Attribute)
                and isinstance(node.func.value, ast.Name) and node.func.value.id == "self"
                and node.func.attr in ("assertIn", "assertEqual", "assertIs", "assertIsInstance",
                                       "assertRegex")):
            continue
        if node.func.attr == "assertIsInstance" and len(node.args) >= 2:
            subject, expected = node.args[:2]
            if isinstance(subject, ast.Name) and aliases.get(subject.id, node.lineno) < node.lineno:
                subject = alias_values[subject.id]
            direct = (isinstance(subject, ast.Attribute) and subject.attr == "exception"
                      and isinstance(subject.value, ast.Name) and subject.value.id == name)
            if direct and caught_types <= type_names(expected):
                continue
        if any(reads_exception(arg) or any(isinstance(part, ast.Name)
               and aliases.get(part.id, node.lineno) < node.lineno for part in ast.walk(arg))
               for arg in node.args):
            return True
    return False


def adjacent_binding_check(function, call, name, caught_types):
    """For reused names, prove only a direct assertion in the same straight-line suite."""
    for binding, following in zip(function.body, function.body[1:]):
        if not (isinstance(binding, (ast.With, ast.AsyncWith)) and len(binding.items) == 1
                and binding.items[0].context_expr is call
                and isinstance(following, ast.Expr) and isinstance(following.value, ast.Call)):
            continue
        if any(isinstance(n, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef, ast.Lambda))
               or isinstance(n, ast.Name) and n.id == name
               and isinstance(n.ctx, (ast.Store, ast.Del))
               for statement in (*binding.body, following) for n in ast.walk(statement)):
            return False
        return reason_checked([following.value], [], name, binding.end_lineno, caught_types)
    return False


def unchecked_refusals(path):
    tree = ast.parse(path.read_text(), str(path))
    found = []
    for function in ast.walk(tree):
        if not isinstance(function, (ast.FunctionDef, ast.AsyncFunctionDef)):
            continue
        nodes = list(scope_nodes(function))
        writes = [n.id for n in nodes if isinstance(n, ast.Name) and isinstance(n.ctx, ast.Store)]
        bound = {id(item.context_expr): item.optional_vars.id
                 for node in nodes if isinstance(node, (ast.With, ast.AsyncWith))
                 for item in node.items if isinstance(item.optional_vars, ast.Name)}
        for call in nodes:
            if not (isinstance(call, ast.Call) and isinstance(call.func, ast.Attribute)
                    and call.func.attr == "assertRaises" and call.args):
                continue
            caught_types = type_names(call.args[0])
            if not caught_types & REFUSAL_TYPES:
                continue
            name = bound.get(id(call))
            if name is None or not (
                    reason_checked(nodes, writes, name, call.lineno, caught_types)
                    if writes.count(name) == 1
                    else adjacent_binding_check(function, call, name, caught_types)):
                found.append((path.name, function.name, call.lineno))
    return found


class RefusalAssertionTest(unittest.TestCase):
    def test_refusal_assertions_name_the_expected_reason(self):
        found = [hit for path in sorted(HERE.glob("test_*.py")) for hit in unchecked_refusals(path)]
        unexpected = [hit for hit in found if hit[:2] not in UNCHECKED]
        self.assertEqual(unexpected, [], "use assertRaisesRegex with the refusal message, "
                                         "or inspect the raised exception")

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


if __name__ == "__main__":
    unittest.main()
