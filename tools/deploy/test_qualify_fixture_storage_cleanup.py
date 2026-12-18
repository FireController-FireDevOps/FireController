"""Inert proof of the hosted fixture cleanup decision, not a mount test."""
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


@unittest.skipUnless(shutil.which('bash'), 'Bash is needed for cleanup contract')
class FixtureCleanupTests(unittest.TestCase):
    def test_mount_state_must_be_known_and_unmounted_before_remove(self):
        script = Path(__file__).with_name('qualify_fixture_storage.sh').read_text()
        # Never run the fixture: extract only the two cleanup helpers, omit
        # the trap, mount, storage qualification, and all real external calls.
        helpers = script[script.index('retain_fixture() {'):script.index('trap cleanup EXIT')]
        stubs = r'''
mountpoint() {
    [[ "$#" == 3 && "$1" == -q && "$2" == -- && "$3" == "$mount_path" ]] || exit 98
    return "$mount_status"
}
sudo() {
    [[ "$#" == 3 && "$1" == umount && "$2" == -- && "$3" == "$mount_path" ]] || exit 98
    printf '%s\n' 'stub unmount'
    if [[ "$allow_unmount" == yes ]]; then
        mount_status=$post_unmount_status
        return 0
    fi
    return 1
}
rm() {
    [[ "$#" == 3 && "$1" == -rf && "$2" == -- && "$3" == "$parent" ]] || exit 98
    printf '%s\n' 'stub remove'
}
trap cleanup EXIT
exit "$qualification_status"
'''
        with tempfile.TemporaryDirectory() as root:
            volume = Path(root) / 'volume'
            volume.mkdir()
            cases = (
                ('already unmounted', '32', 'no', '32', 0, ['stub remove']),
                ('qualification already failed', '32', 'no', '32', 7, ['stub remove']),
                ('mounted and can unmount', '0', 'yes', '32', 0, ['stub unmount', 'stub remove']),
                ('mounted and unmount fails', '0', 'no', '32', 1, ['stub unmount']),
                ('mount state unknown', '1', 'no', '32', 1, []),
                ('successful unmount still mounted', '0', 'yes', '0', 1, ['stub unmount']),
                ('successful unmount but state unknown', '0', 'yes', '1', 1, ['stub unmount']),
            )
            for label, status, allowed, post_status, code, calls in cases:
                with self.subTest(label=label):
                    result = subprocess.run(
                        [shutil.which('bash'), '-c', helpers + stubs],
                        env={'LC_ALL': 'C', 'PATH': '', 'parent': root, 'mount_path': str(volume),
                             'mount_status': status, 'allow_unmount': allowed,
                             'post_unmount_status': post_status,
                             'qualification_status': '7' if label == 'qualification already failed' else '0'},
                        text=True, capture_output=True, check=False, timeout=3,
                    )
                    self.assertEqual((result.returncode, result.stdout.splitlines()), (code, calls))
                    self.assertTrue(volume.is_dir())
