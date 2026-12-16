import ast
import types
from pathlib import Path
import unittest
from render_split_coordinator import render
from split_test_fixture import TEMPLATE, OLD_ROOT
import hashlib

class RenderTest(unittest.TestCase):
    def test_exact_existing_functions_and_fresh_entry(self):
        raw=TEMPLATE
        fresh='/root/firecontroller-operations/release-prepared-proof-only'
        result=render(raw,fresh,hashlib.sha256(raw).hexdigest(),OLD_ROOT);ast.parse(result)
        original=raw.decode().split("if __name__=='__main__':",1)[0]
        self.assertEqual(result.split("if __name__=='__main__':",1)[0],original.replace(OLD_ROOT,fresh))
        self.assertNotIn(OLD_ROOT,result)
        self.assertIn('run(globals(),sys.argv[1])',result)
        load = result.index("exec(compile(verified_sources[filename]")
        self.assertLess(result.index("review=json.loads"), load)
        self.assertLess(result.index("execution manifest is incomplete"), load)
        self.assertLess(result.index("hashlib.sha256(content).hexdigest()"), load)
        self.assertNotIn("sys.path.insert(", result)
        main = result.split("if __name__=='__main__':", 1)[1]
        code = compile('if True:' + main, '<rendered entrypoint>', 'exec', optimize=2)
        with self.assertRaisesRegex(SystemExit, 'explicit split operation mode required'):
            exec(code, {'sys': types.SimpleNamespace(argv=['script'])})
        for invalid in [OLD_ROOT,fresh+'/../old','/tmp/operation']:
            with self.assertRaises(ValueError):render(raw,invalid,hashlib.sha256(raw).hexdigest(),OLD_ROOT)
        with self.assertRaises(ValueError):render(raw+b'\n',fresh,hashlib.sha256(raw).hexdigest(),OLD_ROOT)

if __name__=='__main__':unittest.main()
