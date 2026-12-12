import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest


PROOF = Path(__file__).resolve().parent
DEPLOY = PROOF.parent / "deploy"
sys.path.insert(0, str(DEPLOY))
import deploy_host
import helper_generation as generation


INSTANCE = "instance_" + "a" * 32
OLD, NEW = "b" * 40, "c" * 40

# Observe actual contention before entering the blocking kernel operation.
OBSERVE_WAIT = """
import fcntl, pathlib, sys
sys.path.insert(0, sys.argv.pop(1))
marker = pathlib.Path(sys.argv.pop(1))
import helper_generation
original = fcntl.fcntl
def observe(fd, command, region):
    if command == fcntl.F_OFD_SETLKW:
        try:
            return original(fd, fcntl.F_OFD_SETLK, region)
        except BlockingIOError:
            marker.touch()
    return original(fd, command, region)
fcntl.fcntl = observe
sys.exit(helper_generation.main())
"""

FAKE_FCD = """
import json, os, pathlib, sqlite3, sys, time
root = pathlib.Path(os.environ["TEST_ROOT"])
command = sys.argv[1]

def option(name):
    return pathlib.Path(sys.argv[sys.argv.index(name) + 1])

def checkpoint(name):
    (root / name).write_text(SOURCE)
    while not (root / (name + "-continue")).exists():
        time.sleep(0.01)

if command == "backup-push-batch":
    (root / "batch-scratch").write_text(str(list((root / "work").glob("run-*"))))
    checkpoint("batch")
elif command == "backup-fetch":
    bundle = option("--destination") / "bundle"
    bundle.mkdir(parents=True)
    (bundle / "marker").write_text(SOURCE)
    checkpoint("fetch")
    print(json.dumps({"path": str(bundle), "source_instance_id": INSTANCE, "id": "bundle"}))
elif command == "backup-inspect":
    assert (option("--bundle") / "marker").read_text() == SOURCE
    print(json.dumps({"id": "bundle", "state": "verified"}))
elif command == "restore":
    path = option("--data-dir")
    path.mkdir()
    with sqlite3.connect(path / "firecontroller.sqlite") as db:
        db.executescript('''
            CREATE TABLE jobs (id, title, status, updated_at);
            INSERT INTO jobs VALUES ('one', 'proof', 'active', 1);
            CREATE TABLE grants (id);
            CREATE TABLE review_operations (id, state, updated_at);
        ''')
    print(json.dumps({"source_instance_id": INSTANCE, "bundle_id": "bundle"}))
else:
    raise AssertionError(command)
"""


class RestoreProofExclusion(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.selector = self.root / "generation.json"
        self.phase = self.root / "phase.lock"
        self.phase.touch(mode=0o600)
        self.releases = self.root / "releases"
        self.work = self.root / "work"
        self.mirror = self.root / "mirror.json"
        self.config = self.root / "offsite.json"
        self.config.write_text(json.dumps({"instance_id": INSTANCE}))
        self.old = self.write_helper(OLD)
        self.new = self.write_helper(NEW)
        self.lease = generation.ensure_generation_lease(self.selector, self.phase)
        generation.write_record(self.selector, self.old, access_from=self.phase)

    def write_helper(self, source):
        path = self.releases / source / "fcd"
        path.parent.mkdir(parents=True)
        path.write_text(f"#!/usr/bin/python3\nSOURCE = {source!r}\nINSTANCE = {INSTANCE!r}\n" + FAKE_FCD)
        path.chmod(0o555)
        return {"source": source, "sha256": generation.sha256(path)}

    def start(self, role):
        marker = self.root / (role + "-waiting")
        common = ["--selector", str(self.selector), "--releases", str(self.releases)]
        if role == "batch":
            template = [str(self.releases / OLD / "fcd"), "backup-push-batch", "--config", str(self.config)]
            args = ["launch", "--role", "batch", *common, "--argv-b64", generation._encode_argv(template)]
        else:
            args = ["restore-proof", *common, str(PROOF / "restore_proof.py"),
                    "--config", str(self.config), "--work", str(self.work),
                    "--mirror", str(self.mirror), "--fetch-attempts", "1"]
        process = subprocess.Popen(
            [sys.executable, "-c", OBSERVE_WAIT, str(DEPLOY), str(marker), *args],
            env={**os.environ, "TEST_ROOT": str(self.root), "FC_OFFSITE_BATCH_ACTIVE_TIMEOUT": "75m"},
            start_new_session=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        )
        self.addCleanup(self.stop, process)
        return process

    def stop(self, process):
        if process.poll() is None:
            os.killpg(process.pid, signal.SIGKILL)
        process.communicate(timeout=5)

    def wait_for(self, filename, process):
        path = self.root / filename
        deadline = time.monotonic() + 5
        while not path.exists() and process.poll() is None and time.monotonic() < deadline:
            time.sleep(0.01)
        if process.poll() is not None:
            self.fail(f"exited while waiting for {filename}: {process.communicate()}")
        self.assertTrue(path.exists(), filename)
        return path.read_text()

    def finish(self, process):
        stdout, stderr = process.communicate(timeout=5)
        self.assertEqual(process.returncode, 0, (stdout, stderr))

    def test_proof_waits_for_batch_before_allocating_scratch(self):
        batch = self.start("batch")
        self.wait_for("batch", batch)
        proof = self.start("proof")
        self.wait_for("proof-waiting", proof)
        self.assertFalse(self.work.exists())
        self.assertFalse(self.mirror.exists())
        (self.root / "batch-continue").touch()
        self.finish(batch)
        self.wait_for("fetch", proof)
        (self.root / "fetch-continue").touch()
        self.finish(proof)
        self.assertEqual(json.loads(self.mirror.read_text())["state"], "succeeded")
        self.assertEqual(list(self.work.iterdir()), [])

    def test_batch_waits_for_proof_but_deploy_can_switch_and_prune(self):
        proof = self.start("proof")
        self.assertEqual(self.wait_for("fetch", proof), OLD)
        batch = self.start("batch")
        self.wait_for("batch-waiting", batch)
        self.assertFalse((self.root / "batch").exists())

        with deploy_host.flock_wait(self.lease, 0), deploy_host.flock_wait(self.phase, 0):
            generation.write_record(self.selector, self.new)
            shutil.rmtree(self.releases / OLD)

        # Inspection and inactive restore use the same executable after unlink.
        (self.root / "fetch-continue").touch()
        self.finish(proof)
        self.assertEqual(json.loads(self.mirror.read_text())["state"], "succeeded")
        self.assertEqual(self.wait_for("batch", batch), NEW)
        self.assertEqual((self.root / "batch-scratch").read_text(), "[]")
        with self.assertRaisesRegex(deploy_host.DeployError, "timed out"):
            deploy_host.flock_wait(self.lease, 0)
        (self.root / "batch-continue").touch()
        self.finish(batch)

    def test_terminated_proof_cleans_scratch_before_releasing_batch(self):
        proof = self.start("proof")
        self.wait_for("fetch", proof)
        batch = self.start("batch")
        self.wait_for("batch-waiting", batch)

        proof.terminate()
        proof.communicate(timeout=5)
        result = json.loads(self.mirror.read_text())
        self.assertEqual(result["state"], "failed")
        self.assertEqual(result["reason"], "proof_interrupted")
        self.wait_for("batch", batch)
        self.assertEqual((self.root / "batch-scratch").read_text(), "[]")
        (self.root / "batch-continue").touch()
        self.finish(batch)


if __name__ == "__main__":
    unittest.main()
