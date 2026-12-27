"""Keep build-tag-only integration proof in the existing qualification gate."""
from pathlib import Path
import re
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[2]


def has_cohort_build_tag(source):
    """Recognize the exact constraint only in a Go source header."""
    in_block = False
    for line in source.removeprefix("\ufeff").splitlines():
        line = line.strip()
        if not in_block and re.fullmatch(r'//go:build[ \t]+cohortintegration', line):
            return True
        # Like go/build's header scan, consume comments (including a block
        # followed by another comment), but stop at actual Go source text.
        while line:
            if in_block:
                end = line.find('*/')
                if end < 0:
                    break
                in_block = False
                line = line[end + 2:].strip()
            elif line.startswith('//'):
                break
            elif line.startswith('/*'):
                in_block = True
                line = line[2:].strip()
            else:
                return False
    return False


class CohortIntegrationGateTests(unittest.TestCase):
    def test_header_comments_keep_both_inventory_checks_complete(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            tests = root / 'internal/reviewexec'
            tests.mkdir(parents=True)
            (root / '.github/workflows').mkdir(parents=True)
            sources = {
                'first': '// Copyright fixture\n\n//go:build cohortintegration\n\npackage reviewexec\nfunc TestFirst(t *testing.T) {}\n',
                'second': '/* License\n//go:build other\n*/\n  //go:build\tcohortintegration  \n\npackage reviewexec\nfunc TestSecond(t *testing.T) {}\n',
                'block': '/*\n//go:build cohortintegration\n*/\npackage reviewexec\nfunc TestBlock(t *testing.T) {}\n',
                'body': 'package reviewexec\nvar str = `\n//go:build cohortintegration\n`\nfunc TestBody(t *testing.T) {}\n',
                'other': '//go:build cohortintegrationextra\n\npackage reviewexec\nfunc TestOther(t *testing.T) {}\n',
            }
            for name, source in sources.items():
                (tests / (name + '_test.go')).write_text(source)
            (root / 'Makefile').write_text(
                "COHORT_INTEGRATION_TESTS := TestFirst|TestSecond\n"
                "\t$(GO) test -v -race -tags=cohortintegration -count=1 -p=2 -timeout=5m "
                "-run '^($(COHORT_INTEGRATION_TESTS))$$' ./internal/reviewexec\n")
            workflow = root / '.github/workflows/ci.yml'
            workflow.write_text(
                "jobs:\n  qualification:\n"
                "      - name: Check tagged provider-publication integration\n"
                "        timeout-minutes: 10\n"
                "        run: make test-cohort-integration\n"
                "\n  container:\n")
            with patch(f"{__name__}.ROOT", root):
                for check in (self.test_selection_is_exact_complete_and_nonempty,
                              self.test_existing_qualification_job_runs_mandatory_gate):
                    with self.subTest(check=check.__name__):
                        check()

    def test_selection_is_exact_complete_and_nonempty(self):
        names = []
        for path in (ROOT / 'internal/reviewexec').glob('*_test.go'):
            source = path.read_text()
            if has_cohort_build_tag(source):
                names.extend(re.findall(r'^func (Test\w+)\(', source, re.M))
        self.assertEqual(len(names), len(set(names)))
        make = (ROOT / 'Makefile').read_text()
        selected = re.search(r'^COHORT_INTEGRATION_TESTS := (.+)$', make, re.M)
        if not names:
            # S01 precedes the tagged test source. Do not name nonexistent tests.
            self.assertIsNone(selected)
            self.assertNotIn("test-cohort-integration:", make)
            self.assertNotIn("run: make test-cohort-integration", (ROOT / '.github/workflows/ci.yml').read_text())
            return
        self.assertIsNotNone(selected)
        self.assertEqual(selected[1].split('|'), sorted(names))
        self.assertIn("\t$(GO) test -v -race -tags=cohortintegration -count=1 -p=2 -timeout=5m -run '^($(COHORT_INTEGRATION_TESTS))$$' ./internal/reviewexec\n", make)

    def test_existing_qualification_job_runs_mandatory_gate(self):
        workflow = (ROOT / '.github/workflows/ci.yml').read_text()
        names = [path for path in (ROOT / 'internal/reviewexec').glob('*_test.go')
                 if has_cohort_build_tag(path.read_text())]
        if not names:
            self.assertNotIn('run: make test-cohort-integration', workflow)
            return
        qualification = workflow.split('\n  qualification:\n', 1)[1].split('\n  container:\n', 1)[0]
        expected = ('      - name: Check tagged provider-publication integration\n'
                    '        timeout-minutes: 10\n'
                    '        run: make test-cohort-integration\n')
        self.assertIn(expected, qualification)
        self.assertEqual(workflow.count('run: make test-cohort-integration'), 1)
        self.assertNotIn('continue-on-error:', qualification)


if __name__ == '__main__':
    unittest.main()
