#!/usr/bin/env python3
"""Deploy the pushed develop commit to the FireController host. One command, same steps every time.

    python3 tools/deploy/deploy.py            # deploy origin/develop
    python3 tools/deploy/deploy.py --dry-run  # build and check only

Build and verify the exact image and installation payload from origin/develop.
The host verifies the package before starting the guarded rollout.
"""
import argparse
import contextlib
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import platform
import re
import select
import shlex
import shutil
import subprocess
import sys
import tarfile
import tempfile
import threading
import time

import helper_generation

HERE = Path(__file__).resolve().parent
REPO = HERE.parent.parent
HOST = None  # required: "host" in the settings file or --host
REMOTE_ROOT = "/root/firecontroller-deploy"
DATA_ROOT = "/var/lib/firecontroller"
# Settings file (see docs/hosting.md). host, url and instance_file are
# required; other missing keys keep the defaults above. Host keys go to
# deploy_host.py --settings.
SETTINGS_FILE = Path(os.environ.get("FIRECONTROLLER_DEPLOY_SETTINGS", str(Path.home() / ".config/firecontroller/deploy.json")))
LOCAL_SETTINGS = ("host", "go", "clients", "plugin", "managed_coderabbit_cli")
REQUIRED_HOST_SETTINGS = ("url", "instance_file")
HOST_ONLY_SETTINGS = ("data_root", "deploy_root", "instance_file", "url", "kubectl", "namespace", "deployment",
                      "keep_snapshots", "cancel_running_backups")


def load_settings(path):
    """Read the optional settings file; an absent file means the reference setup."""
    if not path.is_file():
        return {}
    values = json.loads(path.read_text())
    if not isinstance(values, dict):
        raise SystemExit("deploy settings must be a JSON object: " + str(path))
    unknown = set(values) - set(LOCAL_SETTINGS) - set(HOST_ONLY_SETTINGS)
    if unknown:
        raise SystemExit("unknown deploy settings in %s: %s" % (path, ", ".join(sorted(unknown))))
    if not isinstance(values.get("cancel_running_backups", True), bool):
        raise SystemExit("cancel_running_backups must be a boolean")
    if not isinstance(values.get("managed_coderabbit_cli", False), bool):
        raise SystemExit("managed_coderabbit_cli must be a boolean")
    return values
INSTALL = REPO / "tools" / "install"
CONTEXT = (
    "Dockerfile", ".dockerignore", "go.mod", "go.sum", "LICENSE", "NOTICE", "cmd", "internal", "webapp",
    "skills/firecontroller-use/SKILL.md", "skills/firecontroller-use/mcp_guidance.go",
)
RECEIVER = (
    "generation_package.py",
    "deploy_helper_consumer.py",
    "deploy_helper_package.py",
    "platform_prerequisites.py",
    "lifecycle_package.py",
)
BOOTSTRAP = ("deploy_host.py", "helper_generation.py", "browser_asset_binding.py", "trial_start.py")
TRIAL_PAGES = ("walk.mjs",)


def run(args, **kw):
    return subprocess.run(args, check=True, text=True, **kw)


def out(args, **kw):
    return run(args, capture_output=True, **kw).stdout.strip()


