"""Qualify installation packaging from the exact checked-out Git commit, offline."""

from pathlib import Path
import stat
import subprocess
import tempfile
import unittest

from deploy_helper_package import git_repository_env
import generation_package
from test_generation_package import HOST_FILES, IMAGE, digest, elf


class ExactGitGenerationPackageTest(unittest.TestCase):
    def test_current_git_helpers_assemble_verify_and_materialize(self):
        repository = Path(__file__).resolve().parents[2]
        env = git_repository_env()
        source = subprocess.check_output(
            ["git", "--no-replace-objects", "-C", str(repository), "rev-parse", "HEAD^{commit}"],
            text=True, timeout=30, env=env,
        ).strip()
        # Header-only executable fixtures: no Docker image, downloads or helper execution.
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            pins = {}
            for role in ("fcd", "rclone"):
                fixture = root / role
                fixture.write_bytes(elf(62, role.encode("ascii")))
                fixture.chmod(0o555)
                pins[role] = fixture, digest(fixture)
            package = root / "generation.tar"
            assembled = generation_package._assemble_payload(repository, source, IMAGE, pins, package)
            package_digest = digest(package)
            self.assertEqual(assembled["package_sha256"], package_digest)
            self.assertEqual(assembled["source"], source)
            self.assertIs(assembled["installation_ready"], False)
            self.assertEqual(generation_package.verify(package, package_digest, source, IMAGE), assembled)
            output = root / "receiver"
            receipt = generation_package.materialize(package, package_digest, source, IMAGE, output)
            self.assertIs(receipt["payload_materialized"], True)
            self.assertIs(receipt["installation_ready"], False)
            self.assertEqual(stat.S_IMODE(output.stat().st_mode), 0o700)
            self.assertEqual({item.name for item in output.iterdir()}, HOST_FILES | set(pins))
            for role, (_, pin) in pins.items():
                self.assertEqual(digest(output / role), pin)
                self.assertEqual(receipt[role + "_sha256"], pin)
            for name in HOST_FILES:
                exact_bytes = subprocess.check_output(
                    ["git", "--no-replace-objects", "-C", str(repository), "show", f"{source}:tools/deploy/{name}"],
                    timeout=30, env=env,
                )
                self.assertEqual((output / name).read_bytes(), exact_bytes)
