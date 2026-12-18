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


def refusal_type(node):
    names = node.elts if isinstance(node, ast.Tuple) else [node]
    for entry in names:
        name = entry.attr if isinstance(entry, ast.Attribute) else getattr(entry, "id", "")
        if "Refus" in name or name == "ScopedFailureOutputUnresolved":
            return True
    return False


def reason_checked(nodes, writes, name, after):
    def reads_exception(node):
        return any(isinstance(n, ast.Attribute) and n.attr == "exception"
                   and isinstance(n.value, ast.Name) and n.value.id == name for n in ast.walk(node))

    aliases = {node.targets[0].id: node.lineno for node in nodes
               if isinstance(node, ast.Assign) and node.lineno > after and len(node.targets) == 1
               and isinstance(node.targets[0], ast.Name) and writes.count(node.targets[0].id) == 1
               and reads_exception(node.value)}
    for node in nodes:
        if not (isinstance(node, ast.Call) and node.lineno > after and isinstance(node.func, ast.Attribute)
                and isinstance(node.func.value, ast.Name) and node.func.value.id == "self"
                and node.func.attr in ("assertIn", "assertEqual", "assertIs", "assertIsInstance",
                                       "assertNotIsInstance", "assertRegex")):
            continue
        if any(reads_exception(arg) or any(isinstance(part, ast.Name)
               and aliases.get(part.id, node.lineno) < node.lineno for part in ast.walk(arg))
               for arg in node.args):
            return True
    return False


def unchecked_refusals(path):
    tree = ast.parse(path.read_text(), str(path))
    found = []
    for function in ast.walk(tree):
        if not isinstance(function, (ast.FunctionDef, ast.AsyncFunctionDef)):
            continue
        nodes = list(ast.walk(function))
        writes = [n.id for n in nodes if isinstance(n, ast.Name) and isinstance(n.ctx, ast.Store)]
        bound = {id(item.context_expr): item.optional_vars.id
                 for node in nodes if isinstance(node, (ast.With, ast.AsyncWith))
                 for item in node.items if isinstance(item.optional_vars, ast.Name)}
        for call in nodes:
            if not (isinstance(call, ast.Call) and isinstance(call.func, ast.Attribute)
                    and call.func.attr == "assertRaises" and call.args and refusal_type(call.args[0])):
                continue
            name = bound.get(id(call))
            if name is None or writes.count(name) != 1 or not reason_checked(nodes, writes, name, call.lineno):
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
        self.assertEqual([line for _, _, line in unchecked_refusals(path)], [2, 4, 7])


if __name__ == "__main__":
    unittest.main()
