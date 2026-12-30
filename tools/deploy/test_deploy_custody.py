import contextlib
import fcntl
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time
import unittest

import deploy_host


SOURCE = "b" * 40
DIGEST = "sha256:" + "d" * 64
IMAGE = "localhost/firecontroller@" + DIGEST
PACKAGE, ASSETS, IMAGE_BYTES = b"package", b"assets", b"image-stream"


RUNNER = '''
import json, os, sys
from pathlib import Path
import deploy_host as h
stage = Path(sys.argv[1])
root = stage.parent
h.HERE = stage
h.DEPLOY_LOCK = root / "deploy.lock"
h.PHASE_LOCK = root / "phase.lock"
h.INSTANCE_FILE = root / "instance"
h.URL = "https://example.invalid"
h.HEALTH_HOST_FILES = (root / "health.url", root / "proof.json")
h.WAIT_PROGRESS_SECONDS = .05
h.WAIT_ALERT_SECONDS = .11
h.BACKUP_CANCEL_GRACE_SECONDS = .20
for name, value in json.loads(os.environ.get("FIXTURE_LIMITS", "{}")).items():
    setattr(h, name, value)
if "FIXTURE_UNKILLABLE" in os.environ:
    h.subprocess.Popen.kill = lambda self: None
h._ensure_helper_generation_lease = lambda *args: root / "helper.lease"
h.image_references = lambda: {"localhost/firecontroller:" + sys.argv[3]: os.environ["FIXTURE_IMPORTED_DIGEST"]}
h.kubectl_json = lambda *args: {"spec": {"template": {"metadata": {}, "spec": {"containers": [
    {"name": "controller", "image": "localhost/firecontroller@sha256:" + "0" * 64}]}}}}
h._settle_pending_rollout_locked = lambda *args: None
h.require_free_space = lambda *args: None
h.snapshot = lambda *args, **kwargs: root / "instance"
h.rehearse_migration = lambda *args, **kwargs: {}
h._install_helpers_locked = lambda *args, **kwargs: False
h._begin_helper_rollout_locked = lambda *args, **kwargs: None
h.verify = lambda *args: {}
h.verify_assets = lambda *args: {}
h._select_verified_helper_generation_locked = lambda *args: {"current": {"source": sys.argv[3]}}
h.prune_after_deploy = lambda *args, **kwargs: {}
h.prune_staging = lambda *args: {}
def inert_rollout(*args, **kwargs):
    (root / "rollout").touch()
    return h.subprocess.CompletedProcess(args, 0, "")
# Receipt uses subprocess.run to materialize/import before the host has
# reconciled; stub only the final Kubernetes command.
real_run = h.subprocess.run
h.subprocess.run = lambda argv, *args, **kwargs: (
    inert_rollout(argv, *args, **kwargs) if argv[:2] == [sys.executable, "-I"] and len(argv) > 2 and Path(argv[2]).name == "kubernetes.py"
    else real_run(argv, *args, **kwargs)
)
try:
    sys.exit(h.main(sys.argv[2:]))
except h.DeployError as exc:
    h.log("failed", error=str(exc))
    sys.exit(1)
'''

MATERIALIZER = '''
import shutil, sys
from pathlib import Path
package = Path(sys.argv[sys.argv.index("--package") + 1])
assert package.read_bytes() == b"package"
target = Path(sys.argv[sys.argv.index("--output") + 1])
target.mkdir()
for name in ("deploy_host.py", "helper_generation.py", "browser_asset_binding.py"):
    shutil.copyfile(Path(__file__).parent / name, target / name)
(target / "fcd").write_bytes(b"fcd fixture")
(target / "kubernetes.py").touch()
'''

