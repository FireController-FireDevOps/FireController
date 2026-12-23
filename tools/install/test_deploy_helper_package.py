import hashlib
import io
import json
import os
from pathlib import Path
import tarfile
import unittest
import subprocess
import tempfile
from unittest.mock import patch
import deploy_helper_package as p


def temporary_git_environment():
    env = p.git_repository_env()
    for key in tuple(env):
        if key in ("GIT_NO_REPLACE_OBJECTS", "GIT_DEFAULT_HASH", "GIT_DEFAULT_REF_FORMAT",
                   "GIT_CONFIG", "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS",
                   "GIT_CONFIG_SYSTEM", "GIT_TEMPLATE_DIR") or key.startswith(
                ("GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_")):
            env.pop(key)
    # The positive replacement control needs normal replacement refs and no
    # user/system signing, hook, or template configuration.
    env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
               GIT_CONFIG_COUNT="3", GIT_CONFIG_KEY_0="commit.gpgsign", GIT_CONFIG_VALUE_0="false",
               GIT_CONFIG_KEY_1="core.hooksPath", GIT_CONFIG_VALUE_1=os.devnull,
               GIT_CONFIG_KEY_2="init.templateDir", GIT_CONFIG_VALUE_2="")
    return env


class DeploymentPackageTests(unittest.TestCase):
    def sources(self):
        return {name: b'import os\n' for name in p.MODULES}

    def test_missing_extra_and_external_refuse(self):
        for change in ('missing', 'extra', 'external', 'relative', 'syntax'):
            with self.subTest(change=change):
                data = self.sources()
                if change == 'missing': data.pop('kubernetes')
                if change == 'extra': data['test_helper'] = b''
                if change == 'external': data['kubernetes'] = b'import undeclared_package\n'
                if change == 'relative': data['kubernetes'] = b'from . import helper\n'
                if change == 'syntax': data['kubernetes'] = b'def invalid('
                with self.assertRaises(p.Invalid): p.inspect_sources(data)

    def test_flat_local_module_subimports_refused(self):
        for source in (
                b'import kubernetes.client\n',
                b'import os, kubernetes.client as client\n',
                b'from kubernetes.client import ApiClient\n'):
            with self.subTest(source=source):
                data = self.sources()
                data['deploy_host'] = source
                with self.assertRaisesRegex(p.Invalid, 'flat deployment modules'):
                    p.inspect_sources(data)

    def test_direct_local_and_dotted_stdlib_imports_remain_valid(self):
        data = self.sources()
        data['deploy_host'] = (
            b'import kubernetes as kube, urllib.parse\n'
            b'from helper_generation import read_current\n'
            b'from urllib.parse import urlparse\n')
        self.assertEqual(p.inspect_sources(data)['deploy_host'],
                         ['helper_generation', 'kubernetes'])

    def test_tracked_deploy_sources_pass_the_package_import_rules(self):
        # The real tools/deploy modules must import only the standard library and
        # each other, or deploy.py's assemble step refuses the release.
        root = Path(__file__).resolve().parents[2] / 'tools' / 'deploy'
        data = {name: (root / (name + '.py')).read_bytes() for name in p.MODULES}
        p.inspect_sources(data)

    def test_deterministic_complete_archive_and_false_authority(self):
        data = self.sources()
        data['kubernetes'] = b'import helper_generation\n'
        with patch.object(p, 'source_at', return_value=data):
            raw, manifest = p.assemble('/unused', 'a' * 40)
            self.assertEqual(raw, p.assemble('/unused', 'a' * 40)[0])
        self.assertEqual(manifest['local_imports']['kubernetes'], ['helper_generation'])
        self.assertFalse(manifest['installation_ready'])
        self.assertFalse(manifest['closure_verified'])
        with tarfile.open(fileobj=io.BytesIO(raw)) as archive:
            self.assertEqual(len(archive.getmembers()), len(p.MODULES) + 1)
            for member in archive:
                self.assertTrue(member.isfile())
                body = archive.extractfile(member).read()
                if member.name != 'manifest.json':
                    self.assertEqual(hashlib.sha256(body).hexdigest(), manifest['sha256'][member.name])
                else: self.assertEqual(json.loads(body), manifest)

    def test_nonimmutable_revision_refused(self):
        for revision in ('HEAD', '81b2906e', '-' + 'a' * 39):
            with self.assertRaises(p.Invalid): p.source_at('/unused', revision)


class ExactGitObjectTests(unittest.TestCase):
    def test_fixture_environment_accepts_replacements_and_disables_caller_config(self):
        poisoned = {
            "GIT_DIR": "synthetic", "GIT_INDEX_FILE": "synthetic",
            "GIT_NO_REPLACE_OBJECTS": "1", "GIT_CONFIG_COUNT": "8",
            "GIT_CONFIG_KEY_7": "commit.gpgsign", "GIT_CONFIG_VALUE_7": "true",
            "GIT_CONFIG_PARAMETERS": "synthetic", "GIT_TEMPLATE_DIR": "synthetic",
            "PATH": "/synthetic/path",
        }
        with patch.dict(os.environ, poisoned, clear=True):
            env = temporary_git_environment()
            self.assertEqual(dict(os.environ), poisoned)
        self.assertTrue((poisoned.keys() - {"PATH", "GIT_CONFIG_COUNT"}).isdisjoint(env))
        self.assertEqual(env["PATH"], poisoned["PATH"])
        self.assertEqual(env["GIT_CONFIG_COUNT"], "3")
        self.assertEqual(env["GIT_CONFIG_GLOBAL"], os.devnull)
        self.assertEqual(env["GIT_CONFIG_NOSYSTEM"], "1")
        self.assertEqual(env["GIT_CONFIG_KEY_0"], "commit.gpgsign")
        self.assertEqual(env["GIT_CONFIG_VALUE_0"], "false")

    def test_commit_and_blob_replace_refs_cannot_substitute_package_bytes(self):
        for replacement in ('commit', 'blob'):
            with self.subTest(replacement=replacement), tempfile.TemporaryDirectory() as directory, \
                    patch.dict(os.environ, temporary_git_environment(), clear=True):
                repo = Path(directory)
                env = os.environ.copy()

                def git(*args):
                    return subprocess.check_output(['git', '-C', str(repo), *args], stderr=subprocess.DEVNULL, env=env).decode().strip()
                git('init', '--object-format=sha1')
                git('config', 'user.name', 'Fixture')
                git('config', 'user.email', 'fixture@example.invalid')
                target = repo / 'tools/deploy'
                target.mkdir(parents=True)
                for name in p.MODULES:
                    (target / (name + '.py')).write_bytes(b'import os\n')
                git('add', '.')
                git('commit', '-m', 'original')
                original = git('rev-parse', 'HEAD')
                original_blob = git('rev-parse', 'HEAD:tools/deploy/kubernetes.py')
                (target / 'kubernetes.py').write_bytes(b'import sys\n')
                git('add', '.')
                git('commit', '-m', 'substitute')
                substitute = git('rev-parse', 'HEAD')
                substitute_blob = git('rev-parse', 'HEAD:tools/deploy/kubernetes.py')
                if replacement == 'commit': git('replace', original, substitute)
                else: git('replace', original_blob, substitute_blob)
                self.assertEqual(git('show', original + ':tools/deploy/kubernetes.py'), 'import sys')
                self.assertEqual(p.source_at(repo, original)['kubernetes'], b'import os\n')