def require_clean_develop():
    run(["git", "-C", str(REPO), "fetch", "-q", "origin", "develop"])
    if out(["git", "-C", str(REPO), "status", "--porcelain", "--untracked-files=no"]):
        raise SystemExit("refusing: tracked changes in the checkout")
    head = out(["git", "-C", str(REPO), "rev-parse", "HEAD"])
    if head != out(["git", "-C", str(REPO), "rev-parse", "origin/develop"]):
        raise SystemExit("refusing: HEAD is not origin/develop; push first")
    return head


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--host", help="ssh target; overrides the settings file")
    p.add_argument("--settings", type=Path, default=SETTINGS_FILE, help="deploy settings JSON (default %(default)s)")
    p.add_argument("--dry-run", action="store_true", help="build and verify the image and package locally")
    p.add_argument("--drain-seconds", type=int, default=600)
    p.add_argument("--recover-crashloop", action="store_true", help="replace a verified offline, crash-looping Controller")
    p.add_argument("--urgent", metavar="REASON", help="for an urgent live fix: deploy pushed develop now, without waiting for its CI or batch gate; the reason is recorded")
    p.add_argument("--memory-limit", default="1536Mi", help="controller container memory limit, applied with every rollout")
    p.add_argument("--detach-coderabbit-mount", help="remove the named legacy executable-only /coderabbit bind with the managed image")
    p.add_argument("--tmp-size-limit", help="size of the existing disk-backed Controller /tmp emptyDir; omit to preserve")
    p.add_argument("--managed-coderabbit-cli", action="store_true", help="build the private image with managed CodeRabbit CLI")
    p.add_argument("--require-idle", action="store_true", help="avoid backup cancellation and refuse forced replacement")
    p.add_argument("--redeploy", action="store_true", help="roll out again although the selected commit is already live")
    p.add_argument("--accept-migration-pause", action="store_true", help="roll out a schema change whose rehearsed handover pause exceeds the budget (planned maintenance)")
    p.add_argument("--accept-review-replay", action="store_true", help="roll out although the new build reads retained review captures differently or could not replay them")
    p.add_argument("--accept-trial-start", metavar="REASON", default="", help="roll out even if the new build fails its trial start on a copy of the database; the reason is logged")
    p.add_argument("--backup-max-bytes", type=int, help="set the managed local backup byte budget on the live Controller; omit to preserve current value")
    p.add_argument("--backup-keep", type=int, help="set how many managed local backups the live Controller keeps; omit to preserve current value")
    p.add_argument("--retention-mode", choices=["dry-run", "enabled"], help="explicitly set database retention mode on the live Controller; omit to preserve current mode")
    p.add_argument("--remote-mcp-mode", choices=["enable", "disable"], help="explicit MCP opt-in; enable only after staging the exact proxy location; omit to preserve current args")
    p.add_argument("--instance-health-mode", choices=["enable", "disable"], help="set or remove the instance health file flags; stage the host files first; omit to preserve current args")
    p.add_argument("--merge-gate-mode", choices=["enable", "disable"], help="set or remove the GitHub merge gate config flag; stage merge-gate.json and merge-gate.pem first; omit to preserve current args")
    p.add_argument("--page-picture-mode", choices=["enable", "disable"], help="connect or disconnect the page picture service; apply its manifest first (docs/page-pictures.md); omit to preserve current args")
    a = p.parse_args(argv)
    if a.urgent is not None and not a.urgent.strip():
        p.error("--urgent needs a reason")
    # Match the rollout driver's pure argument checks before doing any work.
    if a.memory_limit is not None and not re.fullmatch(r"[1-9][0-9]{0,5}(Mi|Gi)", a.memory_limit):
        p.error("memory limit must look like 512Mi or 1Gi")
    if a.tmp_size_limit is not None and not re.fullmatch(r"[1-9][0-9]{0,5}(Mi|Gi)", a.tmp_size_limit):
        p.error("tmp size limit must look like 512Mi or 1Gi")
    if a.detach_coderabbit_mount is not None and not re.fullmatch(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?", a.detach_coderabbit_mount):
        p.error("detaching CodeRabbit requires an exact volume name")
    if not 0 <= a.drain_seconds <= 3600:
        p.error("drain seconds must be from 0 through 3600")
    if a.backup_max_bytes is not None and not 0 < a.backup_max_bytes <= (1 << 40):
        p.error("managed backup byte budget must be from 1 through 1099511627776")
    pinned = os.environ.get(PINNED_ENV)
    if pinned:
        tmp = Path(os.environ[WORK_ENV])
        settings = load_settings(tmp / "local-settings.json")
    else:
        settings = load_settings(a.settings)
    a.host = a.host or settings.get("host", HOST)
    a.ssh = ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", a.host]
    missing = [k for k in ("host",) + REQUIRED_HOST_SETTINGS if not (a.host if k == "host" else settings.get(k))]
    if missing and not a.dry_run:
        raise SystemExit("deploy settings %s must set: %s (see docs/hosting.md)" % (a.settings, ", ".join(missing)))
    # Asking for the managed image on the command line may change a live image
    # that lacks it. The saved setting only repeats what is already live.
    a.redeploy = a.redeploy or a.managed_coderabbit_cli
    a.managed_coderabbit_cli = a.managed_coderabbit_cli or settings.get("managed_coderabbit_cli", False)
    if a.detach_coderabbit_mount and not (a.managed_coderabbit_cli and a.require_idle):
        p.error("detaching CodeRabbit requires the private managed image and an idle rollout")
    a.settings_values = settings
    a.remote_root = settings.get("deploy_root", REMOTE_ROOT)
    a.data_root = settings.get("data_root", DATA_ROOT)
    a.data_root = a.data_root.rstrip("/") or a.data_root
    a.host_settings = {k: v for k, v in settings.items() if k in HOST_ONLY_SETTINGS}
    args = sys.argv[1:] if argv is None else argv
    if not pinned:
        head = require_clean_develop()
        queue = contextlib.nullcontext() if a.dry_run else deploy_queue(a)
        with queue as ensure_queued:
            return run_pinned(a, head, args, ensure_queued)
    if out(["git", "-C", str(REPO), "rev-parse", "HEAD"]) != pinned:
        raise SystemExit("refusing: pinned deploy tree is not at " + pinned)
    phase = os.environ[PHASE_ENV]
    if phase == "build":
        if not a.dry_run:
            require_heartbeat_settings(a, pinned)
        build(a, pinned, tmp)
        return 0
    if phase == "host":
        return deploy(a, pinned, tmp)
    if phase == "postflight":
        # The release is already live; finish only its unrecorded follow-ups.
        prepare_local_clients(pinned, tmp, a.settings_values)
        return finish_release(a, pinned, tmp, ["git", "--no-replace-objects", "-C", str(REPO)],
                              machine_lock_held=True)
    raise SystemExit("invalid pinned deploy phase")


PINNED_ENV = "FIRECONTROLLER_DEPLOY_PINNED"
WORK_ENV = "FIRECONTROLLER_DEPLOY_WORK"
PHASE_ENV = "FIRECONTROLLER_DEPLOY_PHASE"
ROLLOUT_RECORD_ENV = "FIRECONTROLLER_DEPLOY_ROLLOUT_RECORD"


@contextlib.contextmanager
def deploy_queue(a):
    """Queue on the target host without holding the workstation lock.

    The queue also reports the host's rollout record as it stands under the
    lock. The host compares it again under its own locks: if this session drops
    and another deploy finishes first, this one no longer replaces it."""
    remote_lock = a.remote_root + "/deploy-queue.lock"
    command = shlex.join(["install", "-d", "-m", "0700", a.remote_root])
    # The remote lock is held while this SSH session has open stdin.
    command += " && " + shlex.join(["flock", remote_lock, "sh", "-c",
                                     'echo "queued $(cat -- "$1" 2>/dev/null | sha256sum | cut -c 1-64)"; cat >/dev/null',
                                     "sh", a.data_root + "/operator-offsite-v1/helper-generation.json"])
    started = time.monotonic()
    keepalive = ["-T", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3"]
    with subprocess.Popen(a.ssh[:-1] + keepalive + [a.host, command],
                          stdin=subprocess.PIPE, stdout=subprocess.PIPE) as queue:
        try:
            while not select.select([queue.stdout], [], [], 60)[0]:
                print("still waiting for the host deploy queue", flush=True)
            queued = re.fullmatch(rb"queued ([0-9a-f]{64})\n", queue.stdout.readline())
            if queued is None:
                raise SystemExit("could not acquire the host deploy queue")
            a.rollout_record = queued[1].decode()
            log_phase("deploy_queue", started)

            def ensure_queued():
                if queue.poll() is not None:
                    raise SystemExit("lost the host deploy queue before upload")

            yield ensure_queued
        finally:
            queue.stdin.close()


def may_skip_rollout(a):
    return not (a.dry_run or a.recover_crashloop
                or a.redeploy
                or a.retention_mode is not None or a.backup_max_bytes is not None or a.backup_keep is not None
                or a.remote_mcp_mode is not None or a.instance_health_mode is not None
                or a.merge_gate_mode is not None or a.page_picture_mode is not None or a.tmp_size_limit is not None or a.detach_coderabbit_mount is not None)


def read_live_source(a, *, require_requested_memory=True):
    """Verify the ready source and helper selection; compare memory only for rollout skipping."""
    settings = a.host_settings
    kubectl = settings.get("kubectl", ["k3s", "kubectl"])
    namespace = settings.get("namespace", "firecontroller")
    name = settings.get("deployment", "firecontroller")
    selector = a.data_root + "/operator-offsite-v1/helper-generation.json"
    try:
        deployment = json.loads(out(a.ssh + [shlex.join([
            *kubectl, "-n", namespace, "get", "deployment", name, "-o", "json",
        ])], timeout=10))
        record = json.loads(out(a.ssh + [shlex.join(["cat", "--", selector])], timeout=10))
        status = deployment["status"]
        template = deployment["spec"]["template"]
        source = template["metadata"]["annotations"]["firecontroller.dev/source-commit"]
        controller = next(c for c in template["spec"]["containers"] if c["name"] == "controller")
        if (status["observedGeneration"] == deployment["metadata"]["generation"]
                and status["readyReplicas"] == status["updatedReplicas"] == status["replicas"] == 1
                and (not require_requested_memory
                     or controller["resources"]["limits"]["memory"] == a.memory_limit)
                and re.fullmatch(r"[0-9a-f]{40}", source)
                and record["version"] == 1 and record["pending"] is None
                and record["current"]["source"] == source):
            return source
    except (KeyError, StopIteration, TypeError, ValueError, OSError, subprocess.SubprocessError):
        pass
    return None


def read_interrupted_sources(a):
    """Name every release an unfinished deploy may have left serving, or None."""
    settings = a.host_settings
    try:
        deployment = json.loads(out(a.ssh + [shlex.join([
            *settings.get("kubectl", ["k3s", "kubectl"]), "-n", settings.get("namespace", "firecontroller"),
            "get", "deployment", settings.get("deployment", "firecontroller"), "-o", "json",
        ])], timeout=10))
        record = json.loads(out(a.ssh + [shlex.join(
            ["cat", "--", a.data_root + "/operator-offsite-v1/helper-generation.json"])], timeout=10))
        pending = record["pending"]
        if record["version"] != 1 or pending is None:
            return None
        sources = {
            deployment["spec"]["template"]["metadata"]["annotations"]["firecontroller.dev/source-commit"],
            record["current"]["source"], pending["candidate"]["source"],
        }
        if "prior_controller" in pending:
            sources.add(pending["prior_controller"]["source"])
        if all(re.fullmatch(r"[0-9a-f]{40}", source) for source in sources):
            return sorted(sources)
    except (KeyError, TypeError, ValueError, OSError, subprocess.SubprocessError):
        pass
    return None


def already_live(source, live):
    if not isinstance(live, str) or not re.fullmatch(r"[0-9a-f]{40}", live):
        return False
    if source == live:
        return True
    return subprocess.run(["git", "--no-replace-objects", "-C", str(REPO),
                           "merge-base", "--is-ancestor", source, live],
                          stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0


def log_phase(name, started):
    print("deploy phase %s: %.1fs" % (name, time.monotonic() - started), flush=True)


def develop_after_wait(head):
    """Return the develop head to deploy once this deploy holds the queue.

    Other deploys may have pushed while this one waited. Deploying the older
    commit validated before the wait would roll their work back, so the newest
    develop is deployed instead, provided it still contains this one.
    """
    run(["git", "-C", str(REPO), "fetch", "-q", "origin", "develop"])
    tip = out(["git", "-C", str(REPO), "rev-parse", "origin/develop"])
    if tip == head:
        return head
    if subprocess.run(["git", "-C", str(REPO), "merge-base", "--is-ancestor", head, tip]).returncode != 0:
        raise SystemExit("refusing: origin/develop no longer contains " + head + "; it was rewritten while this deploy waited")
    print("develop moved to", tip, "while this deploy waited; selecting it (it contains", head + ")", flush=True)
    return tip


GREEN_LOOKBACK = 40


def newest_green(candidates, passed, exact):
    """First candidate (newest first) listed as finished whose exact proof holds."""
    return next((c for c in candidates if c in passed and exact(c)), None)


def gated_commits():
    """Commits that passed `make batch-gate` on this machine."""
    spec = importlib.util.spec_from_file_location("fc_batch_gate", REPO / "tools" / "ci" / "batch_gate.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module.passed()


def gate_hint(source):
    """What to do about a commit without a gate record; the record never leaves its machine."""
    if not gated_commits():
        return ("; no batch gate is recorded on this machine (%s), and a gate run elsewhere doesn't count here: "
                "run `make batch-gate` on %s here, or deploy from the machine that ran it" % (platform.node(), source))
    return "; run `make batch-gate` on " + source + " on this machine"


URGENT_LOG = Path.home() / ".local/state/firecontroller/urgent-deploys.jsonl"
URGENT_KEEP = 200


def admit_urgent(source, reason, green):
    """Let an urgent live fix through, naming and recording every check it skipped."""
    skipped = ([] if green else ["develop push CI"]) + ([] if source in gated_commits() else ["batch gate"])
    print("URGENT deploy of", source + ":", reason, flush=True)
    print("deployed without a pass from:", ", ".join(skipped) or "nothing, every check has passed", flush=True)
    entry = {"at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "source": source, "reason": reason, "skipped": skipped}
    URGENT_LOG.parent.mkdir(parents=True, exist_ok=True)
    kept = URGENT_LOG.read_text().splitlines()[1 - URGENT_KEEP:] if URGENT_LOG.is_file() else []
    temporary = URGENT_LOG.with_name(URGENT_LOG.name + ".tmp")
    temporary.write_text("\n".join([*kept, json.dumps(entry)]) + "\n")
    os.replace(temporary, URGENT_LOG)
    return source


def require_gate_for_noop(requested):
    """A missing gate must not look like a finished deploy of the newest work."""
    if requested not in gated_commits():
        raise SystemExit("refusing: the newest commit that can be deployed is already live, and the batch gate "
                         "has not passed for " + requested + gate_hint(requested))


def require_develop_ci(source, a):
    """Return the newest first-parent develop commit up to source with passing CI and batch gate.

    Develop pushes arrive faster than CI finishes, so the tip is often still
    running. Deploying the newest green commit keeps deploys moving; the tip
    follows in a later deploy once its own run passes. Crash-loop recovery
    needs no gate, and --urgent takes source itself and records what it skipped.
    """
    spec = importlib.util.spec_from_file_location(
        "fc_exact_ci_proof", REPO / "tools" / "ci" / "exact-ci-proof.py",
    )
    proof = importlib.util.module_from_spec(spec)
    if a.urgent:
        try:
            spec.loader.exec_module(proof)
            green = proof.exact_develop_push_green(source, proof.github_reader())
        except (OSError, subprocess.SubprocessError, ValueError, TypeError, KeyError, AttributeError):
            green = False
        return admit_urgent(source, a.urgent, green)
    gated = set(gated_commits())
    chosen = None
    try:
        spec.loader.exec_module(proof)
        candidates = out(["git", "--no-replace-objects", "-C", str(REPO), "rev-list", "--first-parent",
                          "--max-count=" + str(GREEN_LOOKBACK), source]).split()
        passed = {run.get("head_sha") for run in proof.github_reader()(
            f"repos/{proof.CANONICAL_REPOSITORY}/actions/workflows/{proof.CANONICAL_CI_WORKFLOW_ID}/runs"
            "?event=push&branch=develop&status=completed&per_page=100")["workflow_runs"]
            if run.get("conclusion") == "success"}
        chosen = newest_green([c for c in candidates if a.recover_crashloop or c in gated], passed, lambda c: proof.exact_develop_push_green(c, proof.github_reader()))
    except (OSError, subprocess.SubprocessError, ValueError, TypeError, KeyError, AttributeError):
        chosen = None
    if a.recover_crashloop:
        if chosen is None:
            raise SystemExit("refusing: exact canonical develop CI has not passed for " + source
                             + " or its last " + str(GREEN_LOOKBACK - 1) + " first-parent ancestors; "
                             "for an urgent fix, --urgent REASON deploys it anyway")
        if chosen not in gated:
            print("crash-loop recovery: the batch gate has not passed for", chosen, "and is skipped", flush=True)
    if chosen is None:
        raise SystemExit("refusing: neither " + source + " nor its last " + str(GREEN_LOOKBACK - 1)
                         + " first-parent ancestors passed both exact canonical develop CI and the batch gate"
                         + ("" if source in gated else gate_hint(source)))
    if chosen != source:
        print("develop CI" if a.recover_crashloop or source in gated else "the batch gate", "has not passed yet for", source, "; selecting",
              chosen, "the newest develop commit that passed", flush=True)
    return chosen


def require_forward_ci_fallback(a, source):
    """Never roll out an older green fallback without an exact live baseline.

    After an interrupted deploy any release it involved may be live, so the
    fallback must contain them all."""
    live = read_live_source(a, require_requested_memory=False)
    releases = [live] if re.fullmatch(r"[0-9a-f]{40}", live or "") else read_interrupted_sources(a)
    if not releases:
        raise SystemExit("refusing CI fallback: the exact live release could not be verified")
    for release in releases:
        if not already_live(release, source):
            raise SystemExit("refusing CI fallback: the selected source is not proven to contain the live release")


def run_pinned(a, head, args, ensure_queued):
    """Probe with host custody and pin the build once the machine is available.

    A live release counts as deployed only with its host and machine postflight
    receipts; without them the live source's postflight runs on its own,
    without a rollout."""
    live = None
    if may_skip_rollout(a):
        source = develop_after_wait(head)
        live = read_live_source(a)
        if already_live(source, live):
            ensure_queued()
            if not postflight_complete(a, live):
                return run_postflight(a, live, args, ensure_queued)
            print(source, "already live at", live, flush=True)
            return 0
    # The generation package pins canonical paths; resolve only our temp parent before creation.
    temporary_parent = Path(tempfile.gettempdir()).resolve(strict=True)
    with tempfile.TemporaryDirectory(prefix="fc-deploy-source-", dir=temporary_parent) as work:
        tree = Path(work) / "FireController"
        tmp = Path(work) / "build"
        tmp.mkdir(mode=0o700)  # generation_package.py refuses a group- or world-readable output parent
        added = False
        recover_live = None
        try:
            with local_machine_lock().held("deploy.py " + " ".join(args)):
                source = develop_after_wait(head)
                live_selected = already_live(source, live)
                if not live_selected and not a.dry_run:
                    requested = source
                    source = require_develop_ci(source, a)
                    live_selected = already_live(source, live)
                    if source != requested and live_selected:
                        require_gate_for_noop(requested)
                    if source != requested and not live_selected:
                        require_forward_ci_fallback(a, source)
                if live_selected:
                    ensure_queued()
                    if postflight_complete(a, live):
                        print(source, "already live at", live, flush=True)
                        return 0
                    recover_live = live
                else:
                    run(["git", "-C", str(REPO), "worktree", "add", "--quiet", "--detach", str(tree), source])
                    added = True
                    print("deploying", source, "from a pinned worktree; later changes to this checkout do not affect it", flush=True)
                    (tmp / "local-settings.json").write_text(json.dumps(a.settings_values))
                    pinned_env = {PINNED_ENV: source, WORK_ENV: str(tmp)}
                    command = [sys.executable, str(tree / "tools" / "deploy" / "deploy.py"), *args]
                    code = run_phase(command, pinned_env, "build")
            if recover_live is not None:
                # The postflight path acquires its own workstation lock.
                return run_postflight(a, recover_live, args, ensure_queued)
            if code or a.dry_run:
                return code
            ensure_queued()
            return run_phase(command, {**pinned_env, ROLLOUT_RECORD_ENV: a.rollout_record}, "host")
        finally:
            if added:
                subprocess.run(["git", "-C", str(REPO), "worktree", "remove", "--force", str(tree)], stdout=subprocess.DEVNULL)


def run_phase(command, pinned_env, phase):
    # A pinned worktree must discover its own Git repository, not the caller's.
    repository_location = {
        "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR",
        "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE",
    }
    inherited = {k: v for k, v in os.environ.items() if k not in repository_location}
    child = subprocess.Popen(command, env={**inherited, **pinned_env, PHASE_ENV: phase})
    while True:
        try:
            return child.wait()
        except KeyboardInterrupt:
            continue  # the child got the same signal; let it finish its own cleanup


def local_machine_lock():
    """Load the workstation lock from tools/ci at run time.

    deploy.py ships inside the generation package, whose modules may import only
    the standard library and each other, so the local-only lock is loaded by path.
    """
    spec = importlib.util.spec_from_file_location("fc_machine_lock", REPO / "tools" / "ci" / "machine_lock.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def build(a, source, tmp):
    started = time.monotonic()
    tag = "localhost/firecontroller:" + source
    print("building", tag, flush=True)
    sys.path.insert(0, str(HERE))
    from browser_asset_binding import source_binding
    metadata = tmp / "image.json"
    context = tmp / "context.tar"
    config = tmp / "docker-config"
    config.mkdir()
    git = ["git", "--no-replace-objects", "-C", str(REPO)]
    run(git + ["archive", "--output", str(context), source, *CONTEXT])
    client_bundles = tmp / CLIENT_BUNDLES
    prepare_client_bundles(source, client_bundles, a.settings_values, offered_platforms(a.settings_values))
    managed_target = ["--target", "runtime-managed-cli"] if a.managed_coderabbit_cli else []
    with context.open("rb") as stream:
        run(["docker", "buildx", "build", "-q", "--platform", "linux/amd64", "--load", "--provenance=false", *managed_target,
             "--build-context", "clients=" + str(client_bundles),
             "--metadata-file", str(metadata), "-t", tag, "--label", "org.opencontainers.image.revision=" + source,
             "--label", "org.opencontainers.image.source=https://github.com/FireController-FireDevOps/FireController", "-"],
            stdin=stream, stdout=subprocess.DEVNULL, env={**os.environ, "DOCKER_CONFIG": str(config)})
    built = json.loads(metadata.read_text())
    digest = built.get("containerimage.digest", "")
    if digest and digest == built.get("containerimage.config.digest"):
        # The classic store reports its local image ID here. The server would
        # give the same image another digest, so the release could not be pinned.
        raise SystemExit("this Docker uses the classic image store, which gives a build no image digest; "
                         "turn on the containerd image store")
    if not re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
        raise SystemExit("build did not report an immutable image digest")
    image = "localhost/firecontroller@" + digest
    cid = out(["docker", "create", "--pull=never", "--network=none", image])
    try:
        run(["docker", "cp", cid + ":/fcd", str(tmp / "fcd")])
    finally:
        run(["docker", "rm", "--volumes", cid], stdout=subprocess.DEVNULL)
    fcd_sha = hashlib.sha256((tmp / "fcd").read_bytes()).hexdigest()
    # The browser is built inside the image build, not committed. Export the
    # same (cached) web-assets stage to bind the hashes the host will serve.
    web_assets = tmp / "web-assets"
    with context.open("rb") as stream:
        run(["docker", "buildx", "build", "-q", "--platform", "linux/amd64", "--target", "web-assets",
             "--output", "type=local,dest=" + str(web_assets), "-"],
            stdin=stream, stdout=subprocess.DEVNULL, env={**os.environ, "DOCKER_CONFIG": str(config)})
    (tmp / "assets.json").write_text(json.dumps(source_binding(web_assets, source)))
    rclone_sha = out([sys.executable, "-I", str(INSTALL / "qualified_rclone.py"), str(tmp / "rclone")])
    package = tmp / "generation.tar"
    package_args = ["--source", source, "--image", image]
    receipt = json.loads(out([sys.executable, "-I", str(INSTALL / "generation_package.py"),
                              "assemble", "--repository", str(REPO), *package_args, "--fcd-sha256", fcd_sha,
                              "--rclone", str(tmp / "rclone"), "--rclone-sha256", rclone_sha,
                              "--output", str(package)]))
    package_sha = receipt.get("package_sha256", "")
    if not re.fullmatch(r"[0-9a-f]{64}", package_sha):
        raise SystemExit("generation package did not report an immutable digest")
    print("generation package sha256", package_sha, flush=True)
    print("fcd sha256", fcd_sha, flush=True)
    if a.dry_run:
        run([sys.executable, "-I", str(INSTALL / "generation_package.py"), "materialize", *package_args,
             "--package", str(package), "--package-sha256", package_sha, "--output", str(tmp / "payload")])
        print("dry run: built and verified image and generation package")
    else:
        run(["docker", "save", "--output", str(tmp / "image.tar"), tag])
        (tmp / "prepared.json").write_text(json.dumps({
            "image": image, "fcd_sha": fcd_sha, "package_sha": package_sha,
        }))
    log_phase("local_build", started)


def deploy(a, source, tmp):
    started = time.monotonic()
    ssh = a.ssh
    git = ["git", "--no-replace-objects", "-C", str(REPO)]
    prepared = json.loads((tmp / "prepared.json").read_text())
    image, fcd_sha, package_sha = (prepared[key] for key in ("image", "fcd_sha", "package_sha"))
    files = tuple(tmp / filename for filename in ("generation.tar", "assets.json", "image.tar"))
    remote_prefix = a.remote_root + "/" + source + "."
    remote = out(ssh + ["mktemp -d " + shlex.quote(remote_prefix + "XXXXXXXX")])
    if not re.fullmatch(re.escape(remote_prefix) + r"[A-Za-z0-9]{8}", remote):
        raise SystemExit("host did not return the expected release staging directory")
    for directory, names in (("tools/install/", RECEIVER), ("tools/deploy/", BOOTSTRAP), ("tools/pageshot/", TRIAL_PAGES)):
        for filename in names:
            with (tmp / filename).open("wb") as stream:
                run(git + ["show", source + ":" + directory + filename], stdout=stream)
    (tmp / "settings.json").write_text(json.dumps(a.host_settings))
    run(["scp", "-q", "-o", "BatchMode=yes"] + [str(tmp / f) for f in (*RECEIVER, *BOOTSTRAP, *TRIAL_PAGES, "settings.json")]
        + [a.host + ":" + remote + "/"])
    host_cmd = ["python3", "-I", remote + "/deploy_host.py", "--source", source, "--image", image,
                "--fcd-sha256", fcd_sha, "--package-sha256", package_sha,
                "--package-bytes", str(files[0].stat().st_size), "--assets-bytes", str(files[1].stat().st_size),
                "--image-bytes", str(files[2].stat().st_size),
                "--drain-seconds", str(a.drain_seconds), "--memory-limit", a.memory_limit]
    if ROLLOUT_RECORD_ENV in os.environ:
        host_cmd.extend(["--expect-rollout-record", os.environ[ROLLOUT_RECORD_ENV]])
    if a.host_settings:
        host_cmd.extend(["--settings", remote + "/settings.json"])
    if a.retention_mode is not None:
        host_cmd.extend(["--retention-mode", a.retention_mode])
    if a.detach_coderabbit_mount is not None:
        host_cmd.extend(["--detach-coderabbit-mount", a.detach_coderabbit_mount])
    if a.tmp_size_limit is not None:
        host_cmd.extend(["--tmp-size-limit", a.tmp_size_limit])
    if a.require_idle:
        host_cmd.append("--require-idle")
    if a.accept_migration_pause:
        host_cmd.append("--accept-migration-pause")
    if a.accept_review_replay:
        host_cmd.append("--accept-review-replay")
    if a.accept_trial_start:
        host_cmd.extend(["--accept-trial-start", a.accept_trial_start])
    if a.backup_max_bytes is not None:
        host_cmd.extend(["--backup-max-bytes", str(a.backup_max_bytes)])
    if a.backup_keep is not None:
        host_cmd.extend(["--backup-keep", str(a.backup_keep)])
    if a.remote_mcp_mode is not None:
        host_cmd.extend(["--remote-mcp-mode", a.remote_mcp_mode])
    if a.instance_health_mode is not None:
        host_cmd.extend(["--instance-health-mode", a.instance_health_mode])
    if a.merge_gate_mode is not None:
        host_cmd.extend(["--merge-gate-mode", a.merge_gate_mode])
    if a.page_picture_mode is not None:
        host_cmd.extend(["--page-picture-mode", a.page_picture_mode])
    if a.recover_crashloop:
        host_cmd.append("--recover-crashloop")
    transport = [*ssh[:-1], "-T", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3", ssh[-1]]
    code = send_release(transport + [shlex.join(host_cmd)], files)
    log_phase("host_deploy", started)
    if code == 0:
        code = finish_release(a, source, tmp, git, remote)
    return code


HOST_POSTFLIGHT = "operator-health-tools/postflight-source"


def machine_postflight_receipt(a, step=""):
    """This machine's record of the last source for which one follow-up step finished for this host."""
    name = re.sub(r"[^A-Za-z0-9._-]", "_", a.host) + step
    return Path.home() / ".local/state/firecontroller" / "deploy-postflight" / (name + ".json")


PLUGIN_STEP = ".plugin"


def machine_step(a, source, step=""):
    """What a finished step records; the client step also names the root it updated."""
    clients = {} if step else {"client_root": str(client_root(a.settings_values))}
    return {"host": a.host, "source": source, **clients}


def local_clients_selected(source, settings):
    """Whether this machine's clients still are the ones the live release installed.

    Deploys to several hosts can share one client root, so a later one may have
    selected another release since this host's receipt was written."""
    current = client_root(settings) / "current"
    if not current.is_symlink() or local_platform() not in offered_platforms(settings):
        return True  # nothing here for a deploy to update
    return Path(os.readlink(current)).name == source


def record_machine_step(a, source, step=""):
    receipt = machine_postflight_receipt(a, step)
    receipt.parent.mkdir(parents=True, exist_ok=True)
    temporary = receipt.with_name(receipt.name + ".tmp")
    temporary.write_text(json.dumps(machine_step(a, source, step)))
    os.replace(temporary, receipt)


def finish_release(a, source, tmp, git, remote=None, *, machine_lock_held=False):
    """Run every follow-up of a live release; one failing never skips another."""
    code, failure = 1, None
    try:
        code = postflight(a, source, tmp, git, remote, machine_lock_held=machine_lock_held)
    except (Exception, SystemExit) as error:  # noqa: BLE001 - raised again below
        failure = error
    if publish_plugin(source, a.settings_values):
        record_machine_step(a, source, PLUGIN_STEP)
    if failure is not None:
        raise failure
    return code


def postflight_complete(a, source):
    """Whether this host and this machine both recorded every finished follow-up for source.

    A ready image proves the rollout only; host unit installation, this
    machine's client refresh, and the plugin publication each
    keep their own receipt. The client receipt counts only while the root it
    names still selects source."""
    try:
        host = out(a.ssh + [shlex.join(["cat", "--", a.data_root + "/" + HOST_POSTFLIGHT])], timeout=10).strip()
        steps = ["", PLUGIN_STEP] if a.settings_values.get("plugin") else [""]
        # Another deploy changes the receipts and the selection under this lock.
        with local_machine_lock().held("deploy.py postflight check " + source, turn=False):
            return (host == source and local_clients_selected(source, a.settings_values)
                    and all(json.loads(machine_postflight_receipt(a, step).read_text()) == machine_step(a, source, step)
                            for step in steps))
    except (OSError, ValueError, subprocess.SubprocessError):
        return False


def run_postflight(a, live, args, ensure_queued):
    """Finish the live release's postflight from a worktree pinned at it."""
    with tempfile.TemporaryDirectory(prefix="fc-deploy-postflight-") as work:
        tree = Path(work) / "FireController"
        tmp = Path(work) / "build"
        tmp.mkdir(mode=0o700)
        added = False
        try:
            with local_machine_lock().held("deploy.py postflight " + live):
                run(["git", "-C", str(REPO), "worktree", "add", "--quiet", "--detach", str(tree), live])
                added = True
                print(live, "is live without a finished postflight; completing it without a rollout", flush=True)
                (tmp / "local-settings.json").write_text(json.dumps(a.settings_values))
                ensure_queued()
                return run_phase([sys.executable, str(tree / "tools" / "deploy" / "deploy.py"), *args],
                                 {PINNED_ENV: live, WORK_ENV: str(tmp)}, "postflight")
        finally:
            if added:
                subprocess.run(["git", "-C", str(REPO), "worktree", "remove", "--force", str(tree)], stdout=subprocess.DEVNULL)


def postflight(a, source, tmp, git, remote=None, *, machine_lock_held=False):
    """Install the host units and refresh this machine for the live source.

    Each part records its own receipt only once it finished, so a retry of the
    same source repeats whatever is missing."""
    if remote is None:
        remote_prefix = a.remote_root + "/" + source + ".postflight."
        remote = out(a.ssh + ["mktemp -d " + shlex.quote(remote_prefix + "XXXXXXXX")])
        if not re.fullmatch(re.escape(remote_prefix) + r"[A-Za-z0-9]{8}", remote):
            raise SystemExit("host did not return the expected postflight staging directory")
    install_restore_proof(git, source, tmp, a.ssh, a.host, remote, a.data_root, settings_url(a))
    # Recovery's pinned parent already holds the workstation lock. Normal
    # host postflight acquires it only for local activation and settlement.
    machine = (contextlib.nullcontext() if machine_lock_held else
               local_machine_lock().held("deploy.py local postflight " + source))
    with machine:
        if not refresh_local_clients(source, tmp, a.settings_values):
            print("this machine's postflight is incomplete; rerun deploy.py to retry it", flush=True)
            return 1
        record_machine_step(a, source)
        return 0


UPLOAD_STALL_SECONDS = 600  # longer than the host may go without reading, so its own limits act first


@contextlib.contextmanager
def ends_stalled_upload(session):
    """End the connection if the upload stops moving: a blocked write can't end itself.

    Yields a function to call after each write. Once the block exits, nothing
    here can end the session, so an accepted rollout is never cut off."""
    lock, done, moved = threading.Lock(), threading.Event(), time.monotonic()

    def progressed():
        nonlocal moved
        moved = time.monotonic()

    def watch():
        while not done.wait(max(0, moved + UPLOAD_STALL_SECONDS - time.monotonic())):
            with lock:
                if not done.is_set() and time.monotonic() >= moved + UPLOAD_STALL_SECONDS:
                    print("deploy upload stalled for %g s; ended the connection. The live service is unchanged"
                          % UPLOAD_STALL_SECONDS, flush=True)
                    session.kill()
                    return

    watcher = threading.Thread(target=watch, daemon=True)
    watcher.start()
    try:
        yield progressed
    finally:
        with lock:
            done.set()
        watcher.join()


def send_release(command, files):
    """Stream only after the same remote process that receives it has custody."""
    sent = False
    with subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE) as session:
        for line in session.stdout:
            print(line.decode("utf-8", errors="replace"), end="", flush=True)
            try:
                message = json.loads(line)
            except ValueError:
                continue
            if sent or not isinstance(message, dict) or message.get("event") != "deploy_upload_ready":
                continue
            try:
                with ends_stalled_upload(session) as progressed, session.stdin:
                    for path in files:
                        with path.open("rb") as stream:
                            while block := stream.read(1 << 20):
                                session.stdin.write(block)
                                progressed()
                    session.stdin.write(b"\n")
                sent = True
            except BrokenPipeError:
                break
        session.stdin.close()
        # If the receiver rejected a write, its stdout still carries the error.
        for line in session.stdout:
            print(line.decode("utf-8", errors="replace"), end="", flush=True)
        code = session.wait()
    if not sent and code == 0:
        raise SystemExit("host did not receive the deploy release under custody")
    return code


def find_go(settings=None):
    """settings "go", else Go on PATH, else the newest SDK under ~/sdk."""
    if settings and settings.get("go"):
        return settings["go"]
    found = shutil.which("go")
    if found:
        return found
    def sdk_version(sdk):
        match = re.fullmatch(r"go([0-9]+)\.([0-9]+)(?:\.([0-9]+))?(?:(beta|rc)([0-9]+))?", sdk.name)
        if match is None:
            # Keep custom or unversioned layouts as a legacy fallback.
            return (0, 0, 0, 0, 0, 0, sdk.name)
        major, minor, patch, stage, serial = match.groups()
        return (1, int(major), int(minor), int(patch or 0),
                {"beta": 0, "rc": 1, None: 2}[stage], int(serial or 0), sdk.name)

    for sdk in sorted(Path.home().glob("sdk/go*"), key=sdk_version, reverse=True):
        # Tarballs extract into go/; golang.org/dl installs into the SDK root.
        for candidate in (sdk / "go/bin/go", sdk / "bin/go"):
            if candidate.is_file():
                return str(candidate)
    return None


RESTORE_PROOF = ("restore_proof.py", "firecontroller-restore-proof.service", "firecontroller-restore-proof.timer")
BATCH_QUEUE = "90-restore-proof-queue.conf"
# The copy of the backup key, note and set-up files, as the batch's last step.
BACKUP_KEY = ("backup_key.py", "95-backup-key.conf")
RESTORE_PROOF_TIMEOUT = "90-restore-proof-timeout.conf"
NEEDRESTART = "firecontroller-needrestart.conf"
DATABASE_COPIES = "firecontroller-database-copies.conf"
HEARTBEAT = ("heartbeat.py", "firecontroller-heartbeat.service", "firecontroller-heartbeat.timer")


HEARTBEAT_URL = "https://controller.example.net"  # placeholder in the heartbeat unit


def require_heartbeat_settings(a, source):
    """Refuse before building when the new heartbeat cannot run with the host's private settings.

    From 21 Dec 2026 a deployed heartbeat needed two settings the host did not
    have, and its backup check failed on every run for a day and a half."""
    script = out(["git", "--no-replace-objects", "-C", str(REPO), "show", source + ":tools/heartbeat/" + HEARTBEAT[0]])
    settings = a.data_root + "/operator-heartbeat/heartbeats.json"
    result = subprocess.run(a.ssh + [shlex.join(["python3", "-I", "-", "--check-config", "--config", settings,
                                                "--health", a.data_root + "/operator-health", "--readyz", settings_url(a)])],
                            input=script, capture_output=True, text=True, timeout=60)
    if result.returncode == 0:
        return
    problem = (result.stdout.strip() if result.returncode == 3 else "could not check: " + result.stderr.strip())[-300:]
    message = ("the new heartbeat cannot use " + settings + " on the host (" + problem
               + "); add what tools/heartbeat/README.md lists for this release")
    if a.recover_crashloop or a.urgent:
        print("warning: " + message, flush=True)
        return
    raise SystemExit("refusing: " + message + ". The live service is unchanged")


def settings_url(a):
    return a.settings_values.get("url", HEARTBEAT_URL)


def database_copies_policy(data_root):
    """systemd's daily clean-up removes what nobody has read or changed for two days."""
    return ("# Installed by tools/deploy/deploy.py into /etc/tmpfiles.d/. Copies of the live\n"
            "# database made by hand go here; see docs/hosting.md#working-on-the-live-host.\n"
            "e " + data_root + "/database-copies - - - 2d\n")


def install_restore_proof(git, source, tmp, ssh, host, remote, data_root=DATA_ROOT, url=HEARTBEAT_URL):
    """Install the weekly restore-proof and the heartbeat host units from the deployed source.

    The heartbeat timer runs every five minutes but its service is skipped
    until the owner-private ping URL file exists on the host.
    """
    local = tmp / "restore-proof"
    local.mkdir()
    sources = [("tools/restore-proof/", f) for f in (*RESTORE_PROOF, BATCH_QUEUE, NEEDRESTART)] + [("tools/heartbeat/", f) for f in HEARTBEAT] \
        + [("tools/recovery/", f) for f in BACKUP_KEY]
    for directory, filename in sources:
        with (local / filename).open("wb") as stream:
            run(git + ["show", source + ":" + directory + filename], stdout=stream)
        if filename.endswith(".service") or filename == BACKUP_KEY[1]:
            # The unit names its paths and public origin literally; point them at this host.
            unit = local / filename
            unit.write_text(unit.read_text().replace(DATA_ROOT, data_root).replace(HEARTBEAT_URL, url))
    (local / RESTORE_PROOF_TIMEOUT).write_text(helper_generation.restore_proof_timeout_dropin(), encoding="utf-8")
    (local / DATABASE_COPIES).write_text(database_copies_policy(data_root), encoding="utf-8")
    names = [f for _, f in sources] + [RESTORE_PROOF_TIMEOUT, DATABASE_COPIES]
    run(["scp", "-q", "-o", "BatchMode=yes"] + [str(local / f) for f in names] + [host + ":" + remote + "/"])
    staged = {f: shlex.quote(remote + "/" + f) for f in names}
    tools = shlex.quote(data_root + "/operator-health-tools")
    run(ssh + [" && ".join([
        "install -d -m 0700 " + shlex.quote(data_root + "/restore-proof-work") + " " + tools + " " + shlex.quote(data_root + "/operator-heartbeat")
        + " " + shlex.quote(data_root + "/database-copies"),
        "install -m 0700 " + staged[RESTORE_PROOF[0]] + " " + shlex.quote(data_root + "/operator-health-tools/restore_proof.py"),
        "install -m 0700 " + staged[HEARTBEAT[0]] + " " + shlex.quote(data_root + "/operator-health-tools/heartbeat.py"),
        "install -m 0644 " + " ".join(staged[f] for f in RESTORE_PROOF[1:] + HEARTBEAT[1:]) + " /etc/systemd/system/",
        "install -D -m 0644 " + staged[BATCH_QUEUE] + " /etc/systemd/system/firecontroller-offsite-batch.service.d/" + BATCH_QUEUE,
        # The script first: the drop-in names it.
        "install -m 0500 " + staged[BACKUP_KEY[0]] + " " + shlex.quote(data_root + "/operator-offsite-v1/" + BACKUP_KEY[0]),
        "install -D -m 0644 " + staged[BACKUP_KEY[1]] + " /etc/systemd/system/firecontroller-offsite-batch.service.d/" + BACKUP_KEY[1],
        "install -D -m 0644 " + staged[RESTORE_PROOF_TIMEOUT] + " /etc/systemd/system/firecontroller-restore-proof.service.d/" + RESTORE_PROOF_TIMEOUT,
        # Library upgrades must not restart a running offsite batch or proof.
        "install -D -m 0644 " + staged[NEEDRESTART] + " /etc/needrestart/conf.d/" + NEEDRESTART,
        "install -D -m 0644 " + staged[DATABASE_COPIES] + " /etc/tmpfiles.d/" + DATABASE_COPIES,
        "systemctl daemon-reload",
        "systemctl enable --now firecontroller-restore-proof.timer firecontroller-heartbeat.timer",
        # Written last: the postflight completion receipt for this source.
        "printf %s " + shlex.quote(source) + " > " + shlex.quote(data_root + "/" + HOST_POSTFLIGHT + ".tmp")
        + " && mv " + shlex.quote(data_root + "/" + HOST_POSTFLIGHT + ".tmp") + " " + shlex.quote(data_root + "/" + HOST_POSTFLIGHT),
    ])])
    print("restore-proof and heartbeat units installed", flush=True)



RELEASE_DIR = re.compile(r"[0-9a-f]{40}")
PINNED_LAUNCHER = r"/[0-9a-f]{40}/bin/"


CLIENT_BUNDLES = "client-bundles"
CLIENT_PLATFORMS = ("linux-amd64", "linux-arm64", "darwin-arm64")


def offered_platforms(settings):
    """Which machines the service can update; an empty list offers none."""
    return list((settings.get("clients") or {}).get("platforms", CLIENT_PLATFORMS))


def local_platform():
    machine = platform.machine().lower()
    return platform.system().lower() + "-" + {"x86_64": "amd64", "aarch64": "arm64"}.get(machine, machine)


def client_root(settings):
    return Path((settings.get("clients") or {}).get("root", str(Path.home() / ".local/lib/firecontroller"))).expanduser()


def prepare_client_bundles(source, output, settings, platforms):
    """Build the client bundles the image carries, all from source."""
    if not platforms:
        output.mkdir()
        return
    go = find_go(settings)
    if go is None:
        raise SystemExit('no Go toolchain found to build the client bundles; install Go, set "go" in the deploy '
                         'settings, or set "clients": {"platforms": []} to offer none')
    env = {**os.environ, "PATH": str(Path(go).parent) + os.pathsep + os.environ.get("PATH", "")}
    run([sys.executable, str(REPO / "tools/release/package-clients.py"), "build-server-bundles",
         "--source", source, "--output", str(output), "--platforms", *platforms], cwd=REPO, env=env, stdout=subprocess.DEVNULL)


def prepare_local_clients(source, tmp, settings):
    """Rebuild this machine's bundle when only the postflight of a live release runs."""
    if (client_root(settings) / "current").is_symlink() and local_platform() in offered_platforms(settings):
        try:
            prepare_client_bundles(source, tmp / CLIENT_BUNDLES, settings, [local_platform()])
        except (OSError, subprocess.CalledProcessError, SystemExit) as error:
            print("local clients NOT refreshed: %s" % error, flush=True)


def refresh_local_clients(source, tmp, settings):
    """Bring this machine's clients, launchers and skills to the deployed source.

    Runs only where the clients are installed (<root>/current exists). The new
    release's own `fc clients update` checks, tries and selects it, exactly as
    on every other machine (docs/client-updates.md); launchers that pinned an
    older release are then moved to `current`, and skills are installed for the
    configured scopes. Returns True when this machine is done, including when it
    has no clients.
    """
    clients = settings.get("clients") or {}
    root = client_root(settings)
    current = root / "current"
    if not current.is_symlink():
        return True
    if local_platform() not in offered_platforms(settings):
        print("local clients left alone: this release has none for", local_platform(), flush=True)
        return True
    archive = tmp / CLIENT_BUNDLES / ("firecontroller-" + local_platform() + ".tar.gz")
    step = "update"
    try:
        manifest = json.loads((archive.parent / "manifest.json").read_text())
        checksum = next(b["sha256"] for b in manifest["bundles"] if b["platform"] == local_platform())
        with tempfile.TemporaryDirectory(dir=tmp, prefix="fc-client-") as work:
            with tarfile.open(archive) as bundle:
                bundle.extract("bin/fc", work, filter="data")
            run([str(Path(work) / "bin/fc"), "clients", "update", "--root", str(root), "--bundle", str(archive),
                 "--sha256", checksum, "--source", source, "--defer-prune"])
            # Keep predecessor releases until launcher and skill follow-up succeeds.
            step = "repin launchers"
            repinned = repin_launchers(root, [Path(d).expanduser() for d in clients.get(
                "launcher_dirs", [str(Path.home() / ".local/bin"), str(Path.home() / ".config/firecontroller")])])
            if repinned:
                print("launchers moved to current:", ", ".join(repinned), flush=True)
            step = "install skills"
            skipped = []
            for scope in skill_scopes(clients, current):
                command = [sys.executable, str(REPO / "tools/release/package-clients.py"), "install-skills", "--archive", str(archive),
                           "--sha256", checksum, "--source", source, "--client", scope["client"],
                           "--scope-root", str(Path(scope["scope_root"]).expanduser()), "--apply"]
                if scope.get("managed"):
                    command.extend(["--managed-current", str(current)])
                result = subprocess.run(command, cwd=REPO, capture_output=True, text=True)
                if result.returncode != 0:
                    print("skills NOT installed for %s at %s: %s" % (scope["client"], scope["scope_root"], result.stderr.strip()[-300:]), flush=True)
                    skipped.append(scope["client"])
                else:
                    print("skills installed for %s at %s" % (scope["client"], scope["scope_root"]), flush=True)
            print("open chats keep their running fcmcp and loaded skills: restart the Codex app-server "
                  "(codex app-server daemon restart) and start new Claude Code sessions to use", source[:8], flush=True)
            if skipped:
                raise ValueError("skills not installed for " + ", ".join(skipped))
            step = "prune old releases"
            run([str(Path(work) / "bin/fc"), "clients", "prune", "--root", str(root), "--source", source])
            return True
    except (OSError, KeyError, StopIteration, subprocess.CalledProcessError, ValueError, tarfile.TarError) as error:
        print("local client refresh incomplete (%s): %s" % (step, error), flush=True)
        return False


def publish_plugin(source, settings=None):
    """Publish the skills plugin for the deployed source, then update this machine's installs.

    Opt-in with settings "plugin": {"branch": ..., "remote": ...}. The branch
    holds the generated marketplace (docs/plugin.md), published on content changes.
    Claude Code and Codex installs of that marketplace on this machine are
    updated straight away; other machines pick it up through their own
    marketplace updates. A failure is reported and does not undo the deploy.
    Returns whether the branch now holds this source's plugin, so that a failed
    or interrupted publication is retried.
    """
    plugin = (settings or {}).get("plugin")
    if not plugin:
        return True
    branch, remote = plugin.get("branch", "plugin"), plugin.get("remote", "origin")
    try:
        commit = _publish_plugin(source, branch, remote)
        print("plugin published: %s %s" % (branch, commit[:12]) if commit else "plugin unchanged on " + branch, flush=True)
    except (OSError, subprocess.CalledProcessError, ValueError) as error:
        print("plugin NOT published: %s" % error, flush=True)
        return False
    refresh_local_plugins()
    if plugin.get("codex_account_plugin"):
        try:
            publish_account_plugin(source, plugin["codex_account_plugin"])
        except (OSError, subprocess.SubprocessError, ValueError) as error:
            print("account plugin publication: %s" % error, flush=True)
    return True


ACCOUNT_PLUGIN_STATE = Path.home() / ".local/state/firecontroller/account-plugin.json"
ACCOUNT_PLUGIN_READ_PROMPT = """Use only the Plugin Creator tool get_plugin_files, no shell. This only reads; change nothing.
Call it exactly once, for plugin_id {plugin_id} with read_paths [".codex-plugin/plugin.json", "plugin.json"]. Then reply with the word done."""
ACCOUNT_PLUGIN_PROMPT = """Use only the Plugin Creator tools, no shell. This updates the operator's own private plugin with the skills archive a FireController deploy built.
1) update_plugin with plugin_id {plugin_id}, archive={archive}, expected_release_id={release_id}. Delete no paths. If it is refused, stop: never look up or try another release id.
2) get_plugin_files and check that skills/firecontroller-use/SKILL.md, skills/firecontroller-reviews/SKILL.md, skills/firecontroller-onboard/SKILL.md, skills/firecontroller-review-health-check/SKILL.md and .app.json are present.
End with one line of JSON: {{"ok": true|false, "diagnostics": "..."}}"""


def run_plugin_creator(codex, work, prompt):
    """Run one prompt; return the finished Plugin Creator calls as Codex reported them, and its last message.

    The calls come from Codex's event stream, not from what the model wrote,
    so an ID or a file read from them is the service's own answer."""
    result = subprocess.run([codex, "exec", "--json", "--skip-git-repo-check", "-s", "read-only", "-C", str(work), prompt],
                            stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=900)
    calls, message = [], ""
    for line in result.stdout.splitlines():
        try:
            event = json.loads(line)
        except ValueError:
            continue
        item = event.get("item") if isinstance(event, dict) and event.get("type") == "item.completed" else None
        if not isinstance(item, dict):
            continue
        if item.get("type") == "agent_message":
            message = str(item.get("text"))
        elif item.get("type") == "mcp_tool_call" and str(item.get("tool")).startswith("plugin_creator."):
            outer = (item.get("result") or {}).get("structured_content") or {}
            answer = outer.get("structuredContent")
            good = item.get("status") == "completed" and not item.get("error") and not outer.get("isError")
            calls.append((item["tool"].partition(".")[2], item.get("arguments") or {}, answer if good and isinstance(answer, dict) else {}))
    if result.returncode != 0:
        raise ValueError("codex failed: " + (result.stderr or message or result.stdout).strip()[-300:])
    return calls, message


def read_account_plugin(codex, work, plugin_id):
    """Return the live plugin's release ID with the manifests of that same release.

    One get_plugin_files answer carries both, so the manifests are tied to the
    release that the update then names. Codex's local cache can be older."""
    calls, _ = run_plugin_creator(codex, work, ACCOUNT_PLUGIN_READ_PROMPT.format(plugin_id=plugin_id))
    for tool, arguments, answer in calls:
        about, contents = answer.get("plugin") or {}, answer.get("contents")
        release_id = about.get("current_release_id")
        if (tool == "get_plugin_files" and arguments.get("plugin_id") == plugin_id and about.get("plugin_id") == plugin_id
                and isinstance(release_id, str) and re.fullmatch(r"[A-Za-z0-9_-]+", release_id)
                and isinstance(contents, dict) and isinstance(contents.get(".codex-plugin/plugin.json"), str)):
            return release_id, contents[".codex-plugin/plugin.json"], contents.get("plugin.json")
    raise ValueError("NOT updated: the live plugin's release and settings could not be read together")


def require_same_extensions(archive, root_manifest):
    """The archive replaces the root manifest; refuse if that would change its app or policy settings."""
    if root_manifest is None:
        return
    with tarfile.open(archive) as members:
        built = json.load(members.extractfile("plugin.json"))
    if json.loads(root_manifest).get("extensions", {}) != built.get("extensions", {}):
        raise ValueError("NOT updated: the live plugin.json has app or policy settings this update would change")


def publish_account_plugin(source, plugin_id):
    """Add the deployed skills to the operator's Codex/ChatGPT account plugin.

    The account plugin already carries the MCP connector app; this overlays the
    release-matched skills so every Codex install signed in to the account gets
    them (docs/plugin.md). Plugin Creator has no direct API here, so `codex exec`
    runs read the live plugin and make the update; its update_plugin tool must
    be allowed without a prompt in the operator's Codex config. The archive is
    built on the settings of one live release and replaces only that release.
    Skipped when the skills are unchanged since the last publish. A failure is
    reported only.
    """
    codex = shutil.which("codex")
    if not codex:
        print("account plugin NOT updated: codex not found", flush=True)
        return
    state = read_account_plugin_state()
    with tempfile.TemporaryDirectory(prefix="fc-account-plugin-") as work:
        archive = Path(work) / "skills-update.tar.gz"
        base = Path(work) / "base-manifest.json"
        command = [sys.executable, str(REPO / "tools/release/package-clients.py"), "account-plugin-archive",
                   "--source", source, "--base-manifest", str(base)]
        previous = state.get(plugin_id)
        if isinstance(previous, dict):
            published_source = previous.get("source")
            manifest = previous.get("manifest")
            expected_digest = previous.get("sha256")
            if (isinstance(published_source, str) and RELEASE_DIR.fullmatch(published_source)
                    and isinstance(manifest, str)
                    and isinstance(expected_digest, str) and re.fullmatch(r"[0-9a-f]{64}", expected_digest)):
                # Only asks whether the skills changed; nothing is uploaded from this older manifest.
                base.write_text(manifest)
                comparison = subprocess.run(
                    command + ["--compare-sha256", expected_digest, "--published-source", published_source],
                    cwd=REPO, capture_output=True,
                )
                if comparison.returncode == 0:
                    print("account plugin unchanged", flush=True)
                    return
        live_release, manifest, root_manifest = read_account_plugin(codex, work, plugin_id)
        base.write_text(manifest)
        subprocess.run(command + ["--output", str(archive)], cwd=REPO, check=True, stdout=subprocess.DEVNULL)
        require_same_extensions(archive, root_manifest)
        digest = hashlib.sha256(archive.read_bytes()).hexdigest()
        if plugin_id in state:
            # An interrupted upload may already have replaced the previous release.
            del state[plugin_id]
            write_account_plugin_state(state)
        calls, message = run_plugin_creator(codex, work, ACCOUNT_PLUGIN_PROMPT.format(
            plugin_id=plugin_id, archive=archive, release_id=live_release))
    updates = [(arguments, answer) for tool, arguments, answer in calls if tool == "update_plugin"]
    lines = [line for line in message.splitlines() if line.startswith("{") and '"ok"' in line]
    try:
        outcome = json.loads(lines[-1]) if lines else {}
    except ValueError:
        outcome = {}
    arguments, answer = updates[0] if len(updates) == 1 else ({}, {})
    release_id = answer.get("release_id")
    if (not isinstance(outcome, dict) or outcome.get("ok") is not True or not isinstance(release_id, str) or not release_id
            or arguments.get("plugin_id") != plugin_id or arguments.get("expected_release_id") != live_release):
        print("account plugin update NOT confirmed: %s" % message.strip()[-300:], flush=True)
        return
    print("account plugin updated: %s %s" % (answer.get("version"), release_id), flush=True)
    state[plugin_id] = {"source": source, "sha256": digest, "release_id": release_id, "manifest": manifest}
    write_account_plugin_state(state)


def write_account_plugin_state(state):
    ACCOUNT_PLUGIN_STATE.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(mode="w", dir=ACCOUNT_PLUGIN_STATE.parent, delete=False) as staged:
        path = Path(staged.name)
        try:
            staged.write(json.dumps(state) + "\n")
            staged.close()
            path.replace(ACCOUNT_PLUGIN_STATE)
        finally:
            path.unlink(missing_ok=True)


def read_account_plugin_state():
    try:
        state = json.loads(ACCOUNT_PLUGIN_STATE.read_text())
    except (OSError, ValueError):
        return {}
    return state if isinstance(state, dict) else {}


def _publish_plugin(source, branch, remote):
    git = ["git", "-C", str(REPO)]
    ref = "refs/remotes/%s/%s" % (remote, branch)
    fetched = subprocess.run(git + ["fetch", "-q", remote, "+refs/heads/%s:%s" % (branch, ref)], capture_output=True, text=True)
    parent = None
    if fetched.returncode == 0:
        parent = subprocess.check_output(git + ["rev-parse", ref], text=True).strip()
    elif "couldn't find remote ref" not in fetched.stderr:
        raise ValueError(fetched.stderr.strip()[-300:])
    # Normalize only the system temp parent before creating our private workspace.
    # The packager still refuses untrusted real ancestors or symlinked output paths.
    temporary_parent = Path(tempfile.gettempdir()).resolve(strict=True)
    with tempfile.TemporaryDirectory(prefix="fc-plugin-", dir=temporary_parent) as work:
        root = Path(work)
        command = [sys.executable, str(REPO / "tools/release/package-clients.py"), "build-plugin",
                   "--source", source]
        git_dir = subprocess.check_output(git + ["rev-parse", "--absolute-git-dir"], text=True).strip()

        def built_tree(tree_dir, index):
            env = {**os.environ, "GIT_DIR": git_dir, "GIT_INDEX_FILE": str(index), "GIT_WORK_TREE": str(tree_dir)}
            subprocess.run(["git", "add", "-A", "."], env=env, check=True, cwd=tree_dir)
            return subprocess.check_output(["git", "write-tree"], env=env, cwd=tree_dir, text=True).strip()

        if parent:
            published_source = plugin_branch_source(git, parent)
            if published_source:
                published_tree = out(git + ["rev-parse", parent + "^{tree}"])
                comparison = subprocess.run(
                    command + ["--compare-tree", published_tree, "--published-source", published_source],
                    cwd=REPO, capture_output=True,
                )
                if comparison.returncode == 0:
                    return None
        tree_dir = root / "tree"
        subprocess.run(command + ["--output", str(tree_dir)], cwd=REPO, check=True, stdout=subprocess.DEVNULL)
        tree = built_tree(tree_dir, root / "index")
    command = git + ["commit-tree", tree, "-m", "Plugin for FireController %s" % source]
    if parent:
        command[4:4] = ["-p", parent]
    commit = subprocess.check_output(command, text=True).strip()
    subprocess.run(git + ["push", "-q", remote, "%s:refs/heads/%s" % (commit, branch)], check=True)
    return commit


def plugin_branch_source(git, parent):
    receipt = subprocess.run(git + ["show", parent + ":source.json"], capture_output=True)
    if receipt.returncode == 0:
        try:
            source = json.loads(receipt.stdout).get("source_revision")
        except (ValueError, AttributeError):
            return None
        if isinstance(source, str) and RELEASE_DIR.fullmatch(source):
            return source
    return None


def refresh_local_plugins():
    """Update this machine's Claude Code and Codex installs of the firecontroller marketplace."""
    claude = shutil.which("claude") or str(Path.home() / ".local/bin/claude")
    if Path(claude).is_file():
        listed = subprocess.run([claude, "plugin", "marketplace", "list"], capture_output=True, text=True)
        if listed.returncode == 0 and "firecontroller" in listed.stdout:
            for command in (["plugin", "marketplace", "update", "firecontroller"],
                            ["plugin", "update", "firecontroller@firecontroller"]):
                result = subprocess.run([claude] + command, capture_output=True, text=True)
                if result.returncode != 0:
                    print("Claude Code plugin NOT updated: " + (result.stderr or result.stdout).strip()[-300:], flush=True)
                    break
            else:
                print("Claude Code plugin updated (new sessions, or /reload-plugins, load it)", flush=True)
    codex = shutil.which("codex")
    if codex:
        listed = subprocess.run([codex, "plugin", "marketplace", "list"], capture_output=True, text=True)
        if listed.returncode == 0 and re.search(r"(?m)^firecontroller\s", listed.stdout):
            result = subprocess.run([codex, "plugin", "marketplace", "upgrade", "firecontroller"], capture_output=True, text=True)
            if result.returncode != 0:
                print("Codex plugin NOT updated: " + (result.stderr or result.stdout).strip()[-300:], flush=True)
            else:
                print("Codex plugin updated (restart the app-server daemon for open chats)", flush=True)


def skill_scopes(clients, current):
    """Configured skill scopes; by default the Claude Code links into `current`."""
    if "skills" in clients:
        return clients["skills"]
    if (Path.home() / ".claude/skills/firecontroller-use").is_symlink():
        return [{"client": "claude-code", "scope_root": str(Path.home()), "managed": True}]
    return []


def repin_launchers(root, directories):
    """Point launchers that name an old release folder at `current` instead."""
    pattern = re.compile(re.escape(str(root)) + PINNED_LAUNCHER)
    replacement = str(root / "current") + "/bin/"
    changed = []
    for directory in directories:
        if not directory.is_dir():
            continue
        for path in sorted(directory.rglob("*")):
            if not path.is_file() or path.is_symlink() or path.stat().st_size > 16384:
                continue
            if not (path.name.startswith(("fc-", "fcmcp-")) or path.name in ("launcher", "mcp-launcher")):
                continue
            try:
                text = path.read_text()
            except (OSError, UnicodeDecodeError):
                continue
            updated = pattern.sub(replacement, text)
            if updated != text:
                temporary = path.with_name("." + path.name + ".repin")
                temporary.write_text(updated)
                temporary.chmod(path.stat().st_mode & 0o7777)
                os.replace(temporary, path)
                changed.append(str(path))
    return changed


if __name__ == "__main__":
    sys.exit(main())
