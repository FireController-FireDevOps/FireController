"""Static parse assertions only: no fixture command is executed."""
import unittest

from prepare_successor import references_root, shell_command_index, shell_operands


class SuccessorStaticShellFormsTests(unittest.TestCase):
    def test_attached_short_option_absolute_operand_is_ambiguous(self):
        for command in ("cp -C /fixture/current item", "cp -Crelative item", "cp --directory=/fixture/current item"):
            with self.subTest(command=command):
                self.assertFalse(references_root(f'os.system({command!r})', '/fixture/old'))
        with self.assertRaisesRegex(ValueError, 'ambiguous attached absolute'):
            references_root("os.system('cp -X/fixture/current item')", '/fixture/old')

    def test_command_operand_keeps_supported_boundaries(self):
        self.assertEqual(shell_command_index(['-c', 'printf ready'], 0), 1)
        self.assertEqual(shell_command_index(['-c', '--', 'printf ready'], 0), 2)
        self.assertEqual(shell_command_index(['-c', 'printf ready', '-x'], 0), 1)
        with self.assertRaisesRegex(ValueError, 'options after command switch'):
            shell_command_index(['-c', '-x', 'printf ready'], 0)

    def test_literal_shell_wrappers_preserve_nested_quoted_path(self):
        source = r"""subprocess.run("sh -c 'printf %s \"/srv/work area/summary\"'", shell=True)"""
        self.assertTrue(references_root(source, '/srv/work area'))
        self.assertFalse(references_root(source, '/srv/work'))

    def test_static_shell_grammar_refuses_multiline_command_text(self):
        for separator in ('\n', '\r\n'):
            source = f'os.system({"printf ready" + separator + "pwd"!r})'
            with self.subTest(separator=separator), self.assertRaisesRegex(ValueError, 'single line'):
                references_root(source, '/fixture/work')
        source = r"""os.system("printf ready; sh -c 'printf %s /fixture/work/summary'")"""
        self.assertTrue(references_root(source, '/fixture/work'))

    def test_redirection_punctuation_is_refused_at_command_position(self):
        for command in (
            '> /fixture/report printf ready',
            '< /fixture/input printf ready',
            '2>> /fixture/report printf ready',
            '&> /fixture/report printf ready',
            'printf ready;> /fixture/report',
        ):
            with self.subTest(command=command), self.assertRaisesRegex(ValueError, 'redirection'):
                shell_operands(command)

    def test_literal_commands_and_trailing_redirection_remain_supported(self):
        for command, operand in (
            ("sh -c 'printf ready'", 'ready'),
            ("READY=yes sh -c 'printf ready'", 'ready'),
            ("exec sh -c 'printf ready'", 'ready'),
            ("printf ready 2>&1", 'ready'),
            ("printf ready > /fixture/report", '/fixture/report'),
        ):
            with self.subTest(command=command):
                self.assertIn(operand, shell_operands(command))

    def test_named_shell_options_preserve_nested_literal_operands(self):
        def source(flags):
            return rf"""os.system("bash {flags} -c 'printf %s \"/fixture/report area/summary\"'")"""

        self.assertTrue(references_root(source("-o pipefail"), '/fixture/report area'))
        self.assertFalse(references_root(source("-o pipefail"), '/fixture/unrelated'))
        # Other named options are outside the modelled shell grammar.
        for flags in ("+o pipefail", "-O extglob", "+O extglob"):
            with self.subTest(flags=flags), self.assertRaisesRegex(ValueError, 'unsupported successor shell invocation options'):
                references_root(source(flags), '/fixture/report area')

    def test_unsupported_command_prefixes_refuse_static_templates(self):
        for value in (
            "subprocess.run('/usr/bin/env echo neutral', shell=True)",
            "subprocess.run('exec command echo neutral', shell=True)",
            "subprocess.run(['/usr/bin/env', 'echo', 'neutral'])",
        ):
            # Give the parser an independent fresh path as well; refusal is
            # driven by unsupported syntax, not missing path evidence.
            with self.subTest(value=value), self.assertRaisesRegex(ValueError, 'unsupported.*prefix'):
                references_root("fresh = '/fixture/fresh'\n" + value, '/fixture/fresh')
        self.assertTrue(references_root("subprocess.run('echo env /fixture/fresh', shell=True)", '/fixture/fresh'))

    def test_plain_argv_preserves_executable_spaces_and_direct_args(self):
        direct = "subprocess.run(['/srv/tool area/tool', '/srv/report/summary'], shell=False)"
        self.assertTrue(references_root(direct, '/srv/tool area'))
        self.assertTrue(references_root(direct, '/srv/report'))
        self.assertFalse(references_root(direct, '/srv/tool'))

    def test_dynamically_formatted_display_command_is_not_static_shell_text(self):
        for source in (
            "subprocess.run(f'printf %s {label}', shell=True)",
            "subprocess.run(['sh', '-c', f'printf %s {label}'])",
        ):
            with self.subTest(source=source), self.assertRaisesRegex(ValueError, 'dynamically formatted'):
                references_root(source, '/srv/report')
