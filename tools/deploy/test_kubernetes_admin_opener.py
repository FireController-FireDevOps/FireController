"""Offline check of the administrative HTTP opener configuration."""
import ast
from pathlib import Path
import unittest
from unittest.mock import patch
import urllib.request


class AdminHTTPOpener(unittest.TestCase):
    def test_explicit_empty_proxy_preserves_redirect_and_https_handlers(self):
        source = Path(__file__).with_name("kubernetes.py").read_text(encoding="utf-8")
        tree = ast.parse(source)
        redirect = next(node for node in tree.body if isinstance(node, ast.ClassDef) and node.name == "NoRedirect")
        calls = [node for node in ast.walk(tree) if isinstance(node, ast.Call)
                 and ast.unparse(node.func) == "urllib.request.build_opener"]
        self.assertEqual(len(calls), 1)
        scope = {"urllib": urllib}
        exec(compile(ast.Module(body=[redirect], type_ignores=[]), "<redirect>", "exec"), scope)
        code = compile(ast.Expression(body=calls[0]), "<opener>", "eval")
        with patch.object(urllib.request, "getproxies", side_effect=AssertionError("ambient proxy lookup")):
            opener = eval(code, scope)
        self.assertTrue(any(isinstance(handler, scope["NoRedirect"]) for handler in opener.handlers))
        self.assertTrue(any(isinstance(handler, urllib.request.HTTPSHandler) for handler in opener.handlers))
        self.assertFalse(any(getattr(handler, "proxies", {}) for handler in opener.handlers))