IMPORTER = '''
import os, signal, sys, time
from pathlib import Path
root = Path(os.environ["FIXTURE_DEPLOY_ROOT"])
if "label" in sys.argv:
    with (root / "labels").open("a") as labels:
        labels.write(" ".join(sys.argv[-2:]) + "\\n")
if "import" in sys.argv:
    expected = {(root / name).stat().st_ino for name in ("deploy.lock", "helper.lease", "phase.lock")}
    inherited = set()
    for path in Path("/proc/self/fd").iterdir():
        try:
            inherited.add(path.stat().st_ino)
        except FileNotFoundError:
            pass
    assert expected <= inherited
    if (root / "ignore-term").exists():
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
    (root / "import-pid").write_text(str(os.getpid()))
    (root / "import-started").touch()
    while (root / "hold-reading").exists():
        time.sleep(.01)
    received = sys.stdin.buffer.read()
    (root / "import-received").write_bytes(received)
    while (root / "hold-import").exists():
        time.sleep(.01)
'''

COOPERATING_BACKUP = '''
import fcntl, os, struct, sys, time
from pathlib import Path
root = Path(sys.argv[1])
with (root / "helper.lease").open("r+") as helper, (root / "phase.lock").open("r+") as phase:
    fcntl.flock(helper, fcntl.LOCK_SH)
    fcntl.flock(phase, fcntl.LOCK_EX)
    (root / "backup-started").touch()
    # Observe the cancellation writer without acquiring a read lock on its byte.
    # A brief shared lock would race the deploy's nonblocking OFD write lock.
    layout = "@hhqqi0q"
    region = struct.pack(layout, fcntl.F_RDLCK, os.SEEK_SET, 0, 1, 0)
    while True:
        lock, _, _, _, pid = struct.unpack(layout, fcntl.fcntl(phase, fcntl.F_GETLK, region))
        if lock == fcntl.F_WRLCK:
            assert pid == -1  # Linux reports an OFD holder, not a POSIX process lock.
            (root / "backup-settled").touch()
            break
        assert lock == fcntl.F_UNLCK
        time.sleep(.01)
'''


