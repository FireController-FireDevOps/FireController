import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import prepare_rehearsal
import prepare_successor


class SuccessorPathTests(unittest.TestCase):
    def test_shell_boundaries_distinguish_quoted_argument_text(self):
        for text in (
            '/bin/printf "%s" "&&" "time"',
            "/bin/printf '%s' '&&' time",
            r'/bin/printf "%s" \&\& time',
        ):
            with self.subTest(text=text):
                self.assertEqual(prepare_successor.shell_operands(text), ['/bin/printf', '%s', '&&', 'time'])
        with self.assertRaisesRegex(ValueError, 'unsupported successor command prefix'):
            prepare_successor.shell_operands('/bin/printf "%s" placeholder && time')

    def test_bounded_publication_directory_is_outside_rehearsal_root(self):
        root = '/fixture/rehearsals'
        template = b'pass\n'
        manifest = {
            'source': 'fixture', 'original_operation': '/fixture/original',
            'sha256': dict.fromkeys(('image_layers.py', 'image-next-template.py', 'rollout-next-template.py'),
                                    hashlib.sha256(template).hexdigest()),
            'rehearsal_policy': {'root': root},
        }
        for directory, refused in ((root, True), (root + '/child', True),
                                    (root + '-sibling', False), ('/fixture/publish', False)):
            with self.subTest(directory=directory), \
                    patch.object(Path, 'resolve', lambda path: path), \
                    patch.object(Path, 'is_dir', return_value=True), \
                    patch.object(prepare_successor, 'bounded_regular_file',
                                 side_effect=[(json.dumps(manifest).encode(), None)] + [(template, None)] * 3), \
                    patch.object(prepare_successor, 'render', return_value='pass\n'), \
                    patch.object(prepare_successor, 'bind_successor_root', return_value='pass\n'), \
                    patch.object(prepare_successor, 'references_root', side_effect=[False, True] * 2), \
                    patch.object(prepare_successor, 'publish_outputs') as publish:
                args = (Path('/fixture/package'), Path(directory), {'mode': 'bounded'})
                if refused:
                    with self.assertRaisesRegex(ValueError, 'outside the bounded rehearsal root'):
                        prepare_successor.prepare(*args)
                    publish.assert_not_called()
                else:
                    self.assertEqual(prepare_successor.prepare(*args)['state'], 'prepared_only')
                    self.assertEqual(publish.call_args.args[0], Path(directory))

    def test_literal_shell_command_requires_text(self):
        self.assertFalse(prepare_successor.references_root(
            'os.system("echo healthy")', '/fixture/retired'))
        with self.assertRaisesRegex(ValueError, 'shell command must be a text literal'):
            prepare_successor.references_root('os.system(b"echo healthy")', '/fixture/retired')

    def test_rejects_unmodeled_redirections_before_nested_shell_operand(self):
        for command in ("sh >fixture.txt -c 'echo marker'",
                        "sh 2>fixture.txt -c 'echo marker'",
                        "sh -e >fixture.txt -c 'echo marker'"):
            with self.subTest(command=command):
                with self.assertRaisesRegex(ValueError, "redirection before command operand"):
                    prepare_successor.shell_operands(command)
        trailing = prepare_successor.shell_operands("sh -c 'echo marker' >fixture.txt")
        self.assertIn("marker", trailing)
        self.assertIn("fixture.txt", trailing)
        self.assertEqual(prepare_successor.shell_command_index(["sh", "-c", "echo marker"], 1), 2)

    def test_shell_command_parser_stops_at_first_command_operand(self):
        argv = ['bash', '-o', 'pipefail', '-c', 'printf ok', 'label', '-c', 'if']
        def source(arguments):
            return f'subprocess.run({arguments!r})'

        self.assertFalse(prepare_successor.references_root(source(argv), '/fixture/old'))
        self.assertTrue(prepare_successor.references_root(source(argv + ['/fixture/old/data']), '/fixture/old'))
        terminated = ['bash', '-c', '--', 'sh -c "cat /fixture/old/data"']
        self.assertTrue(prepare_successor.references_root(source(terminated), '/fixture/old'))

    def test_shell_command_index_allows_only_modeled_options(self):
        benign = (
            (['sh', '-c', 'echo marker'], 2),
            (['sh', '-e', '-c', 'echo marker'], 3),
            (['sh', '-ec', 'echo marker'], 2),
            (['bash', '-o', 'pipefail', '-c', '--', 'echo marker'], 5),
            (['sh', '/fixture/script'], None),
        )
        for argv, expected in benign:
            with self.subTest(argv=argv):
                self.assertEqual(prepare_successor.shell_command_index(argv, 1), expected)
        for options in (['--unmodeled'], ['-Q'], ['-o', 'placeholder']):
            argv = ['sh', *options, '-c', 'echo marker']
            with self.subTest(options=options):
                with self.assertRaisesRegex(ValueError, 'unsupported successor shell invocation options'):
                    prepare_successor.shell_command_index(argv, 1)

    def test_root_binding_accepts_literal_colons_in_canonical_paths(self):
        original, fresh = "/fixture/slot:old", "/fixture/slot:new"
        template = f"from pathlib import Path\nR = Path({original!r})\n"
        self.assertIn(f"R = Path({fresh!r})", prepare_successor.bind_successor_root(
            template, original, fresh,
        ))
        for bad_root in ("fixture/slot:new", "/fixture/./slot:new", "/fixture/../slot:new"):
            with self.subTest(bad_root=bad_root):
                with self.assertRaisesRegex(ValueError, "canonical root paths required"):
                    prepare_successor.bind_successor_root(template, original, bad_root)
        with self.assertRaisesRegex(ValueError, "disjoint root paths required"):
            prepare_successor.bind_successor_root(template, original, original + "/child")

    def test_shell_scanner_refuses_unsupported_brace_control_tokens(self):
        for word in ("{", "}"):
            with self.subTest(word=word):
                with self.assertRaisesRegex(ValueError, "unsupported successor shell control syntax"):
                    prepare_successor.shell_operands(word)
                self.assertIn(word, prepare_successor.shell_operands(f"printf '%s' '{word}'"))

    def test_root_binding_distinguishes_literal_siblings_from_original_paths(self):
        original, fresh = "/fixture/op1", "/fixture/new"
        prefix = f"from pathlib import Path\nR = Path({original!r})\n"
        sibling = "/fixture/op10/status"
        bound = prepare_successor.bind_successor_root(prefix + f"p = Path({sibling!r})\n",
                                                     original, fresh)
        self.assertIn(f"Path({sibling!r})", bound)
        self.assertFalse(prepare_successor.references_root(bound, original))
        self.assertTrue(prepare_successor.references_root(bound, fresh))
        for path in (original, original + "/status", "path=" + original,
                     "/fixture/op10/../op1/status"):
            with self.subTest(path=path), self.assertRaisesRegex(ValueError, "another literal"):
                prepare_successor.bind_successor_root(prefix + f"p = Path({path!r})\n",
                                                      original, fresh)

    def test_bare_exec_keeps_nested_literal_command_position(self):
        direct = prepare_successor.shell_operands("sh -c 'echo marker'")
        through_exec = prepare_successor.shell_operands("exec sh -c 'echo marker'")
        self.assertEqual(through_exec[1:], direct)
        self.assertIn("marker", through_exec)
        with self.assertRaisesRegex(ValueError, 'unsupported successor exec options'):
            prepare_successor.shell_operands("exec -a placeholder echo marker")

    def test_renderer_refuses_incompatible_storage_before_preparing_package(self):
        base = Path('/fixture').resolve()
        policy = {name: str(base / name) for name in prepare_rehearsal.FIELDS}
        policy.update(source_lease_uid=None, source_owner_uid=None)
        config = dict(mode='bounded', operation='fixture', revision='b' * 40,
                      source=str(base / 'source'), runner=str(base / 'runner'),
                      source_sha256='a' * 64, runner_sha256='a' * 64)
        limit = prepare_rehearsal.DEFAULT_MAX_DATABASE_BYTES
        storage = dict(launcher=str(base / 'launcher'), protected_root=str(base / 'protected'))
        with patch.object(prepare_rehearsal, 'validate_custody_paths'), \
                patch.object(prepare_rehearsal, 'validate_supervised_paths'), \
                patch.object(prepare_rehearsal, 'validate_policy', return_value=storage), \
                patch.object(prepare_rehearsal, 'verify_failed_helpers') as verify:
            storage['aggregate_bytes'] = limit + prepare_rehearsal.MAX_REPORT
            with self.assertRaisesRegex(prepare_rehearsal.Refuse, 'cannot fit'):
                prepare_rehearsal.render(config, policy, base)
            verify.assert_not_called()
            storage['aggregate_bytes'] = 2 * limit
            rendered = prepare_rehearsal.render(config, policy, base)
            self.assertIn(f'"max_database_bytes": {limit}', rendered)
            verify.assert_called_once()

    def test_rehearsal_files_reject_containment_but_keep_siblings(self):
        source, runner = '/fixture/input/snapshot', '/fixture/input/runner'
        prepare_rehearsal._require_distinct_rehearsal_files(source, runner)
        prepare_rehearsal._require_distinct_rehearsal_files(source, source + '-previous')
        with self.assertRaisesRegex(prepare_rehearsal.Refuse, 'distinct paths'):
            prepare_rehearsal._require_distinct_rehearsal_files(source, source)
        for pair in ((source, source + '/runner'), (runner + '/snapshot', runner)):
            with self.subTest(pair=pair), self.assertRaisesRegex(
                prepare_rehearsal.Refuse, 'must not contain one another',
            ):
                prepare_rehearsal._require_distinct_rehearsal_files(*pair)

    def test_rehearsal_helper_manifest_is_bounded_and_not_reopened(self):
        package = Path('fixture-package')
        manifest = {'sha256': {}}
        with patch.object(prepare_rehearsal, 'bounded_regular_file',
                          return_value=(json.dumps(manifest).encode(), None)) as read:
            prepare_rehearsal.verify_failed_helpers(package, set())
            read.assert_called_once_with(package / 'manifest.json', prepare_rehearsal.MAX_MANIFEST_BYTES)
        with patch.object(prepare_rehearsal, 'bounded_regular_file') as read:
            prepare_rehearsal.verify_failed_helpers(package, set(), checked_manifest=manifest)
            read.assert_not_called()
        with patch.object(prepare_rehearsal, 'bounded_regular_file',
                          side_effect=prepare_rehearsal.Refuse('fixture bound exceeded')):
            with self.assertRaisesRegex(prepare_rehearsal.Refuse, 'bound exceeded'):
                prepare_rehearsal.verify_failed_helpers(package, set())

    def test_literal_shell_checker_rejects_unsupported_control_syntax(self):
        for command in (
            "if true; then echo fixture; fi",
            "while false; do echo fixture; done",
            "case fixture in fixture) echo fixture;; esac",
        ):
            with self.subTest(command=command):
                with self.assertRaisesRegex(ValueError, "unsupported successor shell control syntax"):
                    prepare_successor.shell_operands(command)
                with self.assertRaisesRegex(ValueError, "unsupported successor shell control syntax"):
                    prepare_successor.references_root(f"run({command!r}, shell=True)", "/inert/input")
        self.assertIn("if", prepare_successor.shell_operands("printf '%s' if"))
        self.assertIn("if", prepare_successor.shell_operands("sh -c 'echo if'"))

    def test_rejects_computed_shell_operands(self):
        self.assertFalse(prepare_successor.references_root("run('echo fixture', shell=True)", '/neutral'))
        cases = ("run('echo ' + 'fixture', shell=True)", "run(['sh', '-c', 'echo ' + 'fixture'])")
        for source in cases:
            with self.subTest(source=source), self.assertRaisesRegex(ValueError, 'computed'):
                prepare_successor.references_root(source, '/neutral')

    def test_successor_checks_complete_old_and_new_root_references(self):
        with tempfile.TemporaryDirectory() as temp:
            self.check_paths(Path(temp).resolve())

    def test_equivalent_linux_leading_slashes_keep_complete_paths(self):
        self.assertTrue(prepare_successor.references_root("p='//srv/old slot/item'", "/srv/old slot"))
        self.assertTrue(prepare_successor.references_root("p='/srv/old slot/item'", "//srv/old slot"))
        self.assertFalse(prepare_successor.references_root("p='//srv/old slot-next'", "/srv/old slot"))
        executable = "subprocess.run('/srv/old slot-next/tool', check=True)"
        self.assertFalse(prepare_successor.references_root(executable, '/srv/old'))
        self.assertTrue(prepare_successor.references_root(executable, '/srv/old slot-next'))
        shell = "subprocess.run('/srv/old/tool --arg', shell=True)"
        self.assertTrue(prepare_successor.references_root(shell, '/srv/old'))

    def test_oversized_plain_template_is_refused_before_render(self):
        with tempfile.TemporaryDirectory() as temp:
            package = Path(temp)
            names = ('image_layers.py', 'image-next-template.py', 'rollout-next-template.py')
            (package/'manifest.json').write_text(json.dumps({
                'source': 'a' * 40, 'original_operation': str(package/'old'), 'sha256': dict.fromkeys(names, 'x'),
            }))
            with (package/names[0]).open('wb') as file:
                file.truncate(1024 * 1024 + 1)
            with self.assertRaisesRegex(ValueError, 'unsafe or oversized metadata'):
                prepare_successor.prepare(package, package, {})

    def test_original_operation_must_be_explicit_absolute_string(self):
        with tempfile.TemporaryDirectory() as temp:
            package = Path(temp)
            for value in (None, '', 'relative/path', 7, '/old\0tail'):
                with self.subTest(value=value):
                    (package/'manifest.json').write_text(json.dumps({
                        'source': 'a' * 40, 'original_operation': value,
                    }))
                    with self.assertRaisesRegex(ValueError, 'explicit absolute original operation'):
                        prepare_successor.prepare(package, package, {})
                    self.assertEqual(sorted(p.name for p in package.iterdir()), ['manifest.json'])

    def check_paths(self, base):
        package = base/'package'
        package.mkdir()
        old_root = base/'op'
        target = base/'op-next'
        target.mkdir()
        policy = {name: str(base/name) for name in prepare_rehearsal.FIELDS}
        proof = dict(state='passed', storage_schema_unchanged=True, new_populated_rehearsal=False)
        config = dict(mode='schema-unchanged', proof=proof)
        for tail, stale in [('', True), ('/release', True), (None, False)]:
            with self.subTest(tail=tail):
                prefix = f"from pathlib import Path\nR = Path({str(old_root)!r})\n"
                template = prefix + 'p = R / "inputs"\n'
                if tail is not None:
                    template += f"retained={str(old_root)+tail!r}\n"
                templates = {'image-next-template.py': template,
                             'rollout-next-template.py': prefix + 'p = "--stage=" + str(R / "release")\n',
                             'image_layers.py': '# helper\n'}
                for name, content in templates.items():
                    (package/name).write_text(content)
                (package/'manifest.json').write_text(json.dumps(dict(
                    source='a'*40, original_operation=str(old_root), rehearsal_policy=policy,
                    sha256={n: hashlib.sha256(v.encode()).hexdigest() for n, v in templates.items()})))
                if stale:
                    with self.assertRaisesRegex(ValueError, 'another literal contains the original root'):
                        prepare_successor.prepare(package, target, config)
                    self.assertEqual(list(target.iterdir()), [])
                else:
                    self.assertEqual(prepare_successor.prepare(package, target, config)
                                     ['state'], 'prepared_only')
                    self.assertIn(f'R = Path({str(target)!r})', (target / 'image.py').read_text())
                    self.assertIn(f'R = Path({str(target)!r})', (target / 'rollout.py').read_text())
                    self.assertNotIn(str(old_root) + "'", (target / 'image.py').read_text())
                    for path in target.iterdir():
                        path.unlink()
