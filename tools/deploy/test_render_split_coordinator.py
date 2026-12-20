import ast
import json
import sys
import tempfile
from unittest.mock import patch
from pathlib import Path
import unittest
from render_split_coordinator import _literal_path_has_original_root, render
from split_test_fixture import TEMPLATE, OLD_ROOT
import hashlib

class RenderTest(unittest.TestCase):
    def test_accepts_a_trailing_main_guard_with_reversed_operands(self):
        raw = TEMPLATE.replace(b"__name__=='__main__'", b"'__main__'==__name__")
        self.assertNotEqual(raw, TEMPLATE)
        fresh = '/root/firecontroller-operations/release-fresh'
        rendered = render(raw, fresh, hashlib.sha256(raw).hexdigest(), OLD_ROOT)
        self.assertEqual(ast.parse(rendered).body[-1].test.left.id, '__name__')

    def test_multi_segment_literal_path_uses_component_boundaries(self):
        old_root = '/fixture/archive'
        for parts, expected in (
            (('/fixture', 'archive'), True),
            (('/fixture', 'archive', 'notes'), True),
            (('/fixture', 'archive-backup'), False),
            (('/fixture', 'other'), False),
            (('fixture', 'archive'), False),
        ):
            with self.subTest(parts=parts):
                node = ast.Call(
                    func=ast.Name(id='Path', ctx=ast.Load()),
                    args=[ast.Constant(value=part) for part in parts],
                    keywords=[],
                )
                self.assertIs(_literal_path_has_original_root(node, old_root), expected)

    def test_fixed_constructor_prefix_keeps_component_boundaries(self):
        root = '/fixture/archive'
        for component, expected in (('archive', True), ('archive-backup', False), ('other', False)):
            with self.subTest(component=component):
                node = ast.Call(
                    func=ast.Name(id='Path', ctx=ast.Load()),
                    args=[ast.Constant('/fixture'), ast.Constant(component), ast.Name(id='name', ctx=ast.Load())],
                    keywords=[],
                )
                self.assertIs(_literal_path_has_original_root(node, root), expected)

    def test_mixed_constructor_checks_absolute_literal_runs(self):
        root = '/fixture/archive'
        for parts, expected in (
            ((None, '/fixture', 'archive', 'notes'), True),
            ((None, '/fixture', 'archive-backup', 'notes'), False),
            ((None, '/fixture', 'archive', None, '/other'), True),
            (('/fixture', 'archive', None, '/other'), True),
            ((None, 'fixture', 'archive'), False),
            (('/fixture', 'archive', '/other'), False),
        ):
            with self.subTest(parts=parts):
                node = ast.Call(
                    func=ast.Name(id='Path', ctx=ast.Load()),
                    args=[ast.Name(id='name', ctx=ast.Load()) if part is None else ast.Constant(part) for part in parts],
                    keywords=[],
                )
                self.assertIs(_literal_path_has_original_root(node, root), expected)

    def test_constructor_refuses_composed_component_even_with_literal_prefix(self):
        for expression in (
            "Path('/fixture', 'report' + '.txt')",
            "Path('/fixture' + '/notes')",
        ):
            with self.subTest(expression=expression), self.assertRaisesRegex(
                ValueError, 'unsupported coordinator literal Path join',
            ):
                _literal_path_has_original_root(ast.parse(expression, mode='eval').body, '/fixture/archive')

    def test_nested_literal_path_operands_preserve_component_boundaries(self):
        for expression, root, expected in (
            ("Path('/fixture', Path('archive'), 'notes')", '/fixture/archive', True),
            ("Path(Path('/fixture', Path('archive')))", '/fixture/archive', True),
            ("Path('/fixture', Path('archive-backup'), 'notes')", '/fixture/archive', False),
            ("Path('/other', Path('/fixture', 'fresh'), 'notes')", '/fixture/fresh', True),
            ("Path('/fixture', Path(), 'notes')", '/fixture/notes', True),
        ):
            with self.subTest(expression=expression):
                node = ast.parse(expression, mode='eval').body
                self.assertIs(_literal_path_has_original_root(node, root), expected)
        for expression in (
            "Path('/fixture', Path(placeholder))",
            "Path('/fixture', Path('archive'), placeholder)",
        ):
            with self.subTest(expression=expression), self.assertRaisesRegex(
                ValueError, 'unsupported coordinator literal Path join',
            ):
                _literal_path_has_original_root(ast.parse(expression, mode='eval').body, '/fixture/archive')

    def test_literal_path_joins_are_resolved_only_for_literal_operands(self):
        old_root = '/fixture/archive'
        def fixture_path(name):
            return ast.Call(func=ast.Name(id='Path', ctx=ast.Load()),
                            args=[ast.Constant(value=name)], keywords=[])

        for component, expected in (('archive', True), ('archive-backup', False)):
            with self.subTest(component=component):
                joined = ast.BinOp(left=fixture_path('/fixture'), op=ast.Div(),
                                   right=ast.Constant(value=component))
                self.assertIs(_literal_path_has_original_root(joined, old_root), expected)
                nested = ast.BinOp(left=joined, op=ast.Div(), right=ast.Constant(value='note'))
                self.assertIs(_literal_path_has_original_root(nested, old_root), expected)

        name = ast.Name(id='placeholder', ctx=ast.Load())
        unsupported = ast.BinOp(left=fixture_path('/fixture/other'), op=ast.Div(), right=name)
        with self.assertRaisesRegex(ValueError, 'unsupported coordinator literal Path join'):
            _literal_path_has_original_root(unsupported, old_root)
        rebound = ast.BinOp(left=ast.Name(id='R', ctx=ast.Load()), op=ast.Div(), right=name)
        self.assertFalse(_literal_path_has_original_root(rebound, old_root))

    def test_native_joinpath_resolves_only_proven_literal_paths(self):
        old_root = '/fixture/archive'
        for expression, expected in (
            ("Path('/fixture').joinpath('archive')", True),
            ("Path('/fixture').joinpath('archive', 'notes')", True),
            ("Path('/fixture').joinpath('archive').joinpath('notes')", True),
            ("(Path('/fixture') / 'archive').joinpath('notes')", True),
            ("Path('/fixture').joinpath('archive-backup')", False),
            ("Path('/fixture/other').joinpath('notes')", False),
            ("R.joinpath('notes')", False),
        ):
            with self.subTest(expression=expression):
                node = ast.parse(expression, mode='eval').body
                self.assertIs(_literal_path_has_original_root(node, old_root), expected)
        for expression in (
            "Path('/fixture/archive').joinpath(placeholder)",
            "Path('/fixture/other').joinpath(placeholder)",
            "Path('/fixture/other') / placeholder",
        ):
            with self.subTest(expression=expression), self.assertRaisesRegex(
                ValueError, 'unsupported coordinator literal Path join',
            ):
                _literal_path_has_original_root(ast.parse(expression, mode='eval').body, old_root)

    def test_refuses_unclassified_compound_path_operand(self):
        node = ast.parse("'ordinary' / (first / second)", mode='eval').body
        with self.assertRaisesRegex(ValueError, 'unsupported coordinator literal Path join'):
            _literal_path_has_original_root(node, '/fixture')

    def test_reverse_path_literals_and_absolute_join_suffixes(self):
        root = '/fixture/archive'

        def path(value):
            return ast.Call(func=ast.Name(id='Path', ctx=ast.Load()),
                            args=[ast.Constant(value=value)], keywords=[])

        receiver = ast.Name(id='R', ctx=ast.Load())
        unknown_prefix = ast.Name(id='folder', ctx=ast.Load())
        for part, expected in (('archive', True), ('archive-backup', False)):
            with self.subTest(part=part):
                reverse = ast.BinOp(left=ast.Constant(value='/fixture'), op=ast.Div(), right=path(part))
                reset = ast.BinOp(left=receiver, op=ast.Div(), right=ast.Constant(value='/fixture'))
                division = ast.BinOp(left=reset, op=ast.Div(), right=ast.Constant(value=part))
                join = ast.Call(
                    func=ast.Attribute(value=receiver, attr='joinpath', ctx=ast.Load()),
                    args=[unknown_prefix, ast.Constant(value='/fixture'), ast.Constant(value=part)],
                    keywords=[],
                )
                for node in (reverse, division, join):
                    self.assertIs(_literal_path_has_original_root(node, root), expected)
        relative = ast.BinOp(left=receiver, op=ast.Div(), right=ast.Constant(value='archive'))
        self.assertFalse(_literal_path_has_original_root(relative, root))

    def test_keeps_a_distinct_lexical_sibling(self):
        before, after = TEMPLATE.split(b"if __name__=='__main__':", 1)
        sibling = OLD_ROOT + '-rollback'
        raw = before + f"RELATED = Path({sibling!r})\n".encode() + b"if __name__=='__main__':" + after
        fresh = '/root/firecontroller-operations/release-fresh'
        rendered = render(raw, fresh, hashlib.sha256(raw).hexdigest(), OLD_ROOT)
        self.assertIn(f"RELATED = Path({sibling!r})", rendered)

    def test_fresh_root_cannot_alias_a_distinct_retained_sibling(self):
        before, after = TEMPLATE.split(b"if __name__=='__main__':", 1)
        sibling = OLD_ROOT + '-rollback'
        raw = before + f"RELATED = Path({sibling!r})\n".encode() + b"if __name__=='__main__':" + after
        with self.assertRaisesRegex(ValueError, 'fresh operation root matches'):
            render(raw, sibling, hashlib.sha256(raw).hexdigest(), OLD_ROOT)

    def test_fresh_root_cannot_contain_a_retained_literal_path(self):
        before, after = TEMPLATE.split(b"if __name__=='__main__':", 1)
        fresh = '/root/firecontroller-operations/release-fresh'
        for expression, conflicts in (
            (repr(fresh + '/cache'), True),
            (repr((fresh + '/nested/../cache').encode()), True),
            ("Path('/root/firecontroller-operations').joinpath('release-fresh', 'cache')", True),
            ("Path('/root/firecontroller-operations', 'release-fresh', 'cache')", True),
            ("Path('/root/firecontroller-operations') / 'release-fresh/cache'", True),
            (f"Path({fresh + '-sibling/cache'!r})", False),
        ):
            with self.subTest(expression=expression):
                addition = f"def retained():\n    return {expression}\n".encode()
                raw = before + addition + b"if __name__=='__main__':" + after
                if conflicts:
                    with self.assertRaisesRegex(ValueError, 'fresh operation root matches'):
                        render(raw, fresh, hashlib.sha256(raw).hexdigest(), OLD_ROOT)
                else:
                    rendered = render(raw, fresh, hashlib.sha256(raw).hexdigest(), OLD_ROOT)
                    self.assertIn(addition.decode(), rendered)

    def test_exact_existing_functions_and_fresh_entry(self):
        raw=TEMPLATE
        fresh='/root/firecontroller-operations/release-prepared-proof-only'
        result=render(raw,fresh,hashlib.sha256(raw).hexdigest(),OLD_ROOT);ast.parse(result)
        original=raw.decode().split("if __name__=='__main__':",1)[0]
        self.assertEqual(result.split("if __name__=='__main__':",1)[0],original.replace(OLD_ROOT,fresh))
        self.assertNotIn(OLD_ROOT,result)
        # Verify the generated guard against its real sys.argv source.
        # Do not execute the generated entrypoint in this contract test.
        bootstrap = ast.parse(result).body[-1].body[0].value
        self.assertEqual(bootstrap.func.id, 'exec')
        loader = ast.parse(bootstrap.args[0].value)
        actual_guard = loader.body[1]
        expected_guard = ast.parse(
            "if len(sys.argv) != 2 or sys.argv[1] not in "
            "('--prepare-reviewed-image', '--admit-reviewed-operation'):\n"
            "    raise SystemExit('explicit split operation mode required')"
        ).body[0]
        self.assertEqual(ast.dump(actual_guard), ast.dump(expected_guard))
        for invalid in [OLD_ROOT,fresh+'/../old','/tmp/operation']:
            with self.assertRaises(ValueError):render(raw,invalid,hashlib.sha256(raw).hexdigest(),OLD_ROOT)
        with self.assertRaises(ValueError):render(raw+b'\n',fresh,hashlib.sha256(raw).hexdigest(),OLD_ROOT)

    def test_reviewed_template_encoding_and_newlines_preserve_exact_digest_requirement(self):
        fresh = '/root/firecontroller-operations/release-fresh'
        original_digest = hashlib.sha256(TEMPLATE).hexdigest()
        for bom, newline in ((b'', b'\r'), (b'', b'\r\n'), (b'\xef\xbb\xbf', b'\n'),
                             (b'\xef\xbb\xbf', b'\r\n')):
            with self.subTest(bom=bom, newline=newline):
                raw = bom + TEMPLATE.replace(b'\n', newline)
                with self.assertRaisesRegex(ValueError, 'unqualified coordinator template'):
                    render(raw, fresh, original_digest, OLD_ROOT)
                rendered = render(raw, fresh, hashlib.sha256(raw).hexdigest(), OLD_ROOT)
                ast.parse(rendered)
                original_prefix = raw.decode('utf-8-sig').split("if __name__=='__main__':", 1)[0]
                self.assertEqual(rendered.split("if __name__=='__main__':", 1)[0],
                                 original_prefix.replace(OLD_ROOT, fresh))

    def test_preserves_typed_bindings_and_helper_expressions_without_evaluation(self):
        before, after = TEMPLATE.split(b"if __name__=='__main__':", 1)
        addition = (b'ATTEMPTS: int = 3\nLABEL: str = "synthetic"\n'
                    b'OTHER: Path = Path("/synthetic/other")\n'
                    b'def fixture_helper(snapshot):\n'
                    b'    return snapshot.label, R / LABEL\n')
        raw = before + addition + b"if __name__=='__main__':" + after
        fresh = '/root/firecontroller-operations/release-fresh'
        rendered = render(raw, fresh, hashlib.sha256(raw).hexdigest(), OLD_ROOT)
        retained = rendered.split("if __name__=='__main__':", 1)[0]
        expected = (before + addition).decode().replace(OLD_ROOT, fresh).replace('R / LABEL', "R / 'synthetic'")
        self.assertEqual(ast.dump(ast.parse(retained)), ast.dump(ast.parse(expected)))

    def test_rewrites_the_proven_relative_component_independent_of_name(self):
        before, after = TEMPLATE.split(b"if __name__=='__main__':", 1)
        addition = (b'OUTPUT_NAME: str = "summary-file"\n'
                    b'def fixture_helper():\n'
                    b'    return R / OUTPUT_NAME\n')
        raw = before + addition + b"if __name__=='__main__':" + after
        fresh = '/root/firecontroller-operations/release-fresh'
        rendered = render(raw, fresh, hashlib.sha256(raw).hexdigest(), OLD_ROOT)
        retained = rendered.split("if __name__=='__main__':", 1)[0]
        expected = (before + addition).decode().replace(OLD_ROOT, fresh).replace(
            'R / OUTPUT_NAME', "R / 'summary-file'")
        self.assertEqual(ast.dump(ast.parse(retained)), ast.dump(ast.parse(expected)))

    def test_keeps_root_values_and_literal_relative_paths(self):
        before, after = TEMPLATE.split(b"if __name__=='__main__':", 1)
        authored = b"def fixture_setup():\n    return call(R, output=R / 'notes/file.json')\n"
        raw = before + authored + b"if __name__=='__main__':" + after
        fresh = '/root/firecontroller-operations/release-fresh'
        self.assertIn(authored.decode(), render(raw, fresh, hashlib.sha256(raw).hexdigest(), OLD_ROOT))

    def test_refuses_unknown_explicit_root_relative_path_form(self):
        before, after = TEMPLATE.split(b"if __name__=='__main__':", 1)
        authored = b"def fixture_helper():\n    return R / make_component()\n"
        raw = before + authored + b"if __name__=='__main__':" + after
        fresh = '/root/firecontroller-operations/release-fresh'
        with self.assertRaisesRegex(ValueError, 'unsupported coordinator root-relative path form'):
            render(raw, fresh, hashlib.sha256(raw).hexdigest(), OLD_ROOT)

    def test_comments_and_canonical_sibling_paths_are_not_old_root_references(self):
        prefix, entry = TEMPLATE.split(b"if __name__=='__main__':", 1)
        addition = f'# Reviewed from {OLD_ROOT}\nBACKUP=Path({(OLD_ROOT + "-rollback")!r})\n'.encode()
        template = prefix + addition + b"if __name__=='__main__':" + entry
        rendered = render(template, '/root/firecontroller-operations/release-fresh',
                          hashlib.sha256(template).hexdigest(), OLD_ROOT)
        self.assertIn(addition.decode(), rendered)

    def test_other_old_root_references_are_still_refused(self):
        before, after = TEMPLATE.split(b"if __name__=='__main__':", 1)
        for reference in (f'Path({OLD_ROOT!r})', f'{(OLD_ROOT + "/resource")!r}',
                          f'{OLD_ROOT.encode()!r}', f'f"{OLD_ROOT}{{dynamic}}"',
                          f'f"{OLD_ROOT}-sibling{{dynamic}}"',
                          f'Path({(OLD_ROOT + "-sibling/../" + Path(OLD_ROOT).name)!r})'):
            with self.subTest(reference=reference):
                template = before + f'OTHER={reference}\n'.encode() + b"if __name__=='__main__':" + after
                with self.assertRaisesRegex(ValueError, 'another reference to the original operation root'):
                    render(template, '/root/firecontroller-operations/release-fresh',
                           hashlib.sha256(template).hexdigest(), OLD_ROOT)

    def test_reviewed_bindings_cannot_shadow_bootstrap(self):
        before, after = TEMPLATE.split(b"if __name__=='__main__':", 1)
        for declaration in (b'globals = {}', b'import math as exec', b'__builtins__ = {}',
                            b'def setup():\n    global globals\n    globals = {}'):
            with self.subTest(declaration=declaration):
                template = before + declaration + b"\nif __name__=='__main__':" + after
                with self.assertRaisesRegex(ValueError, 'shadows split loader bootstrap'):
                    render(template, '/root/firecontroller-operations/release-fresh',
                           hashlib.sha256(template).hexdigest(), OLD_ROOT)

    def test_helper_parameters_cannot_bind_root(self):
        entry = b"if __name__=='__main__':"
        fresh = '/root/firecontroller-operations/release-fresh'
        for parameters in (b'R', b'R, /', b'*, R', b'*R', b'**R'):
            with self.subTest(parameters=parameters):
                helper = b'def fixture_helper(' + parameters + b'):\n    return None\n'
                raw = TEMPLATE.replace(entry, helper + entry)
                with self.assertRaisesRegex(ValueError, 'exact original operation root'):
                    render(raw, fresh, hashlib.sha256(raw).hexdigest(), OLD_ROOT)

        helper = b'def fixture_helper(snapshot):\n    return snapshot.label\n'
        raw = TEMPLATE.replace(entry, helper + entry)
        rendered = render(raw, fresh, hashlib.sha256(raw).hexdigest(), OLD_ROOT)
        self.assertIn(helper.decode(), rendered)

    def test_helper_global_root_declaration_remains_refused(self):
        raw = TEMPLATE.replace(b"if __name__=='__main__':",
                               b"def fixture_helper():\n    global R\nif __name__=='__main__':")
        with self.assertRaisesRegex(ValueError, 'exact original operation root'):
            render(raw, '/root/firecontroller-operations/release-fresh',
                   hashlib.sha256(raw).hexdigest(), OLD_ROOT)

    def test_rejects_partial_root_binding(self):
        fresh = '/root/firecontroller-operations/release-new'
        with self.assertRaisesRegex(ValueError, 'exact original operation root'):
            render(TEMPLATE, fresh, hashlib.sha256(TEMPLATE).hexdigest(), OLD_ROOT.removesuffix('-template'))

    def test_locates_spaced_main_guard_without_matching_comment(self):
        raw = TEMPLATE.replace(b"if __name__=='__main__':",
                               b"# if __name__=='__main__': a comment\nif __name__ == '__main__':")
        fresh = '/root/firecontroller-operations/release-new'
        result = render(raw, fresh, hashlib.sha256(raw).hexdigest(), OLD_ROOT)
        ast.parse(result)
        self.assertIn('a comment', result)

    def test_rejects_additional_root_bindings(self):
        fresh = '/root/firecontroller-operations/release-new'
        for line in (b"R: str = 'fixture'", b"R, label = ('fixture', 1)", b"import math as R"):
            with self.subTest(line=line):
                raw = TEMPLATE.replace(b"if __name__=='__main__':", line + b"\nif __name__=='__main__':")
                with self.assertRaisesRegex(ValueError, 'exact original operation root'):
                    render(raw, fresh, hashlib.sha256(raw).hexdigest(), OLD_ROOT)

    def test_root_binding_must_be_executable_top_level(self):
        original = f"R=Path('{OLD_ROOT}')".encode()
        fixture = TEMPLATE.replace(original, b"'''\n" + original + b"\n'''\nR=Path('/unrelated')")
        with self.assertRaisesRegex(ValueError, 'exact original operation root'):
            render(fixture, '/root/firecontroller-operations/release-new',
                   hashlib.sha256(fixture).hexdigest(), OLD_ROOT)

    def test_verified_import_and_refusal_before_any_fixture_module_load(self):
        fresh = '/root/firecontroller-operations/release-new'
        rendered = render(TEMPLATE, fresh, hashlib.sha256(TEMPLATE).hexdigest(), OLD_ROOT)
        body = rendered.split("if __name__=='__main__':", 1)[1]
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            files = {
                'coordinator_split_adapter.py': (
                    b'from dataclasses import dataclass\n'
                    b'from artifact_retention import marker\n'
                    b'@dataclass(frozen=True, kw_only=True)\n'
                    b'class OperationalContext:\n'
                    b'    root: Path\n'
                    b'    source: str\n'
                    b'    release_lease: Path\n'
                    b'    call: object\n'
                    b'    preimage: object\n'
                    b'    window: object\n'
                    b'    prior_image: str | None = None\n'
                    b'def run(operational, mode, manifest_bytes):\n'
                    b'    operational.call(marker, mode, manifest_bytes)\n'),
                'prepared_release.py': b'',
                'prepared_image_content.py': b'',
                'owned_group.py': b'',
                'release/tools/deploy/artifact_retention.py': b'marker = "verified source"\n',
                'image.py': b'', 'rollout.py': b'', 'canonical-proof.json': b'', 'release/bin/fcd': b'',
            }
            modules = {'coordinator_split_adapter.py', 'prepared_release.py',
                       'prepared_image_content.py', 'owned_group.py', 'release/tools/deploy/artifact_retention.py'}
            load_markers = {name: root / ('loaded-' + Path(name).stem) for name in modules}
            hashes = {}
            for name, content in files.items():
                path = root / name
                path.parent.mkdir(parents=True, exist_ok=True)
                if name in modules:
                    content = (f'from pathlib import Path\nPath({str(load_markers[name])!r}).touch()\n'
                               .encode() + content)
                path.write_bytes(content)
                hashes[name] = hashlib.sha256(content).hexdigest()
            manifest_bytes = (json.dumps(hashes, indent=2) + '\n').encode('utf-8')
            (root / 'execution-hashes.json').write_bytes(manifest_bytes)
            (root / 'execution-review.json').write_text(json.dumps(
                dict(state='independently_reviewed', source='fixture', hashes=hashes)))
            names = ('artifact_retention', 'prepared_release', 'prepared_image_content', 'owned_group', 'coordinator_split_adapter')
            code = compile('if True:' + body, '<rendered entrypoint>', 'exec')
            for tampered in (False, 'file', 'manifest', 'incomplete'):
                with (self.subTest(tampered=tampered), patch.dict(sys.modules),
                      patch.object(sys, 'argv', ['script', '--prepare-reviewed-image'])):
                    for name in names:
                        sys.modules.pop(name, None)
                    for marker in load_markers.values():
                        marker.unlink(missing_ok=True)
                    context = dict(R=root, SOURCE='fixture', RELEASE_LEASE=root / 'release.lock',
                                   target='firecontroller')
                    context['call'] = lambda *received: context.__setitem__('received', received)
                    context['window'] = lambda: None
                    exec('def preimage(): return target', context)
                    if tampered == 'incomplete':
                        current = {k:v for k,v in hashes.items() if k != 'rollout.py'}
                        (root / 'rollout.py').write_bytes(files['rollout.py'])
                        (root / 'execution-hashes.json').write_text(json.dumps(current))
                        (root / 'execution-review.json').write_text(json.dumps(
                            dict(state='independently_reviewed', source='fixture', hashes=current)))
                        with self.assertRaisesRegex(SystemExit, 'execution manifest is incomplete'):
                            exec(code, context)
                        self.assertFalse(any(marker.exists() for marker in load_markers.values()))
                    elif tampered:
                        (root / 'rollout.py').write_text('# changed inert fixture\n')
                        expected = r'operation input changed: rollout[.]py'
                        if tampered == 'manifest':
                            current = dict(hashes, **{'rollout.py': hashlib.sha256(
                                (root / 'rollout.py').read_bytes()).hexdigest()})
                            (root / 'execution-hashes.json').write_text(json.dumps(current))
                            expected = 'exact independent execution review required'
                        with self.assertRaisesRegex(SystemExit, expected):
                            exec(code, context)
                        self.assertNotIn('received', context)
                        self.assertFalse(any(marker.exists() for marker in load_markers.values()))
                    else:
                        exec(code, context)
                        self.assertEqual(context['preimage'](), 'firecontroller')
                        self.assertEqual(context['received'], ('verified source', '--prepare-reviewed-image', manifest_bytes))
                        self.assertEqual(Path(sys.modules['artifact_retention'].__file__),
                                         root / 'release/tools/deploy/artifact_retention.py')
                        self.assertTrue(all(marker.exists() for marker in load_markers.values()))

if __name__=='__main__':unittest.main()