@unittest.skipUnless(sys.platform == "linux" and shutil.which("flock"), "requires Linux flock")
class DeployCustody(unittest.TestCase):
    def setUp(self):
        self.stack = contextlib.ExitStack()
        self.addCleanup(self.stack.close)
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name).resolve(strict=True)
        self.stage = self.root / (SOURCE + ".Ab12Cd34")
        self.stage.mkdir(mode=0o700)
        for name in ("deploy_host.py", "helper_generation.py", "browser_asset_binding.py"):
            shutil.copyfile(deploy_host.HERE / name, self.stage / name)
        (self.stage / "generation_package.py").write_text(MATERIALIZER)
        (self.root / "instance").write_text("fixture-instance")
        proof = self.root / "proof.json"
        proof.touch(mode=0o600)
        self.mirror = self.root / "deploy-wait.json"
        self.locks = [self.root / name for name in ("deploy.lock", "helper.lease", "phase.lock")]
        for path in self.locks:
            path.touch(mode=0o600)
        k3s = self.root / "k3s"
        k3s.write_text("#!" + sys.executable + "\n" + IMPORTER)
        k3s.chmod(0o700)
        self.output = self.root / "stdout"

    def launch(self, imported_digest=DIGEST, *, cancel_backups=True, image_bytes=len(IMAGE_BYTES), limits=None, **env):
        argv = ["--source", SOURCE, "--image", IMAGE, "--fcd-sha256", hashlib.sha256(b"fcd fixture").hexdigest(),
                "--package-sha256", hashlib.sha256(PACKAGE).hexdigest(), "--package-bytes", str(len(PACKAGE)),
                "--assets-bytes", str(len(ASSETS)), "--image-bytes", str(image_bytes)]
        if not cancel_backups:
            settings = self.stage / "settings.json"
            settings.write_text('{"cancel_running_backups":false}')
            argv.extend(["--settings", str(settings)])
        with self.output.open("wb") as output:
            child = subprocess.Popen([sys.executable, "-c", RUNNER, str(self.stage), *argv],
                                     cwd=deploy_host.HERE, stdin=subprocess.PIPE, stdout=output, stderr=output,
                                     env={**os.environ, "FIXTURE_DEPLOY_ROOT": str(self.root),
                                          "FIXTURE_IMPORTED_DIGEST": imported_digest,
                                          "FIXTURE_LIMITS": json.dumps(limits or {}), **env,
                                          "PATH": str(self.root) + os.pathsep + os.environ["PATH"]})
        self.addCleanup(self.stop, child)
        return child

    def stop(self, child):
        for name in ("hold-import", "hold-reading"):
            (self.root / name).unlink(missing_ok=True)
        with contextlib.suppress(BrokenPipeError):
            child.stdin.close()
        try:
            child.wait(timeout=2)
        except subprocess.TimeoutExpired:
            child.kill()
            child.wait(timeout=2)

    def until(self, predicate):
        deadline = time.monotonic() + 4
        while not predicate():
            if time.monotonic() >= deadline:
                self.fail(self.output.read_text())
            time.sleep(.01)

    def event(self, name):
        self.until(lambda: f'"event": "{name}"' in self.output.read_text())

    def assert_locked(self, paths):
        for path in paths:
            with path.open("r+") as lock, self.assertRaises(BlockingIOError):
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)

    def assert_finished(self, child, result):
        self.assertEqual(child.wait(timeout=4), result, self.output.read_text())
        self.assertFalse((self.stage / "bulk").exists())
        for path in self.locks:
            with path.open("r+") as lock:
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)

    def test_backup_first_delays_initial_write_then_deploy_excludes_backup(self):
        with self.locks[1].open("r+") as helper, self.locks[2].open("r+") as phase:
            fcntl.flock(helper, fcntl.LOCK_SH)
            fcntl.flock(phase, fcntl.LOCK_EX)
            child = self.launch()
            self.event("waiting_for_custody")
            self.until(self.mirror.exists)
            self.assertEqual(json.loads(self.mirror.read_text())["pid"], os.getpid())
            # The mirror and progress messages have independent deadlines.
            self.until(lambda: self.output.read_text().count('"event": "waiting_for_custody"') >= 2)
            self.assertFalse((self.stage / "bulk").exists())
        self.event("deploy_upload_ready")
        self.assertFalse(self.mirror.exists())
        self.assert_locked(self.locks)
        after_cleanup = "from pathlib import Path; import sys; assert not Path(sys.argv[1]).exists()"
        # Exec in place so cleanup always owns the only lock contender.
        backup = subprocess.Popen(["flock", "--no-fork", "--shared", self.locks[1],
                                   "flock", "--no-fork", "--exclusive", self.locks[2],
                                   sys.executable, "-c", after_cleanup, self.stage / "bulk"])
        try:
            self.assertIsNone(backup.poll())
            child.stdin.write(PACKAGE + ASSETS + IMAGE_BYTES + b"\n")
            child.stdin.close()
            self.assertEqual(child.wait(timeout=4), 0, self.output.read_text())
            self.assertEqual(backup.wait(timeout=4), 0)
        finally:
            try:
                self.stop(child)
            finally:
                if backup.poll() is None:
                    backup.kill()
                backup.wait(timeout=2)
        self.assert_finished(child, 0)
        self.assertEqual((self.root / "import-received").read_bytes(), IMAGE_BYTES)
        self.assertTrue((self.root / "rollout").exists())
        self.assertEqual((self.stage / "assets.json").read_bytes(), ASSETS)
        self.assertEqual((self.root / "labels").read_text().splitlines(),
                         [name + " io.cri-containerd.pinned=pinned" for name in ("localhost/firecontroller:" + SOURCE, IMAGE)])

    def test_disconnect_waiting_for_phase_leaves_backup_and_releases_deploy_locks(self):
        with self.locks[2].open("r+") as phase:
            fcntl.flock(phase, fcntl.LOCK_EX)
            child = self.launch()
            self.until(self.mirror.exists)
            self.assertEqual(json.loads(self.mirror.read_text())["lease"], "backup-phase")
            self.event("backup_cancellation_grace_elapsed")
            self.assertIsNone(child.poll())
            child.stdin.close()
            self.assertEqual(child.wait(timeout=4), 1, self.output.read_text())
            self.assert_locked(self.locks[2:])
            self.assertFalse(self.mirror.exists())
            self.assertFalse((self.stage / "bulk").exists())
        self.assert_finished(child, 1)

    def test_deploy_requests_cooperative_cancellation_before_bulk_receipt(self):
        backup = subprocess.Popen([sys.executable, "-c", COOPERATING_BACKUP, self.root])
        child = None
        try:
            self.until((self.root / "backup-started").exists)
            child = self.launch()
            self.event("backup_cancellation_requested")
            self.event("deploy_upload_ready")
            self.assertEqual(backup.wait(timeout=4), 0)
            self.assertTrue((self.root / "backup-settled").exists())
            self.assert_locked(self.locks)
            child.stdin.write(PACKAGE + ASSETS + IMAGE_BYTES + b"\n")
            child.stdin.close()
            self.assert_finished(child, 0)
        finally:
            try:
                if child is not None:
                    self.stop(child)
            finally:
                if backup.poll() is None:
                    backup.kill()
                backup.wait(timeout=2)

    def test_cancel_running_backups_can_be_disabled(self):
        with self.locks[2].open("r+") as phase:
            fcntl.flock(phase, fcntl.LOCK_EX)
            child = self.launch(cancel_backups=False)
            self.event("waiting_for_custody")
            self.until(self.mirror.exists)
            self.assertNotIn("backup_cancellation_requested", self.output.read_text())
            # The phase flock is busy, but the cancellation byte remains free.
            fcntl.lockf(phase, fcntl.LOCK_SH | fcntl.LOCK_NB, 1)
            fcntl.lockf(phase, fcntl.LOCK_UN, 1)
        self.event("deploy_upload_ready")
        child.stdin.close()
        self.assert_finished(child, 1)

    def test_disconnect_during_package_receive_cleans_partial_bytes(self):
        child = self.launch()
        self.event("deploy_upload_ready")
        self.assert_locked(self.locks)
        child.stdin.write(PACKAGE[:2])
        child.stdin.close()
        self.assert_finished(child, 1)
        self.assertFalse((self.root / "import-started").exists())
        self.assertFalse((self.root / "rollout").exists())

    def test_disconnect_during_import_keeps_custody_until_writer_exits(self):
        hold = self.root / "hold-import"
        hold.touch()
        child = self.launch()
        self.event("deploy_upload_ready")
        child.stdin.write(PACKAGE + ASSETS + IMAGE_BYTES[:2])
        child.stdin.flush()
        self.until((self.root / "import-started").exists)
        child.stdin.close()
        self.until((self.root / "import-received").exists)
        self.assert_locked(self.locks)
        self.assertIsNone(child.poll())
        hold.unlink()
        self.assert_finished(child, 1)
        self.assertFalse((self.root / "rollout").exists())

    def test_stalled_package_upload_ends_and_releases_custody(self):
        child = self.launch(limits={"RECEIPT_IDLE_SECONDS": .3})
        self.event("deploy_upload_ready")
        child.stdin.write(PACKAGE[:2])
        child.stdin.flush()
        self.assert_finished(child, 1)
        self.assertIn("deploy upload stalled for 0.3 s", self.output.read_text())
        self.assertFalse((self.root / "import-started").exists())

    def test_stalled_image_or_marker_ends_the_import_then_releases_custody(self):
        for sent in (IMAGE_BYTES[:2], IMAGE_BYTES):
            with self.subTest(sent=sent):
                (self.root / "import-pid").unlink(missing_ok=True)
                child = self.launch(limits={"RECEIPT_IDLE_SECONDS": .3})
                self.event("deploy_upload_ready")
                child.stdin.write(PACKAGE + ASSETS + sent)
                child.stdin.flush()
                self.assert_finished(child, 1)
                self.assertIn("deploy upload stalled for 0.3 s", self.output.read_text())
                self.assert_importer_gone()
                self.assertFalse((self.root / "rollout").exists())

    def test_trickling_upload_ends_at_the_overall_limit(self):
        child = self.launch(limits={"RECEIPT_SECONDS": .5})
        self.event("deploy_upload_ready")
        with contextlib.suppress(BrokenPipeError):
            for byte in (PACKAGE + ASSETS + IMAGE_BYTES)[:-1] * 4:
                child.stdin.write(bytes([byte]))
                child.stdin.flush()
                time.sleep(.1)
                if child.poll() is not None:
                    break
        self.assert_finished(child, 1)
        self.assertIn("deploy upload took longer than 0.5 s", self.output.read_text())

    def test_importer_that_stops_reading_and_ignores_term_is_killed_before_release(self):
        for name in ("hold-reading", "ignore-term"):
            (self.root / name).touch()
        size = 1 << 20  # more than a pipe holds
        child = self.launch(image_bytes=size, limits={"RECEIPT_IDLE_SECONDS": .3, "IMPORT_STOP_SECONDS": [.2, .6, 5]})
        self.event("deploy_upload_ready")
        child.stdin.write(PACKAGE + ASSETS)
        with contextlib.suppress(BrokenPipeError):
            child.stdin.write(bytes(size))
            child.stdin.flush()
        self.assert_finished(child, 1)
        self.assertIn("host image import stalled for 0.3 s", self.output.read_text())
        self.assert_importer_gone()

    def test_import_that_never_finishes_is_stopped_with_custody_held(self):
        for name in ("hold-import", "ignore-term"):
            (self.root / name).touch()
        child = self.launch(limits={"IMPORT_FINISH_SECONDS": .2, "IMPORT_STOP_SECONDS": [.1, 1, 5]})
        self.event("deploy_upload_ready")
        child.stdin.write(PACKAGE + ASSETS + IMAGE_BYTES + b"\n")
        child.stdin.close()
        self.until((self.root / "import-received").exists)
        time.sleep(.5)  # past the finish limit, while TERM is being ignored
        self.assert_locked(self.locks)
        self.assertTrue((self.stage / "bulk").exists())
        self.assert_finished(child, 1)
        self.assertIn("host image import did not finish within 0.2 s", self.output.read_text())
        self.assert_importer_gone()

    def test_import_that_cannot_be_killed_keeps_its_files_and_every_lock(self):
        for name in ("hold-import", "ignore-term"):
            (self.root / name).touch()
        child = self.launch(limits={"IMPORT_FINISH_SECONDS": .2, "IMPORT_STOP_SECONDS": [.1, .1, .1]}, FIXTURE_UNKILLABLE="1")
        self.event("deploy_upload_ready")
        child.stdin.write(PACKAGE + ASSETS + IMAGE_BYTES + b"\n")
        child.stdin.close()
        self.assertEqual(child.wait(timeout=4), 1, self.output.read_text())
        self.assertIn("host image import could not be stopped", self.output.read_text())
        self.assertNotIn("partial_image_cleanup_unavailable", self.output.read_text())
        self.assertTrue((self.stage / "bulk").exists())
        self.assert_locked(self.locks)
        (self.root / "hold-import").unlink()
        self.until(self.locks_free)

    def locks_free(self):
        for path in self.locks:
            with path.open("r+") as lock:
                try:
                    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                except BlockingIOError:
                    return False
        return True

    def assert_importer_gone(self):
        self.assertFalse(Path("/proc", (self.root / "import-pid").read_text()).exists())

    def test_imported_digest_mismatch_prevents_rollout(self):
        child = self.launch("sha256:" + "e" * 64)
        self.event("deploy_upload_ready")
        child.stdin.write(PACKAGE + ASSETS + IMAGE_BYTES + b"\n")
        child.stdin.close()
        self.assert_finished(child, 1)
        self.assertIn("host image digest differs", self.output.read_text())
        self.assertFalse((self.root / "rollout").exists())


if __name__ == "__main__":
    unittest.main()
