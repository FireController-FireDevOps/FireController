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
    return any("Refus" in (n.attr if isinstance(n, ast.Attribute) else getattr(n, "id", ""))
               for n in names)


def unchecked_refusals(path):
    tree = ast.parse(path.read_text(), str(path))
    found = []
    for function in ast.walk(tree):
        if not isinstance(function, (ast.FunctionDef, ast.AsyncFunctionDef)):
            continue
        inspected = {node.value.id for node in ast.walk(function)
                     if isinstance(node, ast.Attribute) and node.attr == "exception"
                     and isinstance(node.value, ast.Name)}
        bound = {id(item.context_expr): item.optional_vars.id
                 for node in ast.walk(function) if isinstance(node, (ast.With, ast.AsyncWith))
                 for item in node.items if isinstance(item.optional_vars, ast.Name)}
        for call in ast.walk(function):
            if (isinstance(call, ast.Call) and isinstance(call.func, ast.Attribute)
                    and call.func.attr == "assertRaises" and call.args
                    and refusal_type(call.args[0]) and bound.get(id(call)) not in inspected):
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
                  "    with self.assertRaises(ValueError):\n        run()\n")
        path = temporary_root(self) / "refusal_scan_probe.py"
        path.write_text(source)
        self.assertEqual(unchecked_refusals(path), [("refusal_scan_probe.py", "test_x", 2)])


if __name__ == "__main__":
    unittest.main()
